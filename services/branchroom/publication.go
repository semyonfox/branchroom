// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"errors"
	"strconv"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

type publicationReview struct {
	request    ReviewRequest
	review     *branchroom_model.Review
	revision   *branchroom_model.ReviewRevision
	workspace  *branchroom_model.Workspace
	repository *repo_model.Repository
}

type PublicationView struct {
	Review       *branchroom_model.Review
	Publication  *branchroom_model.Publication
	Diff         string
	ReviewStatus branchroom_model.ReviewVerdict
	State        string
}

func publicationInputError(key string) error {
	return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.publication_"+key)
}

func canPublishReview(ctx context.Context, request ReviewRequest, scopeID int64) (bool, error) {
	actor := Actor{Type: branchroom_model.ActorTypeUser, ID: request.UserID}
	ceiling, active, err := resolveDirectUserRepositoryCeiling(ctx, request.RepoID, actor)
	if err != nil || !active || !ceiling.CodeWrite {
		return false, err
	}
	_, err = branchroom_model.GetActiveDirectUserGrantAt(ctx, scopeID, request.UserID, branchroom_model.ActionPublish, timeutil.TimeStampNow())
	if errors.Is(err, util.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func getPublicationReview(ctx context.Context, request ReviewRequest) (*publicationReview, error) {
	review, workspace, err := reviewWorkspace(ctx, request)
	if err != nil {
		return nil, err
	}
	revision := new(branchroom_model.ReviewRevision)
	found, err := db.GetEngine(ctx).Where("review_id = ? AND id = ?", review.ID, request.RevisionID).Get(revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, workspaceReadNotFound()
	}
	repository, err := repo_model.GetRepositoryByID(ctx, request.RepoID)
	if err != nil {
		return nil, err
	}
	return &publicationReview{request: request, review: review, revision: revision, workspace: workspace, repository: repository}, nil
}

func (review *publicationReview) authorize(ctx context.Context) (gitrepo.RepositoryFacade, Decision, error) {
	restricted, err := authorizeWorkspaceRead(ctx, review.request.readRequest())
	if err != nil {
		return nil, Decision{}, err
	}
	actor := Actor{Type: branchroom_model.ActorTypeUser, ID: review.request.UserID}
	ceiling, _, err := resolveDirectUserRepositoryCeiling(ctx, review.request.RepoID, actor)
	if err != nil {
		return nil, Decision{}, err
	}
	decision, err := NewDBEvaluator().Evaluate(ctx, Request{
		RepoID: review.request.RepoID, ScopeID: review.workspace.ScopeID, Actor: actor, Ceiling: ceiling,
		Action: branchroom_model.ActionPublish, ResourceType: branchroom_model.ResourceTypeWorkspace,
		ResourceID: workspaceResourceID(review.workspace.WorkspaceKey), Surface: branchroom_model.SurfaceWeb,
		review: review.request.auditTarget(),
	})
	if err != nil {
		return nil, Decision{}, err
	}
	if !decision.Allowed {
		return nil, Decision{}, workspaceReadNotFound()
	}
	return restricted, decision, nil
}

func (review *publicationReview) write(ctx context.Context, change func(context.Context, gitrepo.RepositoryFacade, Decision) error) error {
	var denial error
	err := db.WithTx(ctx, func(txCtx context.Context) error {
		restricted, decision, err := review.authorize(txCtx)
		if errors.Is(err, util.ErrNotExist) {
			denial = err
			return nil
		}
		if err != nil {
			return err
		}
		return change(txCtx, restricted, decision)
	})
	if err != nil {
		return err
	}
	return denial
}

func PreparePublication(ctx context.Context, request ReviewRequest, branch string) (int64, error) {
	review, err := getPublicationReview(ctx, request)
	if err != nil {
		return 0, err
	}
	restricted, _, err := review.authorize(ctx)
	if err != nil {
		return 0, err
	}
	targetRef, err := publicPublicationRef(ctx, branch)
	if err != nil {
		return 0, err
	}
	source, err := reviewHead(ctx, restricted, review.workspace, review.review.Ref)
	if err != nil {
		return 0, err
	}
	if source != review.revision.CommitSHA {
		return 0, publicationInputError("update_revision")
	}
	target, err := publicationTargetHead(ctx, review.repository, review.workspace, targetRef)
	if err != nil {
		return 0, err
	}
	publication := &branchroom_model.Publication{
		RevisionID: review.revision.ID, TargetRef: targetRef, SourceSHA: source,
		TargetSHA: target, CreatedUnix: timeutil.TimeStampNow(),
	}
	patch, tree, err := publicationPatch(ctx, restricted, publication)
	if err != nil {
		return 0, err
	}
	_, candidate, cleanup, err := buildPublicationCandidate(ctx, review.repository, restricted, publication, patch, tree)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	publication.CandidateSHA = candidate
	err = review.write(ctx, func(txCtx context.Context, restricted gitrepo.RepositoryFacade, decision Decision) error {
		if err := review.requireCurrentInputs(txCtx, restricted, publication); err != nil {
			return err
		}
		if err := db.Insert(txCtx, publication); err != nil {
			return err
		}
		return review.record(txCtx, decision, publication, "publication_prepared")
	})
	return publication.ID, err
}

func ReadPublication(ctx context.Context, request ReviewRequest, publicationID int64) (*PublicationView, error) {
	review, err := getPublicationReview(ctx, request)
	if err != nil {
		return nil, err
	}
	restricted, decision, err := review.authorize(ctx)
	if err != nil {
		return nil, err
	}
	publication, err := branchroom_model.GetPublication(ctx, request.RevisionID, publicationID)
	if err != nil {
		return nil, err
	}
	patch, _, err := publicationPatch(ctx, restricted, publication)
	if err != nil {
		return nil, err
	}
	state, err := review.state(ctx, decision.Scope, restricted, publication)
	if err != nil {
		return nil, err
	}
	responses, err := branchroom_model.ListReviewResponses(ctx, request.RevisionID)
	if err != nil {
		return nil, err
	}
	eligible := make([]*branchroom_model.ReviewResponse, 0, len(responses))
	for _, response := range responses {
		if response.Verdict == branchroom_model.ReviewComment {
			continue
		}
		allowed, err := canWriteReview(ctx, review.workspace.ScopeID, response.AuthorID)
		if err != nil {
			return nil, err
		}
		if allowed {
			eligible = append(eligible, response)
		}
	}
	return &PublicationView{
		Review: review.review, Publication: publication, Diff: string(patch),
		ReviewStatus: reviewStatus(eligible), State: state,
	}, nil
}

func ApprovePublication(ctx context.Context, request ReviewRequest, publicationID int64) error {
	review, err := getPublicationReview(ctx, request)
	if err != nil {
		return err
	}
	return review.write(ctx, func(txCtx context.Context, restricted gitrepo.RepositoryFacade, decision Decision) error {
		publication, err := branchroom_model.GetPublication(txCtx, request.RevisionID, publicationID)
		if err != nil {
			return err
		}
		if publication.PublishedUnix != 0 {
			return nil
		}
		if err := review.requireCurrentInputs(txCtx, restricted, publication); err != nil {
			return err
		}
		if publication.ApprovedUnix != 0 {
			active, err := review.approverActive(txCtx, decision.Scope, publication)
			if err != nil || active {
				return err
			}
			return publicationInputError("stale")
		}
		publication.ApproverID = request.UserID
		publication.ApprovingGrantID = decision.GrantID
		publication.ApprovedUnix = timeutil.TimeStampNow()
		affected, err := db.GetEngine(txCtx).ID(publication.ID).Where("approved_unix = 0").
			Cols("approver_id", "approving_grant_id", "approved_unix").Update(publication)
		if err != nil {
			return err
		}
		if affected != 1 {
			return publicationInputError("stale")
		}
		return review.record(txCtx, decision, publication, "publication_approved")
	})
}

func PublishReview(ctx context.Context, request ReviewRequest, publicationID int64, publisher *user_model.User) error {
	if publisher == nil || publisher.ID != request.UserID {
		return workspaceReadNotFound()
	}
	review, err := getPublicationReview(ctx, request)
	if err != nil {
		return err
	}
	restricted, decision, err := review.authorize(ctx)
	if err != nil {
		return err
	}
	unlock, err := globallock.Lock(ctx, "branchroom-publish-"+strconv.FormatInt(request.RepoID, 10))
	if err != nil {
		return err
	}
	defer unlock()
	publication, err := branchroom_model.GetPublication(ctx, request.RevisionID, publicationID)
	if err != nil {
		return err
	}
	if publication.PublishedUnix != 0 {
		return nil
	}
	head, err := publicationTargetHead(ctx, review.repository, review.workspace, publication.TargetRef)
	if err != nil {
		if errors.Is(err, util.ErrInvalidArgument) {
			return publicationInputError("stale")
		}
		return err
	}
	landed, err := review.candidateLanded(ctx, publication, head)
	if err != nil {
		return err
	}
	if landed && publication.PublisherID != 0 {
		return review.finish(ctx, decision, publication)
	}
	if err := review.requireApproval(ctx, decision.Scope, restricted, publication); err != nil {
		return err
	}
	patch, tree, err := publicationPatch(ctx, restricted, publication)
	if err != nil {
		return err
	}
	path, candidate, cleanup, err := buildPublicationCandidate(ctx, review.repository, restricted, publication, patch, tree)
	if err != nil {
		return err
	}
	defer cleanup()
	if candidate != publication.CandidateSHA {
		return publicationInputError("stale")
	}
	err = review.write(ctx, func(txCtx context.Context, restricted gitrepo.RepositoryFacade, currentDecision Decision) error {
		decision = currentDecision
		current, err := branchroom_model.GetPublication(txCtx, request.RevisionID, publicationID)
		if err != nil {
			return err
		}
		if err := review.requireApproval(txCtx, decision.Scope, restricted, current); err != nil {
			return err
		}
		current.PublisherID = publisher.ID
		affected, err := db.GetEngine(txCtx).ID(current.ID).Where("published_unix = 0").
			Cols("publisher_id").Update(current)
		if err != nil {
			return err
		}
		if affected != 1 {
			return publicationInputError("stale")
		}
		publication = current
		return review.record(txCtx, decision, publication, "publication_push_started")
	})
	if err != nil {
		return err
	}
	return review.push(ctx, decision, publication, publisher, path)
}

func (review *publicationReview) state(ctx context.Context, scope *branchroom_model.Scope, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) (string, error) {
	if publication.PublishedUnix != 0 {
		return "published", nil
	}
	head, err := publicationTargetHead(ctx, review.repository, review.workspace, publication.TargetRef)
	if errors.Is(err, util.ErrInvalidArgument) {
		return "stale", nil
	}
	if err != nil {
		return "", err
	}
	if publication.PublisherID != 0 {
		landed, err := review.candidateLanded(ctx, publication, head)
		if err != nil {
			return "", err
		}
		if landed {
			return "record", nil
		}
	}
	source, err := reviewHead(ctx, restricted, review.workspace, review.review.Ref)
	if errors.Is(err, util.ErrInvalidArgument) {
		return "stale", nil
	}
	if err != nil {
		return "", err
	}
	if head != publication.TargetSHA || source != publication.SourceSHA {
		return "stale", nil
	}
	if publication.ApprovedUnix == 0 {
		return "draft", nil
	}
	active, err := review.approverActive(ctx, scope, publication)
	if err != nil {
		return "", err
	}
	if !active {
		return "stale", nil
	}
	return "approved", nil
}

func (review *publicationReview) requireCurrentInputs(ctx context.Context, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) error {
	source, err := reviewHead(ctx, restricted, review.workspace, review.review.Ref)
	if errors.Is(err, util.ErrInvalidArgument) || (err == nil && source != publication.SourceSHA) {
		return publicationInputError("stale")
	}
	if err != nil {
		return err
	}
	target, err := publicationTargetHead(ctx, review.repository, review.workspace, publication.TargetRef)
	if errors.Is(err, util.ErrInvalidArgument) || (err == nil && target != publication.TargetSHA) {
		return publicationInputError("stale")
	}
	return err
}

func (review *publicationReview) approverActive(ctx context.Context, scope *branchroom_model.Scope, publication *branchroom_model.Publication) (bool, error) {
	if publication.ApprovingGrantID == 0 {
		return false, nil
	}
	grant, err := branchroom_model.GetGrantByID(ctx, publication.ApprovingGrantID)
	if errors.Is(err, util.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := timeutil.TimeStampNow()
	if grant.Action != branchroom_model.ActionPublish || grant.ScopeID != scope.ID || grant.SubjectType != branchroom_model.SubjectTypeUser ||
		grant.SubjectID != publication.ApproverID || !grant.IsActiveAt(now) {
		return false, nil
	}
	actor := Actor{Type: branchroom_model.ActorTypeUser, ID: publication.ApproverID}
	ceiling, active, err := resolveDirectUserRepositoryCeiling(ctx, review.request.RepoID, actor)
	if err != nil || !active || !ceiling.CodeRead || !ceiling.CodeWrite {
		return false, err
	}
	readGrant, _, err := findMatchingGrant(ctx, scope, Request{Actor: actor, Action: branchroom_model.ActionReadSource}, now)
	return readGrant != nil, err
}

func (review *publicationReview) requireApproval(ctx context.Context, scope *branchroom_model.Scope, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) error {
	if publication.PublishedUnix != 0 || publication.ApprovedUnix == 0 {
		return publicationInputError("approval_required")
	}
	active, err := review.approverActive(ctx, scope, publication)
	if err != nil {
		return err
	}
	if !active {
		return publicationInputError("stale")
	}
	return review.requireCurrentInputs(ctx, restricted, publication)
}

func (review *publicationReview) candidateLanded(ctx context.Context, publication *branchroom_model.Publication, head string) (bool, error) {
	if head == publication.CandidateSHA {
		return true, nil
	}
	if head == publication.TargetSHA {
		return false, nil
	}
	publicRepo := review.repository.CodeStorageRepo()
	_, kind, err := publicationObject(ctx, publicRepo, publication.CandidateSHA)
	if err != nil || kind != "commit" {
		return false, err
	}
	return publicationAncestor(ctx, publicRepo, publication.CandidateSHA, head)
}

func (review *publicationReview) push(ctx context.Context, decision Decision, publication *branchroom_model.Publication, publisher *user_model.User, path string) error {
	pushErr := git.PushFromLocal(ctx, path, review.repository, git.PushOptions{
		Branch:         publication.CandidateSHA + ":" + publication.TargetRef,
		ForceWithLease: publication.TargetRef + ":" + publication.TargetSHA,
		Env:            repo_module.PushingEnvironment(publisher, review.repository), Timeout: publicationGitTimeout,
	})
	ctx = context.WithoutCancel(ctx)
	head, err := publicationTargetHead(ctx, review.repository, review.workspace, publication.TargetRef)
	if errors.Is(err, util.ErrInvalidArgument) {
		return publicationInputError("stale")
	}
	if err != nil {
		return err
	}
	landed, err := review.candidateLanded(ctx, publication, head)
	if err != nil {
		return err
	}
	if landed {
		return review.finish(ctx, decision, publication)
	}
	if head != publication.TargetSHA {
		return publicationInputError("stale")
	}
	if rejected, ok := errors.AsType[*git.ErrPushRejected](pushErr); ok {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.publication_blocked", rejected.Message)
	}
	return errors.New("push: public branch did not accept the candidate")
}

func (review *publicationReview) finish(ctx context.Context, decision Decision, publication *branchroom_model.Publication) error {
	return db.WithTx(ctx, func(txCtx context.Context) error {
		if err := lockRepositoryLifecycleForRead(txCtx, review.request.RepoID); err != nil {
			return err
		}
		publication.PublishedUnix = timeutil.TimeStampNow()
		affected, err := db.GetEngine(txCtx).ID(publication.ID).Where("published_unix = 0").
			Cols("published_unix").Update(publication)
		if err != nil || affected == 0 {
			return err
		}
		return review.record(txCtx, decision, publication, "publication_completed")
	})
}

func (review *publicationReview) record(ctx context.Context, decision Decision, publication *branchroom_model.Publication, reason string) error {
	details, err := json.Marshal(struct {
		ReviewID      int64  `json:"review_id"`
		RevisionID    int64  `json:"revision_id"`
		PublicationID int64  `json:"publication_id"`
		SourceSHA     string `json:"source_sha"`
		TargetSHA     string `json:"target_sha"`
		CandidateSHA  string `json:"candidate_sha"`
	}{review.review.ID, publication.RevisionID, publication.ID, publication.SourceSHA, publication.TargetSHA, publication.CandidateSHA})
	if err != nil {
		return err
	}
	_, err = branchroom_model.RecordDecisionAndAudit(ctx, decision.Scope, &branchroom_model.Decision{
		ScopeID: review.workspace.ScopeID, RepoID: review.request.RepoID, ActorType: branchroom_model.ActorTypeUser,
		ActorID: review.request.UserID, GrantID: decision.GrantID, Action: branchroom_model.ActionPublish,
		ResourceType: branchroom_model.ResourceTypeWorkspace, ResourceID: workspaceResourceID(review.workspace.WorkspaceKey),
		Surface: branchroom_model.SurfaceWeb, Result: branchroom_model.DecisionResultAllow,
		ReasonCode: reason, OrdinaryAllowed: true, Details: string(details),
	})
	return err
}

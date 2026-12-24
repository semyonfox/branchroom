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
	"gitea.dev/modules/graceful"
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

func (review *publicationReview) requireWritableTarget(ctx context.Context) error {
	repository, err := repo_model.GetRepositoryByID(ctx, review.request.RepoID)
	if err != nil {
		return err
	}
	if !repository.CanContentChange() {
		return publicationInputError("read_only")
	}
	return nil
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
	if err := review.requireWritableTarget(ctx); err != nil {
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
		if err := review.requireWritableTarget(txCtx); err != nil {
			return err
		}
		state, _, err := review.state(txCtx, decision.Scope, restricted, publication)
		if err != nil {
			return err
		}
		if state != string(branchroom_model.PublicationPhaseDraft) {
			return publicationInputError("stale")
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
	state, err := review.inspect(ctx, decision.Scope, restricted, publication)
	if err != nil {
		return nil, err
	}
	responses, err := branchroom_model.ListReviewResponses(ctx, request.RevisionID)
	if err != nil {
		return nil, err
	}
	status, err := liveReviewStatus(ctx, review.workspace.ScopeID, responses)
	if err != nil {
		return nil, err
	}
	return &PublicationView{
		Review: review.review, Publication: publication, Diff: string(patch),
		ReviewStatus: status, State: state,
	}, nil
}

func ApprovePublication(ctx context.Context, request ReviewRequest, publicationID int64) error {
	review, err := getPublicationReview(ctx, request)
	if err != nil {
		return err
	}
	restricted, _, err := review.authorize(ctx)
	if err != nil {
		return err
	}
	proposal, err := branchroom_model.GetPublication(ctx, request.RevisionID, publicationID)
	if err != nil {
		return err
	}
	if proposal.PublishedUnix == 0 {
		if _, _, err := publicationPatch(ctx, restricted, proposal); err != nil {
			return err
		}
	}
	return review.write(ctx, func(txCtx context.Context, restricted gitrepo.RepositoryFacade, decision Decision) error {
		publication, err := branchroom_model.GetPublication(txCtx, request.RevisionID, publicationID)
		if err != nil {
			return err
		}
		state, _, err := review.state(txCtx, decision.Scope, restricted, publication)
		if err != nil {
			return err
		}
		switch state {
		case string(branchroom_model.PublicationPhaseApproved), string(branchroom_model.PublicationPhasePublishing),
			string(branchroom_model.PublicationPhasePublished), string(branchroom_model.PublicationPhaseLandedElsewhere):
			return nil
		case string(branchroom_model.PublicationPhaseDraft):
		default:
			return publicationInputError("stale")
		}
		publication.ApproverID = request.UserID
		publication.ApprovingGrantID = decision.GrantID
		publication.ApprovedUnix = timeutil.TimeStampNow()
		affected, err := db.GetEngine(txCtx).ID(publication.ID).Where("approved_unix = 0 AND publisher_id = 0 AND published_unix = 0").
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
	if err := review.requireWritableTarget(ctx); err != nil {
		return err
	}
	publication, err := branchroom_model.GetPublication(ctx, request.RevisionID, publicationID)
	if err != nil {
		return err
	}
	state, err := review.inspect(ctx, decision.Scope, restricted, publication)
	if err != nil {
		return err
	}
	switch state {
	case string(branchroom_model.PublicationPhasePublished), string(branchroom_model.PublicationPhaseLandedElsewhere):
		return nil
	case "record":
		if publication.ApprovedUnix == 0 {
			return publicationInputError("approval_required")
		}
		return review.finish(ctx, decision, restricted, publication)
	}
	if err := requirePublicationApproval(state); err != nil {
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
		if err := review.requireWritableTarget(txCtx); err != nil {
			return err
		}
		state, _, err := review.state(txCtx, decision.Scope, restricted, current)
		if err != nil {
			return err
		}
		if err := requirePublicationApproval(state); err != nil {
			return err
		}
		current.PublisherID = publisher.ID
		claimed, err := branchroom_model.ClaimPublicationPush(txCtx, current.ID, publisher.ID)
		if err != nil {
			return err
		}
		if !claimed {
			return publicationInputError("stale")
		}
		publication = current
		return review.record(txCtx, decision, publication, "publication_push_started")
	})
	if err != nil {
		return err
	}
	return review.push(ctx, decision, restricted, publication, publisher, path)
}

func (review *publicationReview) inspect(ctx context.Context, scope *branchroom_model.Scope, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) (string, error) {
	state, head, err := review.state(ctx, scope, restricted, publication)
	if err != nil || state != "stale" || head == "" || head == publication.TargetSHA {
		return state, err
	}
	landed, err := review.candidateLanded(ctx, publication, head)
	if landed {
		return "record", nil
	}
	return state, err
}

func (review *publicationReview) state(ctx context.Context, scope *branchroom_model.Scope, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) (state, head string, err error) {
	switch publication.Phase() {
	case branchroom_model.PublicationPhasePublished, branchroom_model.PublicationPhaseLandedElsewhere:
		return string(publication.Phase()), "", nil
	}
	head, err = publicationTargetHead(ctx, review.repository, review.workspace, publication.TargetRef)
	if errors.Is(err, util.ErrInvalidArgument) {
		return "stale", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if head != publication.TargetSHA {
		return "stale", head, nil
	}
	current, err := review.sourceCurrent(ctx, restricted, publication)
	if err != nil {
		return "", head, err
	}
	if !current {
		return "stale", head, nil
	}
	if publication.ApprovedUnix == 0 {
		return string(branchroom_model.PublicationPhaseDraft), head, nil
	}
	active, err := review.approverActive(ctx, scope, publication)
	if err != nil {
		return "", head, err
	}
	if !active {
		return "stale", head, nil
	}
	if publication.PublisherID != 0 {
		return string(branchroom_model.PublicationPhasePublishing), head, nil
	}
	return string(branchroom_model.PublicationPhaseApproved), head, nil
}

func (review *publicationReview) sourceCurrent(ctx context.Context, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) (bool, error) {
	source, err := reviewHead(ctx, restricted, review.workspace, review.review.Ref)
	if errors.Is(err, util.ErrInvalidArgument) {
		return false, nil
	}
	return source == publication.SourceSHA, err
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

func requirePublicationApproval(state string) error {
	switch state {
	case string(branchroom_model.PublicationPhaseApproved), string(branchroom_model.PublicationPhasePublishing):
		return nil
	case string(branchroom_model.PublicationPhaseDraft):
		return publicationInputError("approval_required")
	default:
		return publicationInputError("stale")
	}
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

func (review *publicationReview) push(ctx context.Context, decision Decision, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication, publisher *user_model.User, path string) error {
	pushErr := git.PushFromLocal(graceful.GetManager().ShutdownContext(), path, review.repository, git.PushOptions{
		FromCommit:     publication.CandidateSHA,
		ToRefName:      publication.TargetRef,
		ForceWithLease: publication.TargetRef + ":" + publication.TargetSHA,
		Env:            repo_module.PushingEnvironment(publisher, review.repository),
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
		return review.finish(ctx, decision, restricted, publication)
	}
	if head != publication.TargetSHA {
		return publicationInputError("stale")
	}
	if rejected, ok := errors.AsType[*git.ErrPushRejected](pushErr); ok {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.publication_blocked", rejected.Message)
	}
	return errors.New("push: public branch did not accept the candidate")
}

func (review *publicationReview) finish(ctx context.Context, decision Decision, restricted gitrepo.RepositoryFacade, publication *branchroom_model.Publication) error {
	return db.WithTx(ctx, func(txCtx context.Context) error {
		if err := lockRepositoryLifecycleForRead(txCtx, review.request.RepoID); err != nil {
			return err
		}
		reason := "publication_completed"
		current, err := review.sourceCurrent(txCtx, restricted, publication)
		if err != nil {
			return err
		}
		active, err := review.approverActive(txCtx, decision.Scope, publication)
		if err != nil {
			return err
		}
		if publication.PublisherID == 0 || !current || !active {
			reason = "publication_landed_elsewhere"
			publication.PublisherID = 0
		}
		publication.PublishedUnix = timeutil.TimeStampNow()
		finished, err := branchroom_model.FinishPublication(txCtx, publication)
		if err != nil || !finished {
			return err
		}
		return review.record(txCtx, decision, publication, reason)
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

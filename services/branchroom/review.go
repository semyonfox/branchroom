// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	branchroom_module "gitea.dev/modules/branchroom"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

const maxReviewDiffBytes = 512 * 1024

type ReviewWorkspace struct {
	Name     string
	RouteKey string
	CanWrite bool
	Reviews  []*branchroom_model.Review
}

func ListReviewWorkspaces(ctx context.Context, repoID, userID int64) ([]ReviewWorkspace, error) {
	handoffs, err := ListRepositorySourceHandoffs(ctx, ListRepositorySourceHandoffsRequest{RepoID: repoID, UserID: userID})
	if err != nil {
		return nil, err
	}
	result := make([]ReviewWorkspace, 0, len(handoffs))
	for _, handoff := range handoffs {
		workspace, err := workspaceForReview(ctx, repoID, handoff.RouteKey)
		if errors.Is(err, util.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		canWrite, err := canWriteReview(ctx, workspace.ScopeID, userID)
		if err != nil {
			return nil, err
		}
		reviews, err := branchroom_model.ListReviews(ctx, workspace.ID)
		if err != nil {
			return nil, err
		}
		result = append(result, ReviewWorkspace{Name: handoff.ScopeName, RouteKey: handoff.RouteKey, CanWrite: canWrite, Reviews: reviews})
	}
	if len(result) == 0 {
		return nil, workspaceReadNotFound()
	}
	return result, nil
}

type ReviewRequest struct {
	RepoID     int64
	UserID     int64
	RouteKey   string
	ReviewID   int64
	RevisionID int64
}

type reviewAuditTarget struct {
	ReviewID   int64
	RevisionID int64
}

func (target reviewAuditTarget) details() string {
	if target == (reviewAuditTarget{}) {
		return ""
	}
	return fmt.Sprintf(`{"review_id":%d,"revision_id":%d}`, target.ReviewID, target.RevisionID)
}

func (request ReviewRequest) readRequest() authorizeWorkspaceReadRequest {
	return authorizeWorkspaceReadRequest{
		RepoID: request.RepoID, RouteKey: request.RouteKey, UserID: request.UserID, Review: request.auditTarget(),
	}
}

func (request ReviewRequest) auditTarget() reviewAuditTarget {
	return reviewAuditTarget{ReviewID: request.ReviewID, RevisionID: request.RevisionID}
}

type ReviewView struct {
	Review        *branchroom_model.Review
	Revision      *branchroom_model.ReviewRevision
	Revisions     []*branchroom_model.ReviewRevision
	Responses     []*branchroom_model.ReviewResponse
	Status        branchroom_model.ReviewVerdict
	BaseSHA       string
	Diff          string
	DiffTruncated bool
	CanWrite      bool
	CanPublish    bool
	Publications  []*branchroom_model.Publication
}

func ReadReview(ctx context.Context, request ReviewRequest) (*ReviewView, error) {
	review, workspace, err := reviewWorkspace(ctx, request)
	if err != nil {
		return nil, err
	}
	if request.RevisionID == 0 {
		var latest branchroom_model.ReviewRevision
		if _, err := db.GetEngine(ctx).Cols("id").Where("review_id = ?", review.ID).Desc("id").Get(&latest); err != nil {
			return nil, err
		}
		request.RevisionID = latest.ID
	}
	store, err := authorizeWorkspaceRead(ctx, request.readRequest())
	if err != nil {
		return nil, err
	}
	revisions, err := branchroom_model.ListReviewRevisions(ctx, review.ID)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(revisions, func(candidate *branchroom_model.ReviewRevision) bool {
		return candidate.ID == request.RevisionID
	})
	if index < 0 {
		return nil, workspaceReadNotFound()
	}
	revision := revisions[index]
	diff, truncated, err := readReviewDiff(ctx, store, workspace, revision)
	if err != nil {
		return nil, err
	}
	responses, err := branchroom_model.ListReviewResponses(ctx, revision.ID)
	if err != nil {
		return nil, err
	}
	status, err := liveReviewStatus(ctx, workspace.ScopeID, responses)
	if err != nil {
		return nil, err
	}
	canWrite, err := canWriteReview(ctx, workspace.ScopeID, request.UserID)
	if err != nil {
		return nil, err
	}
	canPublish, err := canPublishReview(ctx, request, workspace.ScopeID)
	if err != nil {
		return nil, err
	}
	var publications []*branchroom_model.Publication
	if canPublish {
		publications, err = branchroom_model.ListPublications(ctx, revision.ID)
		if err != nil {
			return nil, err
		}
	}
	return &ReviewView{
		Review: review, Revision: revision, Revisions: revisions, Responses: responses,
		Status: status, BaseSHA: workspace.PublicBaseSHA, Diff: diff, DiffTruncated: truncated, CanWrite: canWrite, CanPublish: canPublish, Publications: publications,
	}, nil
}

func liveReviewStatus(ctx context.Context, scopeID int64, responses []*branchroom_model.ReviewResponse) (branchroom_model.ReviewVerdict, error) {
	verdicts := make(map[int64]branchroom_model.ReviewVerdict)
	for _, response := range responses {
		if response.Verdict != branchroom_model.ReviewComment {
			verdicts[response.AuthorID] = response.Verdict
		}
	}
	status := branchroom_model.ReviewComment
	for authorID, verdict := range verdicts {
		allowed, err := canWriteReview(ctx, scopeID, authorID)
		if err != nil {
			return "", err
		}
		if !allowed {
			continue
		}
		if verdict == branchroom_model.ReviewRequestChanges {
			return verdict, nil
		}
		status = verdict
	}
	return status, nil
}

func readReviewDiff(ctx context.Context, store gitrepo.RepositoryFacade, workspace *branchroom_model.Workspace, revision *branchroom_model.ReviewRevision) (string, bool, error) {
	if !workspaceBaseMatchesRepositoryObjectFormat(revision.CommitSHA, workspace.ObjectFormatName) {
		return "", false, workspaceReadNotFound()
	}
	input := revision.CommitSHA + " " + workspace.PublicBaseSHA
	command := gitcmd.NewCommand("diff-tree", "--stdin", "--always", "--format=%H", "-r", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch").
		WithStdinBytes(input + "\n").WithRepo(store).WithTimeout(10 * time.Second)
	reader, closeReader := command.MakeStdoutPipe()
	defer closeReader()
	var diff []byte
	err := command.WithPipelineFunc(func(ctx gitcmd.Context) error {
		var err error
		diff, err = io.ReadAll(io.LimitReader(reader, maxReviewDiffBytes+1))
		if err == nil && len(diff) > maxReviewDiffBytes {
			return ctx.CancelPipeline(nil)
		}
		return err
	}).RunWithStderr(ctx)
	if err != nil {
		return "", false, fmt.Errorf("readReviewDiff: %w", err.Unwrap())
	}
	truncated := len(diff) > maxReviewDiffBytes
	header, patch, ok := bytes.Cut(diff[:min(len(diff), maxReviewDiffBytes)], []byte("\n"))
	if !ok || !bytes.Equal(header, []byte(revision.CommitSHA)) {
		return "", false, errors.New("readReviewDiff: Git did not resolve the pinned revision")
	}
	patch = bytes.TrimPrefix(patch, []byte("---\n"))
	return string(patch), truncated, nil
}

func CreateReview(ctx context.Context, request ReviewRequest, title, branch string) (int64, error) {
	workspace, err := workspaceForReview(ctx, request.RepoID, request.RouteKey)
	if err != nil {
		return 0, err
	}
	store, _, err := authorizeReviewWrite(ctx, request, workspace)
	if err != nil {
		return 0, err
	}
	title = strings.TrimSpace(title)
	if title == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > 255 {
		return 0, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.review_invalid_title")
	}
	ref := git.BranchPrefix + branch
	if branchroom_module.CheckRestrictedBranchRef(ref) != nil {
		return 0, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.review_invalid_branch")
	}
	sha, err := reviewHead(ctx, store, workspace, ref)
	if err != nil {
		return 0, err
	}
	target, err := writeReview(ctx, request, workspace, func(txCtx context.Context, store gitrepo.RepositoryFacade) (reviewAuditTarget, error) {
		review, err := branchroom_model.GetReviewByRef(txCtx, workspace.ID, ref)
		if err == nil {
			return reviewAuditTarget{ReviewID: review.ID}, nil
		}
		if !errors.Is(err, util.ErrNotExist) {
			return reviewAuditTarget{}, err
		}
		if err := recheckReviewHead(txCtx, store, workspace, ref, sha); err != nil {
			return reviewAuditTarget{}, err
		}
		review = &branchroom_model.Review{RepoID: request.RepoID, WorkspaceID: workspace.ID, Ref: ref, Title: title, CreatedByID: request.UserID}
		if err := branchroom_model.InsertReview(txCtx, review); err != nil {
			return reviewAuditTarget{}, err
		}
		return insertReviewRevision(txCtx, review.ID, sha, request.UserID)
	})
	return target.ReviewID, err
}

func AddReviewRevision(ctx context.Context, request ReviewRequest) (int64, error) {
	review, workspace, err := reviewWorkspace(ctx, request)
	if err != nil {
		return 0, err
	}
	store, _, err := authorizeReviewWrite(ctx, request, workspace)
	if err != nil {
		return 0, err
	}
	sha, err := reviewHead(ctx, store, workspace, review.Ref)
	if err != nil {
		return 0, err
	}
	target, err := writeReview(ctx, request, workspace, func(txCtx context.Context, store gitrepo.RepositoryFacade) (reviewAuditTarget, error) {
		if err := recheckReviewHead(txCtx, store, workspace, review.Ref, sha); err != nil {
			return reviewAuditTarget{}, err
		}
		revisions, err := branchroom_model.ListReviewRevisions(txCtx, review.ID)
		if err != nil {
			return reviewAuditTarget{}, err
		}
		for _, revision := range revisions {
			if revision.CommitSHA == sha {
				return reviewAuditTarget{ReviewID: review.ID, RevisionID: revision.ID}, nil
			}
		}
		return insertReviewRevision(txCtx, review.ID, sha, request.UserID)
	})
	return target.RevisionID, err
}

func insertReviewRevision(ctx context.Context, reviewID int64, sha string, userID int64) (reviewAuditTarget, error) {
	revision := &branchroom_model.ReviewRevision{ReviewID: reviewID, CommitSHA: sha, CreatedByID: userID}
	err := db.Insert(ctx, revision)
	return reviewAuditTarget{ReviewID: reviewID, RevisionID: revision.ID}, err
}

func SubmitReviewResponse(ctx context.Context, request ReviewRequest, verdict branchroom_model.ReviewVerdict, body string) error {
	review, workspace, err := reviewWorkspace(ctx, request)
	if err != nil {
		return err
	}
	_, err = writeReview(ctx, request, workspace, func(txCtx context.Context, _ gitrepo.RepositoryFacade) (reviewAuditTarget, error) {
		has, err := db.GetEngine(txCtx).Where("review_id = ? AND id = ?", review.ID, request.RevisionID).Exist(new(branchroom_model.ReviewRevision))
		if err != nil {
			return reviewAuditTarget{}, err
		}
		if !has {
			return reviewAuditTarget{}, workspaceReadNotFound()
		}
		body = strings.TrimSpace(body)
		length := 0
		for _, character := range body {
			length += utf16.RuneLen(character) // matches the textarea's maxlength units
		}
		if !utf8.ValidString(body) || length > 16*1024 || (verdict == branchroom_model.ReviewComment && body == "") {
			return reviewAuditTarget{}, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.review_invalid_comment")
		}
		switch verdict {
		case branchroom_model.ReviewComment, branchroom_model.ReviewApprove, branchroom_model.ReviewRequestChanges:
		default:
			return reviewAuditTarget{}, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.review_invalid_verdict")
		}
		return request.auditTarget(), db.Insert(txCtx, &branchroom_model.ReviewResponse{
			RevisionID: request.RevisionID, AuthorID: request.UserID, Verdict: verdict, Body: body,
		})
	})
	return err
}

func reviewHead(ctx context.Context, store gitrepo.RepositoryFacade, workspace *branchroom_model.Workspace, ref string) (string, error) {
	sha, _, err := gitcmd.NewCommand("cat-file", "--batch-check=%(objectname) %(objecttype)").
		WithStdinBytes(ref + "\n").WithRepo(store).WithTimeout(time.Second).RunStdString(ctx)
	if err != nil {
		return "", fmt.Errorf("reviewHead: %w", err.Unwrap())
	}
	oid, objectType, _ := strings.Cut(strings.TrimSpace(sha), " ")
	if objectType != "commit" || !workspaceBaseMatchesRepositoryObjectFormat(oid, workspace.ObjectFormatName) {
		return "", util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.review_invalid_branch")
	}
	return oid, nil
}

func recheckReviewHead(ctx context.Context, store gitrepo.RepositoryFacade, workspace *branchroom_model.Workspace, ref, sha string) error {
	// only the bounded ref lookup runs while the write transaction holds the workspace lock
	current, err := reviewHead(ctx, store, workspace, ref)
	if err != nil {
		return err
	}
	if current != sha {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.branchroom.review_branch_changed")
	}
	return nil
}

func canWriteReview(ctx context.Context, scopeID, userID int64) (bool, error) {
	_, err := branchroom_model.GetActiveDirectUserGrantAt(ctx, scopeID, userID, branchroom_model.ActionWriteReview, timeutil.TimeStampNow())
	if errors.Is(err, util.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func workspaceForReview(ctx context.Context, repoID int64, routeKey string) (*branchroom_model.Workspace, error) {
	if !branchroom_model.IsWorkspaceRouteKey(routeKey) {
		return nil, workspaceReadNotFound()
	}
	return branchroom_model.GetWorkspaceByRouteKeyAndRepoID(ctx, routeKey, repoID)
}

func reviewWorkspace(ctx context.Context, request ReviewRequest) (*branchroom_model.Review, *branchroom_model.Workspace, error) {
	workspace, err := workspaceForReview(ctx, request.RepoID, request.RouteKey)
	if err != nil {
		return nil, nil, err
	}
	review, err := branchroom_model.GetReview(ctx, request.RepoID, workspace.ID, request.ReviewID)
	return review, workspace, err
}

func authorizeReviewWrite(ctx context.Context, request ReviewRequest, workspace *branchroom_model.Workspace) (gitrepo.RepositoryFacade, Decision, error) {
	store, err := authorizeWorkspaceRead(ctx, request.readRequest())
	if err != nil {
		return nil, Decision{}, err
	}
	actor := Actor{Type: branchroom_model.ActorTypeUser, ID: request.UserID}
	ceiling, _, err := resolveDirectUserRepositoryCeiling(ctx, workspace.RepoID, actor)
	if err != nil {
		return nil, Decision{}, err
	}
	decision, err := NewDBEvaluator().Evaluate(ctx, Request{
		ScopeID: workspace.ScopeID, RepoID: workspace.RepoID, Actor: actor, Ceiling: ceiling,
		Action: branchroom_model.ActionWriteReview, ResourceType: branchroom_model.ResourceTypeWorkspace,
		ResourceID: workspaceResourceID(workspace.WorkspaceKey), Surface: branchroom_model.SurfaceWeb, review: request.auditTarget(),
	})
	if err == nil && !decision.Allowed {
		err = workspaceReadNotFound()
	}
	return store, decision, err
}

func writeReview(ctx context.Context, request ReviewRequest, workspace *branchroom_model.Workspace, write func(context.Context, gitrepo.RepositoryFacade) (reviewAuditTarget, error)) (reviewAuditTarget, error) {
	var userError error
	result, err := db.WithTx2(ctx, func(txCtx context.Context) (reviewAuditTarget, error) {
		store, decision, err := authorizeReviewWrite(txCtx, request, workspace)
		if err != nil {
			if errors.Is(err, util.ErrNotExist) {
				userError = err
				return reviewAuditTarget{}, nil
			}
			return reviewAuditTarget{}, err
		}
		target, err := write(txCtx, store)
		if errors.Is(err, util.ErrNotExist) || errors.Is(err, util.ErrInvalidArgument) {
			userError = err
			return reviewAuditTarget{}, nil
		}
		if err != nil {
			return reviewAuditTarget{}, err
		}
		if target != request.auditTarget() {
			_, err = branchroom_model.RecordDecisionAndAudit(txCtx, decision.Scope, &branchroom_model.Decision{
				ScopeID: workspace.ScopeID, RepoID: workspace.RepoID, ActorType: branchroom_model.ActorTypeUser,
				ActorID: request.UserID, GrantID: decision.GrantID, Action: branchroom_model.ActionWriteReview,
				ResourceType: branchroom_model.ResourceTypeWorkspace, ResourceID: workspaceResourceID(workspace.WorkspaceKey),
				Surface: branchroom_model.SurfaceWeb, Result: branchroom_model.DecisionResultAllow,
				ReasonCode: "review_revision_selected", OrdinaryAllowed: true, Details: target.details(),
			})
		}
		return target, err
	})
	if err != nil {
		return result, err
	}
	return result, userError
}

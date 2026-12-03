// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	branchroom_module "gitea.dev/modules/branchroom"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/setting"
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
	if !setting.Branchroom.Enabled {
		return nil, workspaceReadNotFound()
	}
	workspaces, err := branchroom_model.FindWorkspacesByRepoID(ctx, repoID)
	if err != nil {
		return nil, err
	}
	var result []ReviewWorkspace
	for _, workspace := range workspaces {
		_, err := authorizeWorkspaceRead(ctx, authorizeWorkspaceReadRequest{
			RepoID: repoID, UserID: userID, WorkspaceKey: workspace.WorkspaceKey, Web: true, Silent: true,
		})
		if errors.Is(err, util.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scope, err := branchroom_model.GetScopeByID(ctx, workspace.ScopeID)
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
		result = append(result, ReviewWorkspace{Name: scope.Name, RouteKey: workspace.RouteKey, CanWrite: canWrite, Reviews: reviews})
	}
	if len(result) == 0 {
		return nil, workspaceReadNotFound()
	}
	return result, nil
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
}

func ReadReview(ctx context.Context, repoID, userID, reviewID, revisionID int64) (*ReviewView, error) {
	review, workspace, err := reviewWorkspace(ctx, repoID, reviewID)
	if err != nil {
		return nil, err
	}
	store, err := authorizeWorkspaceRead(ctx, reviewReadRequest(workspace, userID))
	if err != nil {
		return nil, err
	}
	revisions, err := branchroom_model.ListReviewRevisions(ctx, review.ID)
	if err != nil {
		return nil, err
	}
	if len(revisions) == 0 {
		return nil, workspaceReadNotFound()
	}
	revision := revisions[0]
	if revisionID != 0 {
		index := slices.IndexFunc(revisions, func(candidate *branchroom_model.ReviewRevision) bool { return candidate.ID == revisionID })
		if index < 0 {
			return nil, workspaceReadNotFound()
		}
		revision = revisions[index]
	}
	diff, truncated, err := readReviewDiff(ctx, store, workspace, revision)
	if err != nil {
		return nil, err
	}
	responses, err := branchroom_model.ListReviewResponses(ctx, revision.ID)
	if err != nil {
		return nil, err
	}
	canWrite, err := canWriteReview(ctx, workspace.ScopeID, userID)
	if err != nil {
		return nil, err
	}
	return &ReviewView{
		Review: review, Revision: revision, Revisions: revisions, Responses: responses,
		Status: reviewStatus(responses), BaseSHA: workspace.PublicBaseSHA, Diff: diff, DiffTruncated: truncated, CanWrite: canWrite,
	}, nil
}

func reviewStatus(responses []*branchroom_model.ReviewResponse) branchroom_model.ReviewVerdict {
	verdicts := make(map[int64]branchroom_model.ReviewVerdict)
	for _, response := range responses {
		if response.Verdict != branchroom_model.ReviewComment {
			verdicts[response.AuthorID] = response.Verdict
		}
	}
	status := branchroom_model.ReviewComment
	for _, verdict := range verdicts {
		if verdict == branchroom_model.ReviewRequestChanges {
			return verdict
		}
		status = verdict
	}
	return status
}

func readReviewDiff(ctx context.Context, store gitrepo.RepositoryFacade, workspace *branchroom_model.Workspace, revision *branchroom_model.ReviewRevision) (string, bool, error) {
	if !workspaceBaseMatchesRepositoryObjectFormat(revision.CommitSHA, workspace.ObjectFormatName) {
		return "", false, workspaceReadNotFound()
	}
	command := gitcmd.NewCommand("diff-tree", "--stdin", "--no-commit-id", "-r", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch").
		WithStdinBytes(revision.CommitSHA + " " + workspace.PublicBaseSHA + "\n").WithRepo(store).WithTimeout(10 * time.Second)
	reader, closeReader := command.MakeStdoutPipe()
	defer closeReader()
	var diff []byte
	err := command.WithPipelineFunc(func(gitcmd.Context) error {
		var err error
		diff, err = io.ReadAll(io.LimitReader(reader, maxReviewDiffBytes+1))
		closeReader()
		return err
	}).RunWithStderr(ctx)
	if len(diff) > maxReviewDiffBytes {
		return string(diff[:maxReviewDiffBytes]), true, nil
	}
	if err != nil {
		return "", false, workspaceReadNotFound()
	}
	return string(diff), false, nil
}

func CreateReview(ctx context.Context, repoID, userID int64, routeKey, title, branch string) (int64, error) {
	workspace, err := branchroom_model.GetWorkspaceByRouteKeyAndRepoID(ctx, routeKey, repoID)
	if err != nil {
		return 0, err
	}
	return writeReview(ctx, workspace, userID, func(txCtx context.Context, store gitrepo.RepositoryFacade) (int64, error) {
		title = strings.TrimSpace(title)
		ref := git.BranchPrefix + branch
		if title == "" || !utf8.ValidString(title) || len(title) > 255 || branchroom_module.CheckRestrictedBranchRef(ref) != nil {
			return 0, workspaceReadNotFound()
		}
		review, err := branchroom_model.GetReviewByRef(txCtx, workspace.ID, ref)
		switch {
		case err == nil && review.Ref == ref:
			return review.ID, nil
		case err == nil:
			return 0, workspaceReadNotFound()
		case !errors.Is(err, util.ErrNotExist):
			return 0, err
		}
		sha, err := reviewHead(txCtx, store, workspace, ref)
		if err != nil {
			return 0, err
		}
		review = &branchroom_model.Review{RepoID: repoID, WorkspaceID: workspace.ID, Ref: ref, Title: title, CreatedByID: userID}
		if err := branchroom_model.InsertReview(txCtx, review); err != nil {
			return 0, err
		}
		if err := db.Insert(txCtx, &branchroom_model.ReviewRevision{ReviewID: review.ID, CommitSHA: sha, CreatedByID: userID}); err != nil {
			return 0, err
		}
		return review.ID, nil
	})
}

func AddReviewRevision(ctx context.Context, repoID, userID, reviewID int64) (int64, error) {
	review, workspace, err := reviewWorkspace(ctx, repoID, reviewID)
	if err != nil {
		return 0, err
	}
	return writeReview(ctx, workspace, userID, func(txCtx context.Context, store gitrepo.RepositoryFacade) (int64, error) {
		sha, err := reviewHead(txCtx, store, workspace, review.Ref)
		if err != nil {
			return 0, err
		}
		revisions, err := branchroom_model.ListReviewRevisions(txCtx, review.ID)
		if err != nil {
			return 0, err
		}
		for _, revision := range revisions {
			if revision.CommitSHA == sha {
				return revision.ID, nil
			}
		}
		newRevision := &branchroom_model.ReviewRevision{ReviewID: review.ID, CommitSHA: sha, CreatedByID: userID}
		if err := db.Insert(txCtx, newRevision); err != nil {
			return 0, err
		}
		return newRevision.ID, nil
	})
}

func SubmitReviewResponse(ctx context.Context, repoID, userID, reviewID, revisionID int64, verdict branchroom_model.ReviewVerdict, body string) error {
	review, workspace, err := reviewWorkspace(ctx, repoID, reviewID)
	if err != nil {
		return err
	}
	_, err = writeReview(ctx, workspace, userID, func(txCtx context.Context, _ gitrepo.RepositoryFacade) (int64, error) {
		body = strings.TrimSpace(body)
		if !utf8.ValidString(body) || len(body) > 16*1024 || (verdict == branchroom_model.ReviewComment && body == "") {
			return 0, workspaceReadNotFound()
		}
		switch verdict {
		case branchroom_model.ReviewComment, branchroom_model.ReviewApprove, branchroom_model.ReviewRequestChanges:
		default:
			return 0, workspaceReadNotFound()
		}
		has, err := db.GetEngine(txCtx).Where("review_id = ? AND id = ?", review.ID, revisionID).Exist(new(branchroom_model.ReviewRevision))
		if err != nil {
			return 0, err
		}
		if !has {
			return 0, workspaceReadNotFound()
		}
		return revisionID, db.Insert(txCtx, &branchroom_model.ReviewResponse{
			RevisionID: revisionID, AuthorID: userID, Verdict: verdict, Body: body,
		})
	})
	return err
}

func reviewHead(ctx context.Context, store gitrepo.RepositoryFacade, workspace *branchroom_model.Workspace, ref string) (string, error) {
	if branchroom_module.CheckRestrictedBranchRef(ref) != nil {
		return "", workspaceReadNotFound()
	}
	repo, err := git.OpenRepository(ctx, store)
	if err != nil {
		return "", workspaceReadNotFound()
	}
	defer repo.Close()
	sha, err := repo.GetRefCommitID(ctx, ref)
	if err != nil || !workspaceBaseMatchesRepositoryObjectFormat(sha, workspace.ObjectFormatName) {
		return "", workspaceReadNotFound()
	}
	commit, err := repo.GetCommit(ctx, sha)
	if err != nil {
		return "", workspaceReadNotFound()
	}
	return commit.ID.String(), nil
}

func canWriteReview(ctx context.Context, scopeID, userID int64) (bool, error) {
	_, err := branchroom_model.GetActiveDirectUserGrantAt(ctx, scopeID, userID, branchroom_model.ActionWriteReview, timeutil.TimeStampNow())
	if errors.Is(err, util.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func reviewWorkspace(ctx context.Context, repoID, reviewID int64) (*branchroom_model.Review, *branchroom_model.Workspace, error) {
	review, err := branchroom_model.GetReview(ctx, repoID, reviewID)
	if err != nil {
		return nil, nil, err
	}
	workspace, err := branchroom_model.GetWorkspaceByID(ctx, review.WorkspaceID)
	if err != nil {
		return nil, nil, err
	}
	if workspace.RepoID != repoID {
		return nil, nil, workspaceReadNotFound()
	}
	return review, workspace, nil
}

func reviewReadRequest(workspace *branchroom_model.Workspace, userID int64) authorizeWorkspaceReadRequest {
	return authorizeWorkspaceReadRequest{RepoID: workspace.RepoID, WorkspaceKey: workspace.WorkspaceKey, UserID: userID, Web: true}
}

func writeReview(ctx context.Context, workspace *branchroom_model.Workspace, userID int64, write func(context.Context, gitrepo.RepositoryFacade) (int64, error)) (int64, error) {
	id, err := db.WithTx2(ctx, func(txCtx context.Context) (int64, error) {
		store, err := authorizeWorkspaceRead(txCtx, reviewReadRequest(workspace, userID))
		if errors.Is(err, util.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		actor := Actor{Type: branchroom_model.ActorTypeUser, ID: userID}
		ceiling, _, err := resolveDirectUserRepositoryCeiling(txCtx, workspace.RepoID, actor)
		if err != nil {
			return 0, err
		}
		decision, err := NewDBEvaluator().Evaluate(txCtx, Request{
			ScopeID: workspace.ScopeID, RepoID: workspace.RepoID, Actor: actor, Ceiling: ceiling,
			Action: branchroom_model.ActionWriteReview, ResourceType: branchroom_model.ResourceTypeWorkspace,
			ResourceID: workspaceResourceID(workspace.WorkspaceKey), Surface: branchroom_model.SurfaceWeb,
		})
		if err != nil || !decision.Allowed {
			return 0, err
		}
		id, err := write(txCtx, store)
		if errors.Is(err, util.ErrNotExist) {
			return 0, nil
		}
		return id, err
	})
	if id == 0 && err == nil {
		return 0, workspaceReadNotFound()
	}
	return id, err
}

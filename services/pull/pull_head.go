// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"fmt"

	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	branchroom_service "gitea.dev/services/branchroom"
)

// PushToBaseRepo fetches the head branch commit into the base repository and points the PR head ref at it.
// FIXME: Only update refs that actually changed?
func PushToBaseRepo(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) error {
	headCommitID, err := checkedHeadCommit(ctx, doer, pr)
	if err != nil {
		return err
	}
	return pushCommitToBaseRepo(ctx, pr, headCommitID)
}

// checkedHeadCommit resolves the head branch and refuses it when the poster can't read it or doer may not copy its commits into the base repository
func checkedHeadCommit(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) (string, error) {
	if err := pr.LoadHeadRepo(ctx); err != nil {
		return "", err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return "", err
	}
	if canRead, err := canPosterReadHeadRepo(ctx, pr); err != nil {
		return "", err
	} else if !canRead {
		return "", util.NewPermissionDeniedErrorf("the poster of the pull request can't read the head repository")
	}
	headCommitID, err := git.GetFullCommitID(ctx, pr.HeadRepo, git.BranchPrefix+pr.HeadBranch)
	if err != nil {
		return "", err
	}
	return headCommitID, branchroom_service.CheckPullRequestHead(ctx, doer, pr.BaseRepo, pr.HeadRepo, pr.HeadBranch, headCommitID)
}

// fetchHeadCommit fetches the head branch commit into the base repository without moving the PR head ref
func fetchHeadCommit(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) (string, error) {
	headCommitID, err := checkedHeadCommit(ctx, doer, pr)
	if err != nil {
		return "", err
	}
	return headCommitID, fetchCommitToBaseRepo(ctx, pr, headCommitID)
}

func fetchCommitToBaseRepo(ctx context.Context, pr *issues_model.PullRequest, headCommitID string) error {
	// fetch, not push: pushing objects FetchRemoteTempCommit already fetched races background repacks
	if err := git.FetchRemoteTempCommit(ctx, pr.BaseRepo, pr.HeadRepo, headCommitID); err != nil {
		return fmt.Errorf("unable to fetch head branch %s:%s into base repo %s, err: %w",
			pr.HeadRepo.FullName(), pr.HeadBranch, pr.BaseRepo.FullName(), err)
	}
	return nil
}

func pushCommitToBaseRepo(ctx context.Context, pr *issues_model.PullRequest, headCommitID string) error {
	log.Trace("PushToBaseRepo[%d]: updating base repo ref '%s'", pr.BaseRepoID, pr.GetGitHeadRefName())
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if err := fetchCommitToBaseRepo(ctx, pr, headCommitID); err != nil {
		return err
	}
	return updateHeadRef(ctx, pr, headCommitID)
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
)

// targetAfterBranchDeletion finds where the commits of a deleted branch landed, empty if they didn't.
// Moving its children anyway would put unmerged commits behind the approvals of their smaller diffs.
func targetAfterBranchDeletion(ctx context.Context, repo *repo_model.Repository, branch, commitID string) (string, error) {
	if !setting.Repository.PullRequest.RetargetChildrenOnMerge {
		return "", nil
	}
	parent, err := issues_model.GetLatestPullRequestByHeadInfo(ctx, repo.ID, branch)
	if err != nil {
		return "", err
	}
	if parent != nil && parent.HasMerged && parent.BaseRepoID == repo.ID {
		// the saved head tells this merge from an older one of a reused branch name
		head, err := git.GetFullCommitID(ctx, repo, parent.GetGitHeadRefName())
		if err != nil && !git.IsErrNotExist(err) {
			return "", err
		}
		if err == nil && head == commitID {
			if reachable, err := git.IsCommitInBranch(ctx, repo, parent.MergedCommitID, parent.BaseBranch); err == nil && reachable {
				return parent.BaseBranch, nil
			}
		}
	}
	landed, err := git.IsCommitInBranch(ctx, repo, commitID, repo.DefaultBranch)
	if err != nil || !landed {
		return "", err
	}
	return repo.DefaultBranch, nil
}

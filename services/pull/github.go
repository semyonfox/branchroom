// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
)

const (
	BlockerGitHubInCharge ReadinessBlocker = "github_in_charge"
	BlockerGitHubPending  ReadinessBlocker = "github_merge_pending"
	BlockerGitHubNotReady ReadinessBlocker = "github_not_ready"
	BlockerGitHubMissing  ReadinessBlocker = "github_missing"
)

// addGitHubState adds what GitHub knows about a pull request that is merged there
func (r *Readiness) addGitHubState(ctx context.Context, pr *issues_model.PullRequest) error {
	mode, err := repo_model.GetGitHubSyncMode(ctx, pr.BaseRepoID)
	if err != nil || !mode.OwnsMerges() || pr.HasMerged {
		return err
	}
	if mode != repo_model.GitHubSyncWork {
		r.Blockers = append(r.Blockers, BlockerGitHubInCharge)
	} else if item, err := repo_model.GetGitHubSyncItemByLocal(ctx, pr.BaseRepoID, repo_model.GitHubItemIssue, pr.IssueID); err != nil {
		return err
	} else if item == nil || item.RemoteID == 0 {
		r.Blockers = append(r.Blockers, BlockerGitHubMissing) // the next sync opens it there
		return nil
	}
	merge, err := repo_model.GetGitHubMerge(ctx, pr.ID)
	if err != nil {
		return err
	}
	if merge.Waiting() {
		r.Blockers = append(r.Blockers, BlockerGitHubPending)
	}
	known, err := repo_model.GetGitHubPull(ctx, pr.ID)
	if err != nil || known == nil {
		return err
	}
	if known.Draft && !r.Draft {
		r.Draft = true
		r.Blockers = append(r.Blockers, BlockerDraft)
	}
	switch known.MergeableState {
	case "blocked", "behind", "dirty":
		r.Blockers = append(r.Blockers, BlockerGitHubNotReady)
	}
	return nil
}

// commitsGoPublicOnGitHub says whether a commit made here may end up in a public repository on GitHub, whose readers have
// no use for a link to this site. A private repository never writes to a public one.
func commitsGoPublicOnGitHub(ctx context.Context, repo *repo_model.Repository) (bool, error) {
	mode, err := repo_model.GetGitHubSyncMode(ctx, repo.ID)
	return mode != repo_model.GitHubSyncOff && !repo.IsPrivate, err
}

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
)

// addGitHubState adds what GitHub knows about a pull request that is merged there
func (r *Readiness) addGitHubState(ctx context.Context, pr *issues_model.PullRequest) error {
	mode, err := repo_model.GetGitHubSyncMode(ctx, pr.BaseRepoID)
	if err != nil || !mode.OwnsMerges() || pr.HasMerged {
		return err
	}
	if mode != repo_model.GitHubSyncWork {
		r.Blockers = append(r.Blockers, BlockerGitHubInCharge)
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

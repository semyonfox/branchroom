// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"slices"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

// the queue builds and tests its own merge when the base moves
func pullsToRefresh(ctx context.Context, prs issues_model.PullRequestList) issues_model.PullRequestList {
	ids := make([]int64, len(prs))
	for i, pr := range prs {
		ids[i] = pr.ID
	}
	queued, err := pull_model.GetQueuedPullIDs(ctx, ids)
	if err != nil {
		log.Error("GetQueuedPullIDs: %v", err)
	} else {
		prs = slices.DeleteFunc(prs, func(pr *issues_model.PullRequest) bool { return queued.Contains(pr.ID) })
	}
	if setting.Repository.PullRequest.DelayCheckForInactiveDays >= 0 {
		for chunk := range slices.Chunk(prs, db.DefaultMaxInSize) {
			if _, err := chunk.LoadIssues(ctx); err != nil {
				log.Error("pullsToRefresh: %v", err) // missing issues are retried by the individual check
			}
		}
	}
	return prs
}

// RefreshDequeued catches up on the base pushes skipped while the pull request was queued
func RefreshDequeued(ctx context.Context, pr *issues_model.PullRequest) {
	if err := syncCommitDivergence(ctx, pr); errors.Is(err, util.ErrNotExist) {
		return // the base branch is gone
	} else if err != nil {
		log.Error("syncCommitDivergence of %-v: %v", pr, err)
		return
	}
	StartPullRequestCheckImmediately(ctx, pr)
}

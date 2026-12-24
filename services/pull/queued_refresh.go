// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"slices"

	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
)

// withoutQueued leaves out queued pull requests when their base moves, the queue builds and tests its own merge of them
func withoutQueued(ctx context.Context, prs issues_model.PullRequestList) issues_model.PullRequestList {
	ids := make([]int64, len(prs))
	for i, pr := range prs {
		ids[i] = pr.ID
	}
	queued, err := pull_model.GetQueuedPullIDs(ctx, ids)
	if err != nil {
		log.Error("GetQueuedPullIDs: %v", err)
		return prs
	}
	return slices.DeleteFunc(prs, func(pr *issues_model.PullRequest) bool { return queued.Contains(pr.ID) })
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

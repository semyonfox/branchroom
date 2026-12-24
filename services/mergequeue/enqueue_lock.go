// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"

	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	"gitea.dev/modules/globallock"
)

// withEnqueueLock skips the branch lock for a new last entry, a queue pass can hold it for seconds and only works on the rows it loaded
func withEnqueueLock(ctx context.Context, pr *issues_model.PullRequest, jump bool, f func(context.Context) error) error {
	if !jump {
		return f(ctx)
	}
	return globallock.LockAndDo(ctx, pull_model.MergeQueueLockKey(pr.BaseRepoID, pr.BaseBranch), f)
}

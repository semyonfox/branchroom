// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	pull_model "gitea.dev/models/pull"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"

	"xorm.io/builder"
)

// clearLostChecks finds entries that a restart stopped between saving "awaiting checks" and starting the checks.
// invalidating them lets the next pass build and announce them again
func clearLostChecks(ctx context.Context) {
	branches, err := pull_model.GetMergeQueueBranches(ctx, builder.Gt{"checks_started_unix": 0})
	if err != nil {
		log.Error("GetMergeQueueBranches: %v", err)
		return
	}
	for _, branch := range branches {
		if err := globallock.LockAndDo(ctx, pull_model.MergeQueueLockKey(branch.RepoID, branch.Branch), func(ctx context.Context) error {
			return clearLostChecksOfBranch(ctx, branch)
		}); err != nil {
			log.Error("clearLostChecks of repo %d branch %s: %v", branch.RepoID, branch.Branch, err)
		}
		addToQueue(branch.RepoID, branch.Branch)
	}
}

func clearLostChecksOfBranch(ctx context.Context, branch pull_model.MergeQueueBranch) error {
	entries, err := pull_model.GetMergeQueueEntries(ctx, branch.RepoID, branch.Branch)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.State != pull_model.MergeQueueStateAwaitingChecks || entry.ChecksStartedUnix == 0 {
			continue
		}
		if reported, err := db.Exist[git_model.CommitStatus](ctx, builder.Eq{"repo_id": entry.RepoID, "sha": entry.GroupHeadSHA}.And(builder.Gte{"created_unix": entry.ChecksStartedUnix})); err != nil {
			return err
		} else if reported {
			continue
		}
		if started, err := db.Exist[actions_model.ActionRun](ctx, builder.Eq{"repo_id": entry.RepoID, "commit_sha": entry.GroupHeadSHA}.And(builder.Gte{"created": entry.ChecksStartedUnix})); err != nil {
			return err
		} else if started {
			continue
		}
		entry.State, entry.ChecksStartedUnix = pull_model.MergeQueueStateQueued, 0
		if err := pull_model.UpdateMergeQueueEntry(ctx, entry); err != nil {
			return err
		}
	}
	return nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"time"

	pull_model "gitea.dev/models/pull"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	notify_service "gitea.dev/services/notify"

	"xorm.io/builder"
)

func recoverQueues(ctx context.Context) {
	branches, err := pull_model.GetMergeQueueBranches(ctx, builder.NewCond())
	if err != nil {
		log.Error("GetMergeQueueBranches: %v", err)
		return
	}
	for _, branch := range branches {
		if err := globallock.LockAndDo(ctx, pull_model.MergeQueueLockKey(branch.RepoID, branch.Branch), func(ctx context.Context) error {
			return processBranch(ctx, branch.RepoID, branch.Branch, true)
		}); err != nil {
			log.Error("Recover merge queue of repo %d branch %s: %v", branch.RepoID, branch.Branch, err)
		}
	}
}

// replay a lost request on the original commit without extending the deadline
func (s *queueState) resumeChecks(ctx context.Context, built []*QueueEntry, checks map[string]groupResult) error {
	cutoff := timeutil.TimeStampNow().AddDuration(-time.Duration(s.rule.MergeQueue.CheckResponseTimeoutMinutes) * time.Minute)
	base := built[0].BaseSHA
	for _, entry := range built {
		if !hasChecks(entry) {
			continue
		}
		event := *entry.MergeQueueEntry
		event.BaseSHA, base = base, entry.GroupHeadSHA
		if entry.State != pull_model.MergeQueueStateAwaitingChecks || entry.ChecksStartedUnix <= cutoff || entry.ChecksReplayed || checks[entry.GroupHeadSHA].dispatched() {
			continue
		}
		notify_service.MergeGroupChanged(ctx, entry.Enqueuer, s.repo, &event, api.HookMergeGroupChecksRequested, "")
		entry.ChecksReplayed = true
		if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
			return err
		}
	}
	return nil
}

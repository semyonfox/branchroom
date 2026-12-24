// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	pull_model "gitea.dev/models/pull"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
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
func (s *queueState) resumeChecks(ctx context.Context, built []*QueueEntry, checks map[string][]*git_model.CommitStatus) error {
	cutoff := timeutil.TimeStampNow().AddDuration(-time.Duration(s.rule.MergeQueue.CheckResponseTimeoutMinutes) * time.Minute)
	base := built[0].BaseSHA
	for _, entry := range built {
		if !hasChecks(entry) {
			continue
		}
		event := *entry.MergeQueueEntry
		event.BaseSHA, base = base, entry.GroupHeadSHA
		if entry.State != pull_model.MergeQueueStateAwaitingChecks || entry.ChecksStartedUnix <= cutoff || len(checks[entry.GroupHeadSHA]) != 0 {
			continue
		}
		started, err := db.Exist[actions_model.ActionRun](ctx, builder.Eq{
			"repo_id": s.repo.ID, "commit_sha": entry.GroupHeadSHA, "ref": entry.GroupRef, "trigger_event": webhook_module.HookEventMergeGroup,
		}.And(builder.Gte{"created": entry.ChecksStartedUnix}))
		if err != nil {
			return err
		}
		if !started {
			notify_service.MergeGroupChanged(ctx, entry.Enqueuer, s.repo, &event, api.HookMergeGroupChecksRequested, "")
		}
	}
	return nil
}

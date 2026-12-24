// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"fmt"
	"slices"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
)

// a batch is a run of built entries where only the last one has its own checks

func (s *queueState) batches() bool {
	return s.rule.MergeQueue.GroupingStrategy == git_model.MergeQueueGroupingBatch
}

func hasChecks(entry *QueueEntry) bool {
	return entry.ChecksStartedUnix != 0
}

func (s *queueState) readyBatches(ctx context.Context, built []*QueueEntry, required []string) ([]*QueueEntry, error) {
	cfg := s.rule.MergeQueue
	var ready, start int
	var failed []*QueueEntry
	var failedStatuses []*git_model.CommitStatus
	var err error
	var reason issues_model.MergeQueueRemovalReason
	for i, entry := range built {
		if !hasChecks(entry) {
			continue
		}
		state := commitstatus.CommitStatusSuccess
		var statuses []*git_model.CommitStatus
		if s.rule.EnableStatusCheck || len(required) > 0 {
			if statuses, err = pull_service.GetLatestPullCommitStatuses(ctx, s.repo.ID, entry.GroupHeadSHA); err != nil {
				return nil, err
			}
			// a split tests the same commit again, so results from before that don't count
			statuses = slices.DeleteFunc(statuses, func(status *git_model.CommitStatus) bool { return status.CreatedUnix < entry.ChecksStartedUnix })
			state = pull_service.MergeRequiredContextsCommitStatus(statuses, required)
		}
		batch, inOrder := built[start:i+1], start == ready && failed == nil
		start = i + 1
		nextState := pull_model.MergeQueueStateAwaitingChecks
		var batchReason issues_model.MergeQueueRemovalReason
		switch {
		case state.IsSuccess():
			nextState = pull_model.MergeQueueStateMergeable
			if inOrder && (ready == 0 || i < cfg.MaxEntriesToMerge) {
				ready = i + 1
			}
		case state.IsFailure() || state.IsError():
			batchReason = issues_model.MergeQueueRemovedChecksFailed
		default:
			if expired, err := s.timedOut(ctx, entry); err != nil {
				return nil, err
			} else if expired {
				batchReason = issues_model.MergeQueueRemovedChecksTimeout
			}
		}
		if batchReason != "" {
			nextState = util.Iif(entry.State == pull_model.MergeQueueStateQueued, entry.State, pull_model.MergeQueueStateUnmergeable)
			if inOrder {
				failed, reason, failedStatuses = batch, batchReason, statuses
			}
		}
		if entry.State != nextState {
			entry.State = nextState
			if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
				return nil, err
			}
		}
	}
	group := built[:ready]
	if len(failed) == 0 {
		return group, nil
	}
	last := failed[len(failed)-1]
	wasSplit := last.State == pull_model.MergeQueueStateQueued
	if reason == issues_model.MergeQueueRemovedChecksFailed && !wasSplit {
		if waiting, err := s.secondTry(ctx, last, failedStatuses, required); err != nil || waiting {
			return group, err
		}
	}
	silent, err := s.noCheckStarted(ctx, last, failedStatuses)
	if err != nil {
		return nil, err
	}
	switch {
	case len(failed) == 1 && wasSplit: // everything before it passed, so the failure is its own
		if reason == issues_model.MergeQueueRemovedChecksFailed {
			if twice, err := s.failedTwice(ctx, last); err != nil {
				return nil, err
			} else if twice {
				return group, s.dropEntry(ctx, ready, reason, "")
			}
		}
		return group, s.requestBatchChecks(ctx, failed, failed[0].BaseSHA) // a fresh run on its own, so a flaky batch can't remove it
	case len(failed) == 1:
		return group, s.dropEntry(ctx, ready, reason, "")
	case silent: // no check started at all, so testing smaller batches would only wait for the same silence
		for i := range failed {
			if err := s.dropEntry(ctx, ready+len(failed)-1-i, reason, ""); err != nil {
				return group, err
			}
		}
		return group, nil
	}
	if err := s.invalidateFrom(ctx, ready+len(failed)); err != nil {
		return group, err
	}
	return group, s.splitBatch(ctx, failed)
}

// noCheckStarted tells a missing runner from a hanging check. Queued Actions jobs post a pending check before any runner takes them
func (s *queueState) noCheckStarted(ctx context.Context, entry *QueueEntry, statuses []*git_model.CommitStatus) (bool, error) {
	if slices.ContainsFunc(statuses, func(status *git_model.CommitStatus) bool {
		return status.CreatorID != user_model.ActionsUserID || !status.State.IsPending()
	}) {
		return false, nil
	}
	started, err := db.GetEngine(ctx).
		Where("repo_id = ? AND commit_sha = ? AND created >= ? AND started > 0", s.repo.ID, entry.GroupHeadSHA, entry.ChecksStartedUnix).
		Exist(new(actions_model.ActionRunJob))
	if err != nil {
		return false, fmt.Errorf("noCheckStarted: %w", err)
	}
	return !started, nil
}

// splitBatch looks for the broken entry with as many runs at once as the queue may use, one of them halves the batch.
// Whatever follows the last run is split again or blamed once everything before it has landed.
func (s *queueState) splitBatch(ctx context.Context, batch []*QueueEntry) error {
	last := batch[len(batch)-1]
	last.State = pull_model.MergeQueueStateQueued // its result was for the whole batch
	if err := pull_model.UpdateMergeQueueEntry(ctx, last.MergeQueueEntry); err != nil {
		return err
	}
	runs := min(max(s.rule.MergeQueue.MaxEntriesToBuild, 1), len(batch)-1)
	start := 0
	for i := range runs {
		end := (len(batch)*(i+1) + runs) / (runs + 1)
		if err := s.requestBatchChecks(ctx, batch[start:end], batch[0].BaseSHA); err != nil {
			return err
		}
		start = end
	}
	return nil
}

// requestBatchChecks tests the last entry of a batch. Path filters have to see every change since base
func (s *queueState) requestBatchChecks(ctx context.Context, batch []*QueueEntry, base string) error {
	last := batch[len(batch)-1]
	last.State, last.ChecksStartedUnix = pull_model.MergeQueueStateAwaitingChecks, timeutil.TimeStampNow()
	if err := pull_model.UpdateMergeQueueEntry(ctx, last.MergeQueueEntry); err != nil {
		return err
	}
	event := *last.MergeQueueEntry
	event.BaseSHA = base
	notify_service.MergeGroupChanged(ctx, last.Enqueuer, s.repo, &event, api.HookMergeGroupChecksRequested, "")
	addToQueue(s.repo.ID, s.branch)
	return nil
}

func (s *queueState) buildBatches(ctx context.Context, base string) error {
	cfg := s.rule.MergeQueue
	var built, covered, running int
	for ; built < len(s.entries) && s.entries[built].IsBuilt(); built++ {
		entry := s.entries[built]
		base = entry.GroupHeadSHA
		if !hasChecks(entry) {
			continue
		}
		covered = built + 1
		switch entry.State {
		case pull_model.MergeQueueStateAwaitingChecks:
			running++
		case pull_model.MergeQueueStateUnmergeable, pull_model.MergeQueueStateQueued: // anything built on top would fail too
			return nil
		}
	}
	if covered < built { // a batch that lost its last entry
		if running > 0 || cfg.MaxEntriesToBuild == 0 {
			return nil
		}
		return s.requestBatchChecks(ctx, s.entries[covered:built], s.entries[covered].BaseSHA)
	}
	if built == len(s.entries) {
		return nil
	}
	size, err := s.groupSize(ctx)
	if err != nil {
		return err
	}
	cutoff := timeutil.TimeStampNow().AddDuration(-time.Duration(cfg.MinEntriesToMergeWaitMinutes) * time.Minute)
	for waiting := slices.Clone(s.entries[built:]); len(waiting) > 0 && running < cfg.MaxEntriesToBuild; running++ {
		waited := slices.ContainsFunc(waiting, func(entry *QueueEntry) bool { return entry.CreatedUnix <= cutoff })
		if len(waiting) < cfg.MinEntriesToMerge && !waited || running > 0 && 2*len(waiting) < size {
			return nil // later arrivals join this batch instead of paying for their own run
		}
		var batch []*QueueEntry
		for len(waiting) > 0 && len(batch) < size {
			entry := waiting[0]
			waiting = waiting[1:]
			reason, err := entry.CreateMergeQueueCommit(ctx, s.gitRepo, s.rule, base)
			if err != nil {
				return err
			} else if reason != "" {
				if err := s.removeEntries(ctx, reason, entry); err != nil {
					return err
				}
				continue
			}
			entry.State = pull_model.MergeQueueStateAwaitingChecks
			if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
				return err
			}
			base = entry.GroupHeadSHA
			batch = append(batch, entry)
		}
		if len(batch) == 0 {
			return nil
		}
		if err := s.requestBatchChecks(ctx, batch, batch[0].BaseSHA); err != nil {
			return err
		}
	}
	return nil
}

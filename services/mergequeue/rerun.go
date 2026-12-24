// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"
	pull_service "gitea.dev/services/pull"
)

func (s *queueState) checkRuns(ctx context.Context, entry *QueueEntry) ([]*actions_model.ActionRun, error) {
	runs, err := db.Find[actions_model.ActionRun](ctx, actions_model.FindRunOptions{RepoID: s.repo.ID, CommitSHA: entry.GroupHeadSHA, Ref: entry.GroupRef, TriggerEvent: webhook_module.HookEventMergeGroup})
	if err != nil {
		return nil, fmt.Errorf("checkRuns: %w", err)
	}
	return slices.DeleteFunc(runs, func(run *actions_model.ActionRun) bool { return run.Created < entry.ChecksStartedUnix }), nil
}

// secondTry runs the failed jobs of an entry once more before anyone is blamed for them.
// It is true while that second try has yet to give a result.
func (s *queueState) secondTry(ctx context.Context, entry *QueueEntry, statuses []*git_model.CommitStatus) (bool, error) {
	runs, err := s.failedRuns(ctx, entry, statuses)
	if err != nil || len(runs) == 0 {
		return false, err
	}
	if s.rule.MergeQueue.MaxEntriesToBuild == 0 {
		return true, nil
	}
	waiting, err := s.rerunFailed(ctx, entry, runs)
	if err != nil || !waiting {
		return false, err
	}
	if expired, err := s.timedOut(ctx, entry); err != nil || expired {
		return false, err
	}
	entry.State = pull_model.MergeQueueStateAwaitingChecks
	return true, pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry)
}

func (s *queueState) failedRuns(ctx context.Context, entry *QueueEntry, statuses []*git_model.CommitStatus) ([]*actions_model.ActionRun, error) {
	ids := container.Set[int64]{}
	for _, status := range statuses {
		if !status.State.IsFailure() && !status.State.IsError() && !status.State.IsWarning() {
			continue
		}
		if status.CreatorID != user_model.ActionsUserID {
			return nil, nil // only another system can run that check again
		}
		if id, _, ok := status.ParseGiteaActionsTargetURL(ctx); ok {
			ids.Add(id)
		}
	}
	runs, err := actions_model.GetRunsByRepoAndID(ctx, s.repo.ID, ids.Values())
	return slices.DeleteFunc(runs, func(run *actions_model.ActionRun) bool {
		return run.CommitSHA != entry.GroupHeadSHA || run.Ref != entry.GroupRef || run.TriggerEvent != string(webhook_module.HookEventMergeGroup) || run.Created < entry.ChecksStartedUnix
	}), err
}

func (s *queueState) failedTwice(ctx context.Context, entry *QueueEntry, statuses []*git_model.CommitStatus) (bool, error) {
	runs, err := s.failedRuns(ctx, entry, statuses)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		if attempt, has, err := run.GetLatestAttempt(ctx); err != nil {
			return false, fmt.Errorf("failedTwice: %w", err)
		} else if has && attempt.Attempt > 1 && attempt.Status == actions_model.StatusFailure {
			return true, nil
		}
	}
	return false, nil
}

func (s *queueState) rerunFailed(ctx context.Context, entry *QueueEntry, runs []*actions_model.ActionRun) (bool, error) {
	var waiting bool
	for _, run := range runs {
		if attempt, has, err := run.GetLatestAttempt(ctx); err != nil {
			return false, fmt.Errorf("rerunFailed: %w", err)
		} else if has && attempt.Attempt > 1 {
			waiting = waiting || !attempt.Status.IsDone() // failures of the first try can still be the latest checks
			continue
		}
		jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
		if err != nil {
			return false, fmt.Errorf("rerunFailed: %w", err)
		}
		failed := actions_service.GetFailedJobsForRerun(jobs)
		if len(failed) == 0 {
			continue
		}
		if !run.Status.IsDone() { // only a finished run can be run again
			waiting = true
			continue
		}
		if _, err := actions_service.RerunWorkflowRunJobs(ctx, s.repo, run, entry.Enqueuer, failed); errors.Is(err, util.ErrInvalidArgument) {
			log.Debug("rerunFailed: run %d: %v", run.ID, err)
			continue
		} else if err != nil {
			return false, fmt.Errorf("rerunFailed: %w", err)
		}
		waiting = true
	}
	return waiting, nil
}

// timedOut counts from the second try when there is one
func (s *queueState) timedOut(ctx context.Context, entry *QueueEntry) (bool, error) {
	cutoff := timeutil.TimeStampNow().AddDuration(-time.Duration(s.rule.MergeQueue.CheckResponseTimeoutMinutes) * time.Minute)
	if entry.ChecksStartedUnix > cutoff {
		return false, nil
	}
	runs, err := s.checkRuns(ctx, entry)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		if attempt, has, err := run.GetLatestAttempt(ctx); err != nil {
			return false, fmt.Errorf("timedOut: %w", err)
		} else if has && attempt.Attempt > 1 && attempt.Created > cutoff {
			return false, nil
		}
	}
	return true, nil
}

// failedCheck finds what to show first to someone whose pull request was removed, a required check if one failed
func failedCheck(ctx context.Context, repo *repo_model.Repository, entry *pull_model.MergeQueueEntry) (name, url string, _ error) {
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repo.ID, entry.BaseBranch)
	if err != nil {
		return "", "", err
	}
	required, err := pull_service.EffectiveRequiredContexts(ctx, repo, rule)
	if err != nil {
		return "", "", err
	}
	required = pull_service.MergeQueueRequiredContexts(required)
	statuses, err := pull_service.GetLatestPullCommitStatuses(ctx, repo.ID, entry.GroupHeadSHA)
	if err != nil {
		return "", "", err
	}
	for _, status := range statuses {
		if !status.State.IsFailure() && !status.State.IsError() {
			continue
		}
		isRequired := slices.ContainsFunc(required, func(name string) bool { return pull_service.RequiredContextMatcher(name)(status.Context) })
		if name == "" || isRequired {
			name, url = status.Context, status.TargetURL
		}
		if isRequired {
			break
		}
	}
	return name, url, nil
}

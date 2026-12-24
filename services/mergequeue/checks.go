// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	pull_model "gitea.dev/models/pull"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/container"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
)

func (s *queueState) requestChecks(ctx context.Context, entry *QueueEntry, base string) error {
	// a rebuild can reuse the same ref and commit within one second
	var previous actions_model.ActionRun
	_, err := db.GetEngine(ctx).Where("repo_id = ? AND commit_sha = ? AND trigger_event = ?", s.repo.ID, entry.GroupHeadSHA, webhook_module.HookEventMergeGroup).
		Cols("id").Desc("id").Get(&previous)
	if err != nil {
		return err
	}
	entry.State, entry.ChecksReplayed = pull_model.MergeQueueStateAwaitingChecks, false
	entry.ChecksStartedUnix, entry.ChecksMinRunID = timeutil.TimeStampNow(), previous.ID+1
	if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
		return err
	}
	event := *entry.MergeQueueEntry
	event.BaseSHA = base
	notify_service.MergeGroupChanged(ctx, entry.Enqueuer, s.repo, &event, api.HookMergeGroupChecksRequested, "")
	return nil
}

type groupResult struct {
	statuses []*git_model.CommitStatus
	runIDs   container.Set[int64]
	started  timeutil.TimeStamp
}

func (result groupResult) dispatched() bool {
	return len(result.runIDs) != 0 || slices.ContainsFunc(result.statuses, func(status *git_model.CommitStatus) bool {
		return status.ID != 0 && status.CreatedUnix >= result.started // a synthetic pending check has no posted row
	})
}

func requiredCheck(required []string, name string) bool {
	return len(required) == 0 || slices.ContainsFunc(required, func(pattern string) bool {
		return pull_service.RequiredContextMatcher(pattern)(name)
	})
}

func (s *queueState) groupChecks(ctx context.Context, built []*QueueEntry, required []string) (map[string]groupResult, error) {
	checks := make(map[string]groupResult)
	if !s.rule.EnableStatusCheck && len(required) == 0 {
		return checks, nil
	}
	for chunk := range slices.Chunk(built, 500) {
		shas := container.FilterSlice(chunk, func(entry *QueueEntry) (string, bool) { return entry.GroupHeadSHA, hasChecks(entry) })
		if len(shas) == 0 {
			continue
		}
		latest, err := git_model.GetLatestCommitStatusForRepoCommitIDs(ctx, s.repo.ID, shas)
		if err != nil {
			return nil, err
		}
		jobs, err := s.groupJobs(ctx, shas)
		if err != nil {
			return nil, err
		}
		for _, entry := range chunk {
			if !hasChecks(entry) {
				continue
			}
			statuses := slices.DeleteFunc(latest[entry.GroupHeadSHA], func(status *git_model.CommitStatus) bool {
				return status.CreatedUnix < entry.ChecksStartedUnix && !filteredSkip(status) || status.CreatorID == user_model.ActionsUserID &&
					(strings.HasSuffix(status.Context, " (workflow_dispatch)") || strings.HasSuffix(status.Context, " (push)"))
			})
			group, runIDs, passed := currentJobs(entry, jobs[entry.GroupHeadSHA])
			statuses, err := s.filterOldRuns(ctx, entry, statuses, group, passed)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(group, func(job groupJob) bool { return job.IsMatrixDeferred || job.Expanded != 0 }) {
				statuses, err = pull_service.WithDeferredChecks(ctx, statuses)
				if err != nil {
					return nil, err
				}
			}
			statuses = slices.DeleteFunc(statuses, func(status *git_model.CommitStatus) bool {
				return !requiredCheck(required, status.Context)
			})
			checks[entry.GroupHeadSHA] = groupResult{statuses: statuses, runIDs: runIDs, started: entry.ChecksStartedUnix}
		}
	}
	return checks, nil
}

type groupJob struct {
	ID               int64
	RunID            int64
	WorkflowID       string
	WorkflowRepoID   int64
	IsScopedRun      bool
	CommitSHA        string
	Ref              string
	Created          timeutil.TimeStamp
	RunStatus        actions_model.Status
	IsMatrixDeferred bool
	Expanded         int
}

func (s *queueState) groupJobs(ctx context.Context, shas []string) (map[string][]groupJob, error) {
	var jobs []groupJob
	// a newer run supersedes the older one even before its first job exists
	if err := db.GetEngine(ctx).Table(new(actions_model.ActionRun)).
		Join("LEFT", "action_run_job", "action_run.id = action_run_job.run_id AND action_run.latest_attempt_id = action_run_job.run_attempt_id").
		Where("action_run.repo_id = ? AND action_run.trigger_event = ?", s.repo.ID, webhook_module.HookEventMergeGroup).
		In("action_run.commit_sha", shas).
		OrderBy("action_run.created DESC, action_run.id DESC").
		Select("action_run.id AS run_id, action_run.workflow_id, action_run.workflow_repo_id, action_run.is_scoped_run, " +
			"action_run.commit_sha, action_run.ref, action_run.created, action_run.status AS run_status, action_run_job.id, action_run_job.is_matrix_deferred, " +
			"CASE WHEN action_run_job.deferred_matrix_payload IS NULL THEN 0 ELSE 1 END AS expanded").Find(&jobs); err != nil {
		return nil, err
	}
	bySHA := make(map[string][]groupJob, len(shas))
	for _, job := range jobs {
		bySHA[job.CommitSHA] = append(bySHA[job.CommitSHA], job)
	}
	return bySHA, nil
}

// filteredSkip is posted for a required workflow that decided not to run. The same commit always gets the same answer, and only once
func filteredSkip(status *git_model.CommitStatus) bool {
	return status.CreatorID == user_model.ActionsUserID && status.State == commitstatus.CommitStatusSkipped && status.TargetURL == ""
}

// currentJobs also reports whether every run that answers this request has passed. A failed one may still have to report its failure
func currentJobs(entry *QueueEntry, jobs []groupJob) (current []groupJob, runs container.Set[int64], passed bool) {
	type workflow struct {
		repoID int64
		name   string
		scoped bool
	}
	seen := make(container.Set[workflow])
	runs = make(container.Set[int64])
	passed = true
	current = slices.DeleteFunc(jobs, func(job groupJob) bool {
		if job.Ref != entry.GroupRef || job.Created < entry.ChecksStartedUnix || job.RunID < entry.ChecksMinRunID {
			return true
		}
		// requests saved before the migration cannot distinguish runs in their first second
		if entry.ChecksMinRunID == 0 && job.Created == entry.ChecksStartedUnix {
			return true
		}
		key := workflow{job.WorkflowRepoID, job.WorkflowID, job.IsScopedRun}
		if !seen.Contains(key) {
			seen.Add(key)
			runs.Add(job.RunID)
		}
		if !runs.Contains(job.RunID) {
			return true
		}
		passed = passed && (job.RunStatus.IsSuccess() || job.RunStatus.IsSkipped())
		return job.ID == 0
	})
	return current, runs, passed && len(runs) != 0
}

// a rerun can post after the same commit has been queued again. Its check waits for the current run,
// unless that has passed without such a job
func (s *queueState) filterOldRuns(ctx context.Context, entry *QueueEntry, statuses []*git_model.CommitStatus, jobs []groupJob, passed bool) ([]*git_model.CommitStatus, error) {
	byJob := make(map[int64]int64, len(jobs))
	for _, job := range jobs {
		byJob[job.ID] = job.RunID
	}
	current := func(status *git_model.CommitStatus) bool {
		status.Repo = s.repo
		runID, jobID, ok := status.ParseGiteaActionsTargetURL(ctx)
		return ok && runID != 0 && byJob[jobID] == runID
	}
	var discarded []*git_model.CommitStatus
	for _, status := range statuses {
		if status.CreatorID == user_model.ActionsUserID && !filteredSkip(status) && !current(status) {
			discarded = append(discarded, status)
		}
	}
	if len(discarded) == 0 {
		return statuses, nil
	}
	// a late report may have hidden a result of the current attempt
	history, err := db.Find[git_model.CommitStatus](ctx, &git_model.CommitStatusOptions{RepoID: s.repo.ID, SHA: entry.GroupHeadSHA, ListOptions: db.ListOptionsAll, SortType: "leastindex"})
	if err != nil {
		return nil, err
	}
	for _, stale := range discarded {
		stale.ID, stale.State, stale.TargetURL = 0, commitstatus.CommitStatusPending, ""
		for _, status := range history {
			if status.ContextHash != stale.ContextHash || status.CreatedUnix < entry.ChecksStartedUnix && !filteredSkip(status) {
				continue
			}
			if status.CreatorID == user_model.ActionsUserID && (filteredSkip(status) || current(status)) {
				*stale = *status
				break
			}
		}
	}
	return slices.DeleteFunc(statuses, func(status *git_model.CommitStatus) bool { return passed && status.ID == 0 }), nil
}

func (s *queueState) checkState(statuses []*git_model.CommitStatus, required []string) commitstatus.CommitStatusState {
	if !s.rule.EnableStatusCheck && len(required) == 0 {
		return commitstatus.CommitStatusSuccess
	}
	return pull_service.MergeRequiredContextsCommitStatus(statuses, required)
}

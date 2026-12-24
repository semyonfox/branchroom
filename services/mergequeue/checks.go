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
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/container"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
	pull_service "gitea.dev/services/pull"
)

func requiredCheck(required []string, name string) bool {
	return len(required) == 0 || slices.ContainsFunc(required, func(pattern string) bool {
		return pull_service.RequiredContextMatcher(pattern)(name)
	})
}

func (s *queueState) groupChecks(ctx context.Context, built []*QueueEntry, required []string) (map[string][]*git_model.CommitStatus, error) {
	checks := make(map[string][]*git_model.CommitStatus)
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
		jobs, err := s.groupJobs(ctx, latest)
		if err != nil {
			return nil, err
		}
		for _, entry := range chunk {
			statuses := slices.DeleteFunc(latest[entry.GroupHeadSHA], func(status *git_model.CommitStatus) bool {
				return status.CreatedUnix < entry.ChecksStartedUnix || status.CreatorID == user_model.ActionsUserID &&
					(strings.HasSuffix(status.Context, " (workflow_dispatch)") || strings.HasSuffix(status.Context, " (push)"))
			})
			group := jobs[entry.GroupHeadSHA]
			if err := s.filterOldRuns(ctx, entry, statuses, group); err != nil {
				return nil, err
			}
			if slices.ContainsFunc(group, func(job groupJob) bool { return job.IsMatrixDeferred || job.Expanded != 0 }) {
				statuses, err = pull_service.WithDeferredChecks(ctx, statuses)
				if err != nil {
					return nil, err
				}
			}
			checks[entry.GroupHeadSHA] = slices.DeleteFunc(statuses, func(status *git_model.CommitStatus) bool {
				return !requiredCheck(required, status.Context)
			})
		}
	}
	return checks, nil
}

type groupJob struct {
	ID               int64
	CommitSHA        string
	Ref              string
	Created          timeutil.TimeStamp
	IsMatrixDeferred bool
	Expanded         int
}

func (s *queueState) groupJobs(ctx context.Context, latest map[string][]*git_model.CommitStatus) (map[string][]groupJob, error) {
	var shas []string
	for sha, statuses := range latest {
		if slices.ContainsFunc(statuses, func(status *git_model.CommitStatus) bool { return status.CreatorID == user_model.ActionsUserID }) {
			shas = append(shas, sha)
		}
	}
	bySHA := make(map[string][]groupJob, len(shas))
	if len(shas) == 0 {
		return bySHA, nil
	}
	var jobs []groupJob
	if err := db.GetEngine(ctx).Table(new(actions_model.ActionRunJob)).
		Join("INNER", "action_run", "action_run.id = action_run_job.run_id AND action_run.latest_attempt_id = action_run_job.run_attempt_id").
		Where("action_run.repo_id = ? AND action_run.trigger_event = ?", s.repo.ID, webhook_module.HookEventMergeGroup).
		In("action_run.commit_sha", shas).
		Select("action_run_job.id, action_run.commit_sha, action_run.ref, action_run.created, action_run_job.is_matrix_deferred, " +
			"CASE WHEN action_run_job.deferred_matrix_payload IS NULL THEN 0 ELSE 1 END AS expanded").Find(&jobs); err != nil {
		return nil, err
	}
	for _, job := range jobs {
		bySHA[job.CommitSHA] = append(bySHA[job.CommitSHA], job)
	}
	return bySHA, nil
}

// a rerun can post after the same commit has been queued again
func (s *queueState) filterOldRuns(ctx context.Context, entry *QueueEntry, statuses []*git_model.CommitStatus, jobs []groupJob) error {
	linked := make(map[int64]*git_model.CommitStatus)
	for _, status := range statuses {
		if status.CreatorID == user_model.ActionsUserID {
			status.Repo = s.repo
			if _, jobID, ok := status.ParseGiteaActionsTargetURL(ctx); ok {
				linked[jobID] = status
			}
		}
	}
	if len(linked) == 0 {
		return nil
	}
	current := make(container.Set[int64])
	for _, job := range jobs {
		if job.Ref == entry.GroupRef && job.Created >= entry.ChecksStartedUnix {
			current.Add(job.ID)
			delete(linked, job.ID)
		}
	}
	if len(linked) == 0 {
		return nil
	}
	// a late report may have hidden a result of the current attempt
	history, err := db.Find[git_model.CommitStatus](ctx, &git_model.CommitStatusOptions{RepoID: s.repo.ID, SHA: entry.GroupHeadSHA, ListOptions: db.ListOptionsAll, SortType: "leastindex"})
	if err != nil {
		return err
	}
	for _, stale := range linked {
		stale.State, stale.TargetURL = commitstatus.CommitStatusPending, ""
		for _, status := range history {
			if status.ContextHash != stale.ContextHash || status.CreatedUnix < entry.ChecksStartedUnix {
				continue
			}
			status.Repo = s.repo
			_, jobID, ok := status.ParseGiteaActionsTargetURL(ctx)
			if ok && status.CreatorID == user_model.ActionsUserID && current.Contains(jobID) {
				*stale = *status
				break
			}
		}
	}
	return nil
}

func (s *queueState) checkState(statuses []*git_model.CommitStatus, required []string) commitstatus.CommitStatusState {
	if !s.rule.EnableStatusCheck && len(required) == 0 {
		return commitstatus.CommitStatusSuccess
	}
	return pull_service.MergeRequiredContextsCommitStatus(statuses, required)
}

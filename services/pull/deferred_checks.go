// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"fmt"
	"maps"
	"slices"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/container"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// WithDeferredChecks adds a pending check for every matrix that an earlier job of the same run still has to define.
// Its jobs post nothing until then, so the checks that did post would look like the whole result
func WithDeferredChecks(ctx context.Context, statuses []*git_model.CommitStatus) ([]*git_model.CommitStatus, error) {
	lists := [][]*git_model.CommitStatus{statuses}
	err := addDeferredChecks(ctx, lists)
	return lists[0], err
}

// addDeferredChecks does it for many commits with one query, each list holds the statuses of one commit
func addDeferredChecks(ctx context.Context, lists [][]*git_model.CommitStatus) error {
	posted, listOfRun := container.Set[int64]{}, map[int64][]int{}
	repos := make([]*repo_model.Repository, len(lists))
	for i, statuses := range lists {
		for _, status := range statuses {
			if status.CreatorID != user_model.ActionsUserID {
				continue
			}
			status.Repo = util.IfZero(status.Repo, repos[i]) // all of one repository, loaded once
			if runID, jobID, ok := status.ParseGiteaActionsTargetURL(ctx); ok {
				posted.Add(jobID)
				if !slices.Contains(listOfRun[runID], i) {
					listOfRun[runID] = append(listOfRun[runID], i)
				}
			}
			repos[i] = status.Repo
		}
	}
	if len(listOfRun) == 0 {
		return nil
	}
	// an expanded matrix keeps its payload on the first job, which counts until its own check is there
	var jobs []*actions_model.ActionRunJob
	if err := db.GetEngine(ctx).
		Where(builder.In("run_id", slices.Collect(maps.Keys(listOfRun)))).
		And(builder.In("status", actions_model.StatusWaiting, actions_model.StatusBlocked, actions_model.StatusPending, actions_model.StatusRunning, actions_model.StatusCancelling)).
		And(builder.Eq{"is_matrix_deferred": true}.Or(builder.NotNull{"deferred_matrix_payload"})).
		OrderBy("id").Find(&jobs); err != nil {
		return fmt.Errorf("addDeferredChecks: %w", err)
	}
	for _, job := range jobs {
		if posted.Contains(job.ID) || !job.IsMatrixDeferred && len(job.DeferredMatrixPayload) == 0 {
			continue
		}
		run, err := actions_model.GetRunByRepoAndID(ctx, job.RepoID, job.RunID)
		if err != nil {
			return fmt.Errorf("addDeferredChecks: %w", err)
		}
		displayName := actions_module.WorkflowDisplayName(run.WorkflowID, job.WorkflowPayload)
		name := actions_module.WorkflowStatusContextName(displayName, job.Name, run.TriggerEvent)
		if run.IsScopedRun {
			name = actions_module.ScopedWorkflowStatusContextName(actions_model.ScopedStatusContextPrefix(ctx, run.WorkflowRepoID), displayName, job.Name, run.TriggerEvent)
		}
		for _, i := range listOfRun[run.ID] {
			repo := repos[i]
			lists[i] = append(lists[i], &git_model.CommitStatus{
				RepoID: repo.ID, Repo: repo, SHA: lists[i][0].SHA, CreatorID: user_model.ActionsUserID, State: commitstatus.CommitStatusPending,
				Context: name, Description: "Waiting for needed jobs", TargetURL: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", repo.Link(), run.ID, job.ID),
				CreatedUnix: job.Created, UpdatedUnix: job.Updated,
			})
		}
	}
	return nil
}

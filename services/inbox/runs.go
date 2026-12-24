// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"fmt"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/translation"
	actions_service "gitea.dev/services/actions"

	"xorm.io/builder"
)

// a failure nobody has rerun for this long is old news
const failedRunAge = 3 * 24 * time.Hour

// addRuns puts deployments the doer may approve and their own failed runs behind the issues and pull requests.
// Those items have no issue, so their ID is 0 and they can't be snoozed or marked done. They leave once they are dealt with
func addRuns(ctx context.Context, locale translation.Locale, doer *user_model.User, needs api.InboxGroup) (api.InboxGroup, error) {
	if !setting.Actions.Enabled || unit.TypeActions.UnitGlobalDisabled() {
		return needs, nil
	}
	deployments, err := pendingDeployments(ctx, locale, doer)
	if err != nil {
		return needs, fmt.Errorf("addRuns: %w", err)
	}
	failed, err := failedRuns(ctx, locale, doer)
	if err != nil {
		return needs, fmt.Errorf("addRuns: %w", err)
	}
	needs.Items = append(append(needs.Items, deployments...), failed...)
	needs.Count = len(needs.Items)
	return needs, nil
}

func runItem(ctx context.Context, run *actions_model.ActionRun, kind, reason, action string) api.InboxItem {
	return api.InboxItem{
		Kind: kind, Repo: run.Repo.FullName(), Index: run.Index, Title: run.Title, HTMLURL: run.HTMLURL(ctx),
		CreatedAt: run.Created.AsTime(), UpdatedAt: run.Updated.AsTime(), Reason: reason,
		Action: api.InboxAction{Label: action, URL: run.HTMLURL(ctx)},
	}
}

func pendingDeployments(ctx context.Context, locale translation.Locale, doer *user_model.User) (items []api.InboxItem, err error) {
	gated := builder.Select("repo_id").From("branchroom_environment").Where(builder.Eq{"require_approval": true})
	var runs []*actions_model.ActionRun
	err = db.GetEngine(ctx).
		In("id", builder.Select("run_id").From("action_run_job").Where(builder.Eq{"status": actions_model.StatusBlocked}.And(builder.In("repo_id", gated)))).
		Desc("id").Limit(candidateLimit).Omit("event_payload").Find(&runs)
	if err != nil {
		return nil, err
	}
	mayDecide := map[int64]bool{}
	for _, run := range runs {
		if err := run.LoadRepo(ctx); err != nil {
			return nil, err
		}
		may, ok := mayDecide[run.RepoID]
		if !ok {
			if may, err = actions_service.CanDecideDeployment(ctx, run.Repo, doer); err != nil {
				return nil, err
			}
			mayDecide[run.RepoID] = may
		}
		if !may {
			continue
		}
		pending, err := actions_model.FindPendingDeployments(ctx, run)
		if err != nil {
			return nil, err
		}
		for _, deployment := range pending {
			items = append(items, runItem(ctx, run, "deployment", locale.TrString("inbox.reason.deployment", deployment.Environment.Name), locale.TrString("inbox.action.decide")))
			if len(items) == groupLimit {
				return items, nil
			}
		}
	}
	return items, nil
}

// failedRuns are the doer's own runs outside pull requests, whose checks already show on the pull request.
// A later run of the same workflow on the same ref replaces the failure, whatever its result
func failedRuns(ctx context.Context, locale translation.Locale, doer *user_model.User) (items []api.InboxItem, err error) {
	var runs []*actions_model.ActionRun
	err = db.GetEngine(ctx).
		Where(builder.Eq{"trigger_user_id": doer.ID, "status": actions_model.StatusFailure}.
			And(builder.Gte{"stopped": time.Now().Add(-failedRunAge).Unix()}, builder.In("trigger_event", "push", "schedule", "workflow_dispatch"))).
		And("NOT EXISTS (SELECT 1 FROM action_run later WHERE later.repo_id = action_run.repo_id AND later.workflow_id = action_run.workflow_id AND later.ref = action_run.ref AND later.id > action_run.id)").
		Desc("id").Limit(candidateLimit).Omit("event_payload").Find(&runs)
	if err != nil {
		return nil, err
	}
	readable := map[int64]bool{}
	for _, run := range runs {
		if err := run.LoadRepo(ctx); err != nil {
			return nil, err
		}
		read, ok := readable[run.RepoID]
		if !ok {
			if read, err = canReadActions(ctx, run.Repo, doer); err != nil {
				return nil, err
			}
			readable[run.RepoID] = read
		}
		if !read || run.TriggerEvent == "push" && run.Ref != git.RefNameFromBranch(run.Repo.DefaultBranch).String() {
			continue
		}
		reason, err := failedReason(ctx, locale, run)
		if err != nil {
			return nil, err
		}
		items = append(items, runItem(ctx, run, "run", reason, locale.TrString("inbox.action.open_log")))
		if len(items) == groupLimit {
			break
		}
	}
	return items, nil
}

func canReadActions(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (bool, error) {
	permission, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	return err == nil && !repo.IsArchived && permission.CanRead(unit.TypeActions), err
}

func failedReason(ctx context.Context, locale translation.Locale, run *actions_model.ActionRun) (string, error) {
	jobs, err := actions_model.GetRunJobsByRunAndAttemptID(ctx, run.ID, run.LatestAttemptID)
	if err != nil {
		return "", err
	}
	for _, job := range jobs {
		if job.Status != actions_model.StatusFailure {
			continue
		}
		steps, err := actions_model.GetTaskStepsByTaskID(ctx, job.EffectiveTaskID())
		if err != nil {
			return "", err
		}
		for _, step := range steps {
			if step.Status == actions_model.StatusFailure {
				return locale.TrString("inbox.reason.run_failed_step", job.Name, step.Name), nil
			}
		}
		return locale.TrString("inbox.reason.run_failed_job", job.Name), nil
	}
	return locale.TrString("inbox.reason.run_failed"), nil
}

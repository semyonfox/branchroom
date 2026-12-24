// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"errors"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	"gitea.dev/services/context"
)

// RunnerGroupRequiredPost sets which repositories may only use the group. It is a setting of the group, so only its owner can lift it
func RunnerGroupRequiredPost(ctx *context.Context) {
	_, group := runnerGroupInScope(ctx)
	if group == nil {
		return
	}
	switch err := actions_model.SetReposRequiringRunnerGroup(ctx, group, ctx.FormStringInt64s("required_repos")); {
	case err == nil:
		repos, err := actions_model.FindReposRequiringRunnerGroup(ctx, group)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		names := make([]string, 0, len(repos))
		for _, repo := range repos {
			names = append(names, repo.FullName())
		}
		audit.RecordScopedByID(ctx, group.OwnerID, 0, audit.RunnerGroupRequired, "runner_group", group.Name, "repositories", strings.Join(names, ", "))
		ctx.Flash.Success(ctx.Tr("actions.runners.groups.update_success"))
		ctx.JSONRedirect("")
	case errors.Is(err, util.ErrPermissionDenied), errors.Is(err, util.ErrNotExist):
		ctx.JSONError(ctx.Tr("actions.runners.groups.required_invalid"))
	default:
		ctx.ServerErrorAuto(err)
	}
}

// loadRequiredRunnerGroup names the only group a repository may use on its runners page
func loadRequiredRunnerGroup(ctx *context.Context, repoID int64) bool {
	groupID, err := actions_model.RequiredRunnerGroupID(ctx, repoID)
	if err == nil && groupID != 0 {
		var group *actions_model.ActionRunnerGroup
		var exists bool
		if group, exists, err = db.GetByID[actions_model.ActionRunnerGroup](ctx, groupID); exists {
			ctx.Data["RunnerRequiredGroup"] = group.Name
		} else {
			ctx.Data["RunnerRequiredGroup"] = "?" // deleted with its owner
		}
	}
	if err != nil {
		ctx.ServerErrorAuto(err)
		return false
	}
	return true
}

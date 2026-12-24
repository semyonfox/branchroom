// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"errors"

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
		audit.RecordScopedByID(ctx, group.OwnerID, 0, audit.RunnerGroupUpdate, "runner_group", group.Name, "required_by", ctx.FormString("required_repos"))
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

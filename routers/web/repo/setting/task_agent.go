// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/taskagent"
)

const tplTaskAgents templates.TplName = "repo/settings/agents"

type taskAgentRow struct {
	Agent *branchroom_model.TaskAgent
	User  *user_model.User
}

// TaskAgents lists the bots that start a workflow when an issue is assigned to them
func TaskAgents(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("repo.settings.agents")
	ctx.Data["PageIsSettingsAgents"] = true
	agents, err := branchroom_model.GetTaskAgents(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	rows := make([]taskAgentRow, 0, len(agents))
	for _, a := range agents {
		u, err := user_model.GetUserByID(ctx, a.UserID)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		rows = append(rows, taskAgentRow{Agent: a, User: u})
	}
	ctx.Data["TaskAgents"] = rows
	ctx.HTML(http.StatusOK, tplTaskAgents)
}

func TaskAgentsPost(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/settings/agents"
	if ctx.Repo.Repository.IsArchived {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	if _, err := taskagent.Connect(ctx, ctx.Repo.Repository, ctx.Doer, ctx.FormString("username"), ctx.FormString("workflow"), ctx.FormString("ref")); err != nil {
		ctx.Flash.Error(err.Error())
	} else {
		ctx.Flash.Success(ctx.Tr("repo.settings.agents.connected"))
	}
	ctx.Redirect(link)
}

func DeleteTaskAgent(ctx *context.Context) {
	agent, err := branchroom_model.GetTaskAgentByID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.NotFound()
		return
	}
	if err := taskagent.Disconnect(ctx, ctx.Repo.Repository, ctx.Doer, agent); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.agents.disconnected"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/agents")
}

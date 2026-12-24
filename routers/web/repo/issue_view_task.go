// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/services/context"
	"gitea.dev/services/taskagent"
)

type issueFieldCell struct {
	Field *issues_model.IssueField
	Value string
}

type agentRunView struct {
	Run   *branchroom_model.AgentRun
	Agent *user_model.User
}

func prepareIssueFieldsAndAgents(ctx *context.Context, issue *issues_model.Issue) {
	fields, err := issues_model.GetIssueFields(ctx, issue.RepoID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	values, err := issues_model.GetIssueFieldValues(ctx, []int64{issue.ID})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	cells := make([]issueFieldCell, 0, len(fields))
	for _, f := range fields {
		cells = append(cells, issueFieldCell{Field: f, Value: f.FormatValue(values[issue.ID][f.ID])})
	}
	ctx.Data["IssueFieldCells"] = cells

	runs, err := branchroom_model.GetAgentRunsByIssue(ctx, issue.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	views := make([]agentRunView, 0, len(runs))
	for _, run := range runs {
		agent, err := branchroom_model.GetTaskAgentByID(ctx, issue.RepoID, run.AgentID)
		if err != nil {
			continue
		}
		u, err := user_model.GetUserByID(ctx, agent.UserID)
		if err != nil {
			continue
		}
		views = append(views, agentRunView{Run: run, Agent: u})
	}
	ctx.Data["AgentRuns"] = views
}

// AgentRunActionWeb cancels or retries an agent run from the issue page
func AgentRunActionWeb(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	run, err := branchroom_model.GetAgentRunByID(ctx, ctx.PathParamInt64("id"))
	if err != nil || run.IssueID != issue.ID {
		ctx.NotFound()
		return
	}
	if ctx.PathParam("action") == "cancel" {
		err = taskagent.Cancel(ctx, run, ctx.Doer)
	} else {
		err = taskagent.Retry(ctx, ctx.Doer, issue, run)
	}
	if err != nil {
		ctx.Flash.Error(err.Error())
	}
	ctx.JSONRedirect(issue.Link())
}

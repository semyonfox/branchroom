// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	"gitea.dev/services/taskagent"
)

func toAPIAgentRuns(ctx *context.APIContext, runs []*branchroom_model.AgentRun) []*api.AgentRun {
	out := make([]*api.AgentRun, 0, len(runs))
	for _, run := range runs {
		a := &api.AgentRun{ID: run.ID, Status: api.AgentRunStatus(run.Status), Attempt: run.Attempt, Message: run.Message, ActionRunID: run.ActionRunID, Updated: run.UpdatedUnix.AsTime()}
		if agent, err := branchroom_model.GetTaskAgentByID(ctx, run.RepoID, run.AgentID); err == nil {
			if u, err := user_model.GetUserByID(ctx, agent.UserID); err == nil {
				a.Agent = convert.ToUserWithAccessMode(ctx, u, perm.AccessModeNone)
			}
		}
		out = append(out, a)
	}
	return out
}

// ListAgentRuns lists the agent runs of an issue
func ListAgentRuns(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issues/{index}/agent_runs issue issueListAgentRuns
	// ---
	// summary: List the agent runs of an issue
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunList"
	//   default:
	//     "$ref": "#/responses/error"
	issue := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if issue == nil {
		return
	}
	runs, err := branchroom_model.GetAgentRunsByIssue(ctx, issue.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIAgentRuns(ctx, runs))
}

func getAgentRunForAPI(ctx *context.APIContext) (*issues_model.Issue, *branchroom_model.AgentRun) {
	issue := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if issue == nil {
		return nil, nil
	}
	run, err := branchroom_model.GetAgentRunByID(ctx, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return nil, nil
	}
	if run.IssueID != issue.ID {
		ctx.APIErrorNotFound()
		return nil, nil
	}
	return issue, run
}

// ReportAgentRun lets the agent report progress on its own run
func ReportAgentRun(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/issues/{index}/agent_runs/{id} issue issueReportAgentRun
	// ---
	// summary: Report the status of an agent run. Only the run's own agent token may do this.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: id
	//   description: id of the agent run
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/ReportAgentRunOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunList"
	//   default:
	//     "$ref": "#/responses/error"
	form := web.GetForm[*api.ReportAgentRunOption](ctx)
	_, run := getAgentRunForAPI(ctx)
	if run == nil {
		return
	}
	tokenID, _, err := branchroom_model.CredentialIdentity(ctx, user_model.GetDoerCredential(ctx.Doer))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if run.TokenID == 0 || tokenID != run.TokenID {
		ctx.APIError(http.StatusForbidden, "only the run's agent token can report on it")
		return
	}
	if err := taskagent.Report(ctx, run, branchroom_model.AgentRunStatus(form.Status), form.Message); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIAgentRuns(ctx, []*branchroom_model.AgentRun{run}))
}

// ClaimAgentRunToken hands the agent token to the workflow run that was started for it
func ClaimAgentRunToken(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/agent_runs/{id}/token issue issueClaimAgentRunToken
	// ---
	// summary: Claim the agent's token. Only the Actions job started for the run can call this, once.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: id
	//   description: id of the agent run
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/AgentRunToken"
	//   default:
	//     "$ref": "#/responses/error"
	issue, run := getAgentRunForAPI(ctx)
	if run == nil {
		return
	}
	token, err := taskagent.ClaimToken(ctx, ctx.Doer, issue, run)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusCreated, token)
}

// CancelAgentRun stops an active agent run
func CancelAgentRun(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/agent_runs/{id}/cancel issue issueCancelAgentRun
	// ---
	// summary: Cancel an active agent run
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: id
	//   description: id of the agent run
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	_, run := getAgentRunForAPI(ctx)
	if run == nil {
		return
	}
	if err := taskagent.Cancel(ctx, run, ctx.Doer); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// RetryAgentRun starts a finished agent run again
func RetryAgentRun(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/agent_runs/{id}/retry issue issueRetryAgentRun
	// ---
	// summary: Start a finished agent run again
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the issue
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: id
	//   description: id of the agent run
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	issue, run := getAgentRunForAPI(ctx)
	if run == nil {
		return
	}
	if err := taskagent.Retry(ctx, ctx.Doer, issue, run); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"net/http"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/repo"
	"gitea.dev/services/context"
	"gitea.dev/services/findings"
)

// addFindingRoutes follows commit statuses: the commitstatus scope and code write are enough, since a report sets one.
func addFindingRoutes(m *web.Router) {
	m.Group("/repos/{username}/{reponame}", func() {
		m.Combo("/pulls/{index}/findings", reqRepoReader(unit.TypePullRequests)).Get(repo.ListPullFindings).
			Put(reqToken(), reqFindingReporter, limitFindingUpload, bindStrict(api.ReplaceFindingsOption{}), repo.ReplacePullFindings)
		m.Group("", func() {
			m.Get("/findings", reqRepoWriter(unit.TypeCode), repo.ListFindings)
			m.Patch("/findings/{id}", reqRepoWriter(unit.TypeCode), reqNotAgent("agents can't dismiss findings, ask a person"), bindStrict(api.EditFindingOption{}), repo.EditFinding)
			m.Group("/code-scanning", func() {
				m.Post("/sarifs", limitFindingUpload, bind(api.UploadSARIFOption{}), repo.UploadSARIF)
				m.Get("/sarifs/{id}", repo.GetSARIFUpload)
				m.Put("/analysis", limitFindingUpload, bind(api.UploadSARIFActionOption{}), repo.UploadSARIFFromAction)
				m.Put("/analysis/status", func(ctx *context.APIContext) { ctx.JSON(http.StatusOK, map[string]any{}) }) // telemetry of codeql-action
			}, reqFindingReporter)
		}, reqToken())
	}, tokenRequiresScopes(auth_model.AccessTokenScopeCategoryCommitStatus), repoAssignment(), reqRepoReader(unit.TypeCode), mustNotBeArchived)
}

// reqFindingReporter lets in people who can write code and Actions jobs with security-events: write
func reqFindingReporter(ctx *context.APIContext) {
	if ctx.IsUserRepoWriter([]unit.Type{unit.TypeCode}) {
		return
	}
	if taskID, ok := user_model.GetActionsUserTaskID(ctx.Doer); ok {
		task, err := actions_model.GetTaskByID(ctx, taskID)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		perms, err := actions_model.ComputeTaskTokenPermissions(ctx, task, ctx.Repo.Repository)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		if perms.SecurityEvents && task.RepoID == ctx.Repo.Repository.ID && !task.IsForkPullRequest {
			return
		}
	}
	ctx.APIError(http.StatusForbidden, "reporting findings needs write access to the code, or security-events: write in a workflow")
}

func limitFindingUpload(ctx *context.APIContext) {
	ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, findings.MaxSARIFUpload*4/3+64*1024) // base64 grows by a third
}

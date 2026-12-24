// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"gitea.dev/models/unit"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/repo"
)

// addIssueTaskRoutes adds custom fields and agent runs. Claiming a run token is done by an Actions job, so these skip reqActionsJobWriter.
func addIssueTaskRoutes(m *web.Router) {
	m.Group("", func() {
		m.Group("/issue_fields", func() {
			m.Combo("").Get(repo.ListIssueFields).
				Post(reqToken(), reqRepoAdmin(), bindStrict(api.CreateIssueFieldOption{}), repo.CreateIssueField)
			m.Combo("/{id}").
				Patch(reqToken(), reqRepoAdmin(), bindStrict(api.EditIssueFieldOption{}), repo.EditIssueField).
				Delete(reqToken(), reqRepoAdmin(), repo.DeleteIssueField)
		})
		m.Group("/issues/{index}", func() {
			m.Combo("/fields").Get(repo.ListIssueFieldValues).
				Patch(reqToken(), reqRepoWriter(unit.TypeIssues), bindStrict(api.SetIssueFieldsOption{}), repo.SetIssueFieldValues)
			m.Group("/agent_runs", func() {
				m.Get("", repo.ListAgentRuns)
				m.Patch("/{id}", reqToken(), bindStrict(api.ReportAgentRunOption{}), repo.ReportAgentRun)
				m.Post("/{id}/token", reqToken(), repo.ClaimAgentRunToken)
				m.Post("/{id}/cancel", reqToken(), reqRepoWriter(unit.TypeIssues), repo.CancelAgentRun)
				m.Post("/{id}/retry", reqToken(), mustNotBeArchived, reqRepoWriter(unit.TypeIssues), repo.RetryAgentRun)
			})
		})
	}, mustEnableUnit(unit.TypeIssues), reqRepoReader(unit.TypeIssues))
}

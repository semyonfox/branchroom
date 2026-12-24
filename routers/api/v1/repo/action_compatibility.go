// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	api "gitea.dev/modules/structs"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
)

// GetActionsCompatibility lists what the workflows on the default branch need to run here
func GetActionsCompatibility(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/actions/compatibility repository repoGetActionsCompatibility
	// ---
	// summary: Check whether the repository's workflows can run on this instance
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repository
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionsCompatibility"
	//   default:
	//     "$ref": "#/responses/error"

	commit, err := ctx.Repo.GitRepo.GetBranchCommit(ctx, ctx.Repo.Repository.DefaultBranch)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	readDir, workflows, err := actions_service.CheckWorkflowCompatibility(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo, commit)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	result := &api.ActionsCompatibility{WorkflowDir: readDir, Workflows: make([]*api.ActionsWorkflowCompatibility, 0, len(workflows))}
	for _, workflow := range workflows {
		converted := &api.ActionsWorkflowCompatibility{Path: workflow.Path, Status: string(workflow.Status), Findings: make([]*api.ActionsCompatibilityFinding, 0, len(workflow.Findings))}
		for _, finding := range workflow.Findings {
			converted.Findings = append(converted.Findings, &api.ActionsCompatibilityFinding{
				Status: string(finding.Status), Code: finding.Code, Job: finding.Job, Message: finding.Message(ctx.Locale), Fix: finding.Fix(ctx.Locale),
			})
		}
		result.Workflows = append(result.Workflows, converted)
	}
	ctx.JSON(http.StatusOK, result)
}

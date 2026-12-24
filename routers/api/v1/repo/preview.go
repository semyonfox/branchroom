// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	actions_model "gitea.dev/models/actions"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/preview"
)

// GetPullPreview returns the preview of a pull request
func GetPullPreview(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pulls/{index}/preview repository repoGetPullPreview
	// ---
	// summary: Get the preview of a pull request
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
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: index
	//   in: path
	//   description: index of the pull request
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PullPreview"
	//   default:
	//     "$ref": "#/responses/error"
	pr, err := issues_model.GetPullRequestByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	p, err := actions_model.GetPreviewByPullID(ctx, pr.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if p == nil {
		ctx.APIErrorNotFound()
		return
	}
	ctx.JSON(http.StatusOK, &api.PullPreview{
		ID: p.ID, State: string(p.State), Reason: p.Reason, BaseSHA: p.BaseSHA, HeadSHA: p.HeadSHA,
		BeforeURL: p.BeforeURL, AfterURL: p.AfterURL, Expires: p.ExpiresUnix.AsTime(),
	})
}

// ReportPreview saves the addresses of a preview
func ReportPreview(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/previews/{id} repository repoReportPreview
	// ---
	// summary: Report the addresses of a preview. Only the job that starts the preview can do this, with its own token
	// consumes:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: id
	//   in: path
	//   description: the preview_id input of the workflow
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/ReportPreviewOption"
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	taskID, ok := user_model.GetActionsUserTaskID(ctx.Doer)
	if !ok {
		ctx.APIErrorNotFound()
		return
	}
	form := web.GetForm[*api.ReportPreviewOption](ctx)
	if err := preview.Report(ctx, taskID, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"), form.BeforeURL, form.AfterURL, form.LoginURL); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

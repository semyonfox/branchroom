// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	issues_model "gitea.dev/models/issues"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/utils"
	"gitea.dev/services/context"
	pull_service "gitea.dev/services/pull"
)

func GetPullRequestStack(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pulls/{index}/stack repository repoGetPullRequestStack
	// ---
	// summary: Get the open pull request stack and per-layer merge readiness, base first
	// description: Layers are empty for standalone pull requests. Partial indicates a split, a cycle or the 16-layer limit. Next describes the first action across all pages, including when a merged pull request has an open successor.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repository
	//   type: string
	//   required: true
	// - name: index
	//   in: path
	//   description: pull request number to find in the stack
	//   type: integer
	//   format: int64
	//   required: true
	// - name: page
	//   in: query
	//   description: page number, starting at 1
	//   type: integer
	// - name: limit
	//   in: query
	//   description: maximum number of layers to return per page
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/PullRequestStack"
	//   default:
	//     "$ref": "#/responses/error"

	if pr := stackPull(ctx); pr != nil {
		writeStack(ctx, pr)
	}
}

func RebasePullRequestStack(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pulls/{index}/stack/rebase repository repoRebasePullRequestStack
	// ---
	// summary: Rebase the open layers of a stack onto the target of the merged layer below them
	// description: Only when the stack's next action is rebase. Every branch moves in one atomic push or none does. Pull requests stay open and approvals are rechecked as for any push.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repository
	//   type: string
	//   required: true
	// - name: index
	//   in: path
	//   description: pull request number in the stack
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/RebasePullRequestStackOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PullRequestStack"
	//   default:
	//     "$ref": "#/responses/error"

	pr := stackPull(ctx)
	if pr == nil {
		return
	}
	form := web.GetForm[*api.RebasePullRequestStackOption](ctx)
	if err := pull_service.RebaseStack(ctx, ctx.Doer, ctx.Repo.Permission, pr, form.HeadCommitIDs); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	if pr = stackPull(ctx); pr != nil {
		writeStack(ctx, pr)
	}
}

func stackPull(ctx *context.APIContext) *issues_model.PullRequest {
	pr, err := issues_model.GetPullRequestByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if issues_model.IsErrPullRequestNotExist(err) {
		ctx.APIErrorNotFound()
		return nil
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return nil
	}
	return pr
}

func writeStack(ctx *context.APIContext, pr *issues_model.PullRequest) {
	stack, err := pull_service.GetStackForClient(ctx, ctx.Repo.Repository, pr)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	opts := utils.GetListOptions(ctx)
	layers, err := pull_service.ReviewStack(ctx, util.PaginateSlice(stack.Layers, opts.Page, opts.PageSize))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.SetTotalCountHeader(int64(len(stack.Layers)))
	ctx.JSON(http.StatusOK, api.PullRequestStack{Layers: layers, Total: len(stack.Layers), Partial: stack.Partial, Next: stack.Next})
}

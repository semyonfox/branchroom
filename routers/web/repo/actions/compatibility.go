// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"net/http"

	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
)

// Compatibility lists what the workflows on the default branch need to run here
func Compatibility(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("actions.compat.title")
	ctx.Data["PageIsActions"] = true
	ctx.Data["PageIsActionsCompatibility"] = true
	prepareActionsSidebar(ctx)
	if ctx.Written() {
		return
	}
	commit, err := ctx.Repo.GitRepo.GetBranchCommit(ctx, ctx.Repo.Repository.DefaultBranch)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	readDir, workflows, err := actions_service.CheckWorkflowCompatibility(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo, commit)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["CompatReadDir"] = readDir
	ctx.Data["CompatWorkflows"] = workflows
	ctx.HTML(http.StatusOK, "repo/actions/compatibility")
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	repo_model "gitea.dev/models/repo"
	"gitea.dev/services/context"
	repo_service "gitea.dev/services/repository"
)

func prepareDevLinkSettings(ctx *context.Context) {
	urlTemplate, err := repo_model.GetDevLinkTemplate(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["DevLinkTemplate"] = urlTemplate
}

func handleSettingsPostDevLink(ctx *context.Context) {
	if err := repo_service.SetDevLink(ctx, ctx.Repo.Repository, ctx.FormString("dev_link")); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings")
}

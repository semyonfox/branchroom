// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"strings"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/githubsync"
)

const tplSettingsGitHub templates.TplName = "user/settings/github"

func GitHubAccount(ctx *context.Context) {
	if !setting.Mirror.Enabled {
		ctx.NotFound()
		return
	}
	ctx.Data["Title"] = ctx.Tr("settings.github_account")
	ctx.Data["PageIsSettingsGitHub"] = true
	account, err := repo_model.GetGitHubAccount(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["GitHubAccount"] = account
	ctx.HTML(http.StatusOK, tplSettingsGitHub)
}

func GitHubAccountPost(ctx *context.Context) {
	if !setting.Mirror.Enabled {
		ctx.NotFound()
		return
	}
	link := setting.AppSubURL + "/user/settings/github"
	if ctx.FormString("action") == "unlink" {
		if err := githubsync.UnlinkAccount(ctx, ctx.Doer); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		ctx.Flash.Success(ctx.Tr("settings.github_account.unlinked"))
		ctx.Redirect(link)
		return
	}
	account, err := githubsync.LinkAccount(ctx, ctx.Doer, strings.TrimSpace(ctx.FormString("token")))
	switch {
	case err == nil:
		ctx.Flash.Success(ctx.Tr("settings.github_account.linked", account.Login))
	case errors.Is(err, githubsync.ErrAccountTaken):
		ctx.Flash.Error(ctx.Tr("settings.github_account.taken"))
	case errors.Is(err, githubsync.ErrTokenRejected), errors.Is(err, githubsync.ErrForbidden):
		ctx.Flash.Error(ctx.Tr("settings.github_account.refused"))
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, githubsync.ErrUnavailable):
		ctx.Flash.Error(err.Error())
	default:
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(link)
}

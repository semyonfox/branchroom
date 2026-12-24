// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"
	"strings"

	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/githubsync"
	"gitea.dev/services/migrations"
)

const tplGitHubSwitch templates.TplName = "repo/settings/github_switch"

func prepareGitHubSwitch(ctx *context.Context) {
	if !setting.Mirror.Enabled || ctx.Repo.Repository.IsArchived {
		ctx.NotFound()
		return
	}
	prepareGitHubSync(ctx)
	if ctx.Written() {
		return
	}
	if ctx.Data["CanSwitch"] != true {
		ctx.NotFound()
	}
}

// GitHubSwitch shows the checklist for taking over from GitHub, or the way back once that has happened
func GitHubSwitch(ctx *context.Context) {
	prepareGitHubSwitch(ctx)
	if ctx.Written() {
		return
	}
	if ctx.Data["Connected"] == true {
		checks, err := githubsync.Preflight(ctx, ctx.Repo.Repository)
		if err != nil {
			ctx.Data["ChecksError"] = err.Error()
		}
		ctx.Data["Checks"] = checks
		ctx.Data["CanCopy"] = !setting.Mirror.DisableNewPush
	}
	ctx.HTML(http.StatusOK, tplGitHubSwitch)
}

func GitHubSwitchPost(ctx *context.Context) {
	prepareGitHubSwitch(ctx)
	if ctx.Written() {
		return
	}
	repo := ctx.Repo.Repository
	if repo.FullName() != strings.TrimSpace(ctx.FormString("repo_name")) {
		ctx.Flash.Error(ctx.Tr("form.enterred_invalid_repo_name"))
		ctx.Redirect(ctx.Link)
		return
	}
	switch ctx.FormString("action") {
	case "switch":
		copyTo := strings.TrimSpace(ctx.FormString("copy_address"))
		if copyTo != "" {
			address, err := git.ParseRemoteAddr(copyTo, ctx.FormString("copy_username"), ctx.FormString("copy_password"))
			if err == nil {
				err = migrations.IsMigrateURLAllowed(address)
			}
			if err != nil {
				ctx.Flash.Error(ctx.Tr("repo.settings.make_primary_address_denied"))
				ctx.Redirect(ctx.Link)
				return
			}
			copyTo = address
		}
		if err := githubsync.SwitchOver(ctx, ctx.Doer, repo, copyTo); err != nil {
			gitHubSyncError(ctx, err)
			return
		}
		ctx.Flash.Success(ctx.Tr("repo.settings.github_sync.switch.done"))
		ctx.Redirect(ctx.Repo.RepoLink + "/settings/github_sync")
	case "back":
		secret, left, err := githubsync.SwitchBack(ctx, ctx.Doer, repo, ctx.FormString("token"))
		if err != nil {
			gitHubSyncError(ctx, err)
			return
		}
		// shown in this response only, like the secret after connecting
		prepareGitHubSync(ctx)
		if ctx.Written() {
			return
		}
		ctx.Data["WebhookSecret"] = secret
		ctx.Data["LeftBehind"] = left
		ctx.HTML(http.StatusOK, tplGitHubSwitch)
	default:
		ctx.NotFound()
	}
}

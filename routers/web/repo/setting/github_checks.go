// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/githubsync"
)

const tplGitHubChecks templates.TplName = "repo/settings/github_checks"

// GitHubChecks explains the count, which only starts with the button because it takes up to a hundred requests to GitHub
func GitHubChecks(ctx *context.Context) {
	prepareGitHubChecks(ctx)
	if !ctx.Written() {
		ctx.HTML(http.StatusOK, tplGitHubChecks)
	}
}

func prepareGitHubChecks(ctx *context.Context) {
	if !setting.Mirror.Enabled {
		ctx.NotFound()
		return
	}
	prepareGitHubSync(ctx)
	if !ctx.Written() && ctx.Data["Connected"] != true {
		ctx.NotFound()
	}
}

func GitHubChecksPost(ctx *context.Context) {
	prepareGitHubChecks(ctx)
	if ctx.Written() {
		return
	}
	result, err := githubsync.FindRepeatedChecks(ctx, ctx.Repo.Repository)
	if err != nil {
		if flashGitHubSyncError(ctx, err, true); ctx.Written() {
			return
		}
	}
	ctx.Data["Result"] = result
	ctx.HTML(http.StatusOK, tplGitHubChecks)
}

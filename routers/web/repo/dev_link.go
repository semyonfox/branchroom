// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"gitea.dev/modules/log"
	"gitea.dev/services/context"
	repo_service "gitea.dev/services/repository"
)

func prepareDevLink(ctx *context.Context) {
	branch := ctx.Repo.Repository.DefaultBranch // dev environments open branches, so a tag or commit gets this one
	if ctx.Repo.RefFullName.IsBranch() {
		branch = ctx.Repo.RefFullName.ShortName()
	}
	link, err := repo_service.GetDevLink(ctx, ctx.Repo.Repository, branch)
	if err != nil {
		log.Error("prepareDevLink: %v", err) // the page is still useful without the link
		return
	}
	ctx.Data["DevLink"] = link
}

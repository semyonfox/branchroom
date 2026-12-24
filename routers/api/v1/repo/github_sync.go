// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"io"
	"net/http"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/setting"
	"gitea.dev/services/context"
	"gitea.dev/services/githubsync"
)

// GitHubSyncWebhook receives GitHub's webhook for a repository connected to GitHub, it only starts a sync
func GitHubSyncWebhook(ctx *context.APIContext) {
	if !setting.Mirror.Enabled {
		ctx.APIErrorNotFound()
		return
	}
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, ctx.PathParam("username"), ctx.PathParam("reponame"))
	if err != nil {
		ctx.APIErrorNotFound() // the same answer as a bad signature, so a private repository's name is not confirmed
		return
	}
	payload, err := io.ReadAll(io.LimitReader(ctx.Req.Body, 25*1024*1024)) // GitHub caps deliveries at 25 MB
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	err = githubsync.HandleWebhook(ctx, repo, ctx.Req.Header.Get("X-GitHub-Event"), ctx.Req.Header.Get("X-Hub-Signature-256"), payload)
	if errors.Is(err, githubsync.ErrBadSignature) {
		ctx.APIErrorNotFound()
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

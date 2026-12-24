// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"net/http"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/modules/private"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/web"
	"gitea.dev/services/audit"
	gitea_context "gitea.dev/services/context"
	"gitea.dev/services/githook"
)

// HookPostReceive updates services and users
func HookPostReceive(ctx *gitea_context.PrivateContext) {
	opts := web.GetForm[*private.HookOptions](ctx)
	if opts.IsWiki {
		setting.PanicInDevOrTesting("wiki hook-post-receive is not supported")
		return
	}
	if !loadContextDoerPermission(ctx, opts.UserID, opts.UserExtDoerData) {
		return
	}

	receiveOpts := &githook.ReceiveOptions{
		HookOptions: *opts,
		Repo:        ctx.Repo.Repository,
		GitRepo:     ctx.Repo.GitRepo,
		Doer:        ctx.Doer,
		Permission:  ctx.Repo.Permission,
	}
	wasEmpty := ctx.Repo.Repository.IsEmpty
	// this request comes from the server's own hook, the client address is on the repository:git:write event
	if store := reqctx.GetRequestDataStore(ctx); store != nil {
		audit.SetRequestInfo(store, audit_model.OriginGit, "")
	}
	results := githook.PostReceive(ctx, receiveOpts)
	if len(opts.PullRequestPushOptions) > 0 {
		ctx.JSON(http.StatusOK, private.HookPostReceiveResult{Results: results})
		return
	}
	result, err := githook.PullRequestLinks(ctx, receiveOpts, wasEmpty)
	if err != nil {
		ctx.PrivateInternalErrorf("%v", err)
		return
	}
	ctx.JSON(http.StatusOK, result)
}

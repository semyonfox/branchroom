// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"bytes"
	"net/http"

	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/private"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/web"
	audit_service "gitea.dev/services/audit"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

func servePrivateView(ctx *context.PrivateContext, results *private.ServCommandResults, repo *repo_model.Repository, user *user_model.User, verb string) bool {
	if results.IsWiki || (verb != git.CmdVerbUploadPack && verb != git.CmdVerbReceivePack) {
		return false
	}
	view, err := privatearea.OpenGitView(ctx, repo, user)
	if err != nil {
		ctx.PrivateInternalErrorf("Unable to open private branches of repository %d: %v", repo.ID, err)
		return true
	} else if view == nil {
		return false
	}
	if verb == git.CmdVerbUploadPack { // a push is recorded once it is known which repository it belongs to
		if store := reqctx.GetRequestDataStore(ctx); store != nil {
			audit_service.SetRequestInfo(store, audit_model.OriginSSH, ctx.FormString("remote"))
		}
		audit_service.RecordGitAccess(ctx, user, repo, false, false)
		for _, area := range view.Areas {
			audit_service.RecordGitAccess(ctx, user, area.Hidden, false, false)
		}
	}
	results.PrivateViewPath = view.Path // the SSH command removes it when the connection ends
	ctx.JSON(http.StatusOK, results)
	return true
}

// ServPrivatePush finishes a push whose pack the SSH command stored in the user's view
func ServPrivatePush(ctx *context.PrivateContext) {
	opts := web.GetForm[*private.ServPrivatePushOptions](ctx)
	repo, err := repo_model.GetRepositoryByID(ctx, opts.RepoID)
	if err != nil {
		ctx.PrivateInternalErrorf("ServPrivatePush: %v", err)
		return
	}
	user, err := user_model.GetUserByID(ctx, opts.UserID)
	if err != nil {
		ctx.PrivateInternalErrorf("ServPrivatePush: %v", err)
		return
	}
	view, err := privatearea.ReopenGitView(ctx, opts.ViewName, repo, user)
	if err != nil {
		ctx.PrivateInternalErrorf("ServPrivatePush: %v", err)
		return
	}
	req, err := privatearea.ReadPushRequest(bytes.NewReader(opts.Request))
	if err != nil {
		ctx.PrivateInternalErrorf("ServPrivatePush: %v", err)
		return
	}
	var output bytes.Buffer
	target, err := view.Push(ctx, user, req, &output)
	if target != nil {
		if store := reqctx.GetRequestDataStore(ctx); store != nil {
			audit_service.SetRequestInfo(store, audit_model.OriginSSH, opts.Remote)
		}
		audit_service.RecordGitAccess(ctx, user, target, true, false)
	}
	if err != nil {
		ctx.PrivateInternalErrorf("ServPrivatePush: %v", err)
		return
	}
	ctx.JSON(http.StatusOK, private.ServPrivatePushAnswer{Output: output.Bytes()})
}

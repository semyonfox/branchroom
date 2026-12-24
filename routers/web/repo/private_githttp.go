// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"bufio"
	"bytes"
	"io"
	"net/http"

	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/log"
	"gitea.dev/modules/reqctx"
	"gitea.dev/modules/setting"
	audit_service "gitea.dev/services/audit"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

// openPrivateView returns nil for everyone who can't read a private branch here. The public path then serves them unchanged.
func openPrivateView(ctx *context.Context, h *serviceHandler) (*privatearea.GitView, error) {
	if !setting.Branchroom.PrivateAreas || ctx.Doer == nil || h.isWiki || h.serviceType == ServiceTypeUploadArchive {
		return nil, nil //nolint:nilnil // no view is the normal answer
	}
	if _, isToken := user_model.GetDoerTokenScope(ctx.Doer); ctx.IsBasicAuth && !isToken {
		// a public fetch never checked this, so a plain password must not open private branches either
		if has, err := auth_model.HasTwoFactorOrWebAuthn(ctx, ctx.Doer.ID); err != nil || has {
			return nil, err
		}
	}
	return privatearea.OpenGitView(ctx, h.repo, ctx.Doer)
}

func servePrivateInfoRefs(ctx *context.Context, h *serviceHandler) bool {
	view, err := openPrivateView(ctx, h)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	} else if view == nil {
		return false
	}
	defer view.Close()

	cmd := prepareGitCmdWithAllowedService(h.serviceType, []string{ServiceTypeUploadPack, ServiceTypeReceivePack})
	refs, _, err := cmd.AddArguments("--http-backend-info-refs", ".").WithEnv(prepareGitCmdEnvs(ctx, h)).WithDir(view.Path).RunStdBytes(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	}
	setHeaderNoCache(ctx)
	ctx.Resp.Header().Set("Content-Type", "application/x-git-"+h.serviceType+"-advertisement")
	ctx.Resp.WriteHeader(http.StatusOK)
	_ = pktLineWriteText(ctx.Resp, "# service=git-"+h.serviceType)
	_ = pktLineWriteFlush(ctx.Resp)
	_, _ = ctx.Resp.Write(refs)
	return true
}

func servePrivateRPC(ctx *context.Context, h *serviceHandler, reqBody io.Reader) bool {
	view, err := openPrivateView(ctx, h)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return true
	} else if view == nil {
		return false
	}
	defer view.Close()
	setHeaderNoCache(ctx)
	if store := reqctx.GetRequestDataStore(ctx); store != nil {
		audit_service.SetRequestInfo(store, audit_model.OriginGit, httplib.RemoteHost(ctx.Req))
	}

	body := bufio.NewReader(reqBody)
	if h.serviceType == ServiceTypeUploadPack {
		if head, _ := body.Peek(64); !bytes.Contains(head, []byte("command=ls-refs")) {
			audit_service.RecordGitAccess(ctx, ctx.Doer, h.repo, false, false)
			for _, area := range view.Areas {
				audit_service.RecordGitAccess(ctx, ctx.Doer, area.Hidden, false, false)
			}
		}
		err = gitcmd.NewCommand("upload-pack", "--stateless-rpc", ".").WithRepo(gitrepo.RepositoryUnmanaged(view.Path)).
			WithEnv(prepareGitCmdEnvs(ctx, h)).WithStdinCopy(body).WithStdoutCopy(ctx.Resp).RunWithStderr(ctx)
	} else {
		err = servePrivatePush(ctx, view, body)
	}
	if err != nil && !gitcmd.IsErrorCanceledOrKilled(err) && !httplib.IsClientOrNetworkError(ctx, err) {
		log.Error("Fail to serve RPC(%s) for private areas of repo %d: %v", h.serviceType, h.repo.ID, err)
	}
	return true
}

func servePrivatePush(ctx *context.Context, view *privatearea.GitView, body io.Reader) error {
	req, err := privatearea.ReadPushRequest(body)
	if err != nil {
		ctx.Resp.WriteHeader(http.StatusBadRequest)
		return err
	}
	if req.IsEmpty() {
		return nil
	}
	if err := req.ReceivePack(ctx, view.Path, body); err != nil {
		ctx.Resp.WriteHeader(http.StatusBadRequest)
		return err
	}
	target, err := view.Push(ctx, ctx.Doer, req, ctx.Resp)
	if target != nil {
		audit_service.RecordGitAccess(ctx, ctx.Doer, target, true, false)
	}
	return err
}

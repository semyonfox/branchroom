// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"strconv"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/handover"
)

const (
	tplHandoverList templates.TplName = "admin/handover/list"
	tplHandoverView templates.TplName = "admin/handover/view"
)

func HandoverClaims(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("admin.handover")
	ctx.Data["PageIsAdminHandover"] = true
	claims, err := handover.FindClaims(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Claims"] = claims
	ctx.HTML(http.StatusOK, tplHandoverList)
}

func getClaim(ctx *context.Context) *handover.Relation {
	r, err := handover.GetRelation(ctx, ctx.PathParamInt64("ownerid"))
	if err == nil && !r.IsClaimed() {
		err = util.NewNotExistErrorf("no open claim")
	}
	if err != nil {
		if errors.Is(err, util.ErrNotExist) {
			ctx.Flash.Info(ctx.Tr("handover.changed"))
			ctx.Redirect(setting.AppSubURL + "/-/admin/handover")
			return nil
		}
		ctx.ServerErrorAuto(err)
		return nil
	}
	return r
}

func HandoverClaim(ctx *context.Context) {
	r := getClaim(ctx)
	if ctx.Written() {
		return
	}
	holdings, err := handover.FindHoldings(ctx, r.Owner)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	all := holdings.Repos
	holdings.Repos = make(repo_model.RepositoryList, 0, len(all))
	workspaces := false
	for _, repo := range all {
		if r.IncludePrivate || !handover.IsPrivate(r.Owner, repo) {
			holdings.Repos = append(holdings.Repos, repo)
			workspaces = workspaces || holdings.Workspaces[repo.ID] > 0
		}
	}
	if ctx.Data["CanDecide"], err = handover.CanDecide(ctx, ctx.Doer, r); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("admin.handover.title", r.Owner.Name)
	ctx.Data["PageIsAdminHandover"] = true
	ctx.Data["Claim"] = r
	ctx.Data["Holdings"] = holdings
	ctx.Data["StayPrivate"] = len(all) - len(holdings.Repos)
	ctx.Data["HasWorkspaces"] = workspaces
	ctx.Data["MailEnabled"] = setting.MailService != nil
	ctx.HTML(http.StatusOK, tplHandoverView)
}

func HandoverDecidePost(ctx *context.Context) {
	r := getClaim(ctx)
	if ctx.Written() {
		return
	}
	link := setting.AppSubURL + "/-/admin/handover"
	var err error
	if ctx.FormString("decision") == "approve" {
		var moved int
		var left []handover.LeftRepository
		moved, left, err = handover.Approve(ctx, ctx.Doer, r, ctx.FormBool("retire_workspaces"))
		flashMoved(ctx, r.To, moved, left)
		if err == nil && len(left) > 0 {
			link += "/" + strconv.FormatInt(r.OwnerID, 10)
		} else if err == nil && moved == 0 {
			ctx.Flash.Success(ctx.Tr("admin.handover.nothing_moved"))
		}
	} else if err = handover.Refuse(ctx, ctx.Doer, r); err == nil {
		ctx.Flash.Success(ctx.Tr("admin.handover.refused"))
	}
	switch {
	case err == nil:
	case errors.Is(err, handover.ErrInvolved):
		ctx.Flash.Error(ctx.Tr("admin.handover.involved"))
	case errors.Is(err, handover.ErrNotReady):
		ctx.Flash.Error(ctx.Tr("admin.handover.not_ready"))
	case errors.Is(err, handover.ErrInvalidSuccessor), errors.Is(err, handover.ErrInvalidReceiver):
		ctx.Flash.Error(ctx.Tr("admin.handover.unusable", r.To.Name))
	case errors.Is(err, handover.ErrChanged):
		ctx.Flash.Error(ctx.Tr("admin.handover.stopped"))
	default:
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.JSONRedirect(link)
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/handover"
)

const (
	tplSettingsSuccessor templates.TplName = "user/settings/successor"
	tplHandoverObject    templates.TplName = "user/handover"
)

func successorLink() string { return setting.AppSubURL + "/user/settings/successor" }

// PersonOnly keeps agents and impersonating administrators from deciding who gets someone's repositories
func PersonOnly(ctx *context.Context) {
	_, hasToken := user_model.GetDoerTokenScope(ctx.Doer)
	if hasToken || !ctx.Doer.IsIndividual() || context.IsDoerSessionImpersonated(ctx.Session) {
		ctx.JSONError(ctx.Tr("handover.person_only"))
	}
}

func Successor(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("settings.successor")
	ctx.Data["PageIsSettingsSuccessor"] = true
	own, err := handover.GetRelation(ctx, ctx.Doer.ID)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Own"] = own
	if ctx.Data["NamedBy"], err = handover.FindNamedBy(ctx, ctx.Doer); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.HTML(http.StatusOK, tplSettingsSuccessor)
}

func finishSuccessor(ctx *context.Context, err error, done string) {
	switch {
	case err == nil:
		ctx.Flash.Success(ctx.Tr(done))
		ctx.JSONRedirect(successorLink())
	case errors.Is(err, handover.ErrInvalidSuccessor):
		ctx.JSONError(ctx.Tr("settings.successor.invalid"))
	case errors.Is(err, handover.ErrInvolved):
		ctx.JSONError(ctx.Tr("settings.successor.own_claim"))
	case errors.Is(err, handover.ErrChanged):
		ctx.JSONError(ctx.Tr("handover.changed"))
	default:
		ctx.ServerErrorAuto(err)
	}
}

func SuccessorPost(ctx *context.Context) {
	err := handover.NameSuccessor(ctx, ctx.Doer, ctx.FormTrim("successor"), ctx.FormBool("include_private"))
	finishSuccessor(ctx, err, "settings.successor.named")
}

func SuccessorPrivatePost(ctx *context.Context) {
	finishSuccessor(ctx, handover.SetIncludePrivate(ctx, ctx.Doer, ctx.FormBool("include_private")), "settings.successor.saved")
}

func SuccessorRemovePost(ctx *context.Context) {
	own, err := handover.GetRelation(ctx, ctx.Doer.ID)
	if err == nil {
		err = handover.Remove(ctx, ctx.Doer, own)
	}
	finishSuccessor(ctx, err, "settings.successor.removed")
}

func SuccessorObjectPost(ctx *context.Context) {
	own, err := handover.GetRelation(ctx, ctx.Doer.ID)
	if err == nil {
		err = handover.Object(ctx, own, "the site")
	}
	finishSuccessor(ctx, err, "handover.object.done")
}

func asSuccessor(ctx *context.Context, done string, act func(r *handover.Relation) error) {
	r, err := handover.GetRelation(ctx, ctx.FormInt64("owner"))
	if err == nil {
		err = act(r)
	}
	finishSuccessor(ctx, err, done)
}

func SuccessorAcceptPost(ctx *context.Context) {
	asSuccessor(ctx, "settings.successor.accepted", func(r *handover.Relation) error {
		return handover.Accept(ctx, ctx.Doer, r)
	})
}

func SuccessorDeclinePost(ctx *context.Context) {
	asSuccessor(ctx, "settings.successor.removed", func(r *handover.Relation) error {
		return handover.Remove(ctx, ctx.Doer, r)
	})
}

func SuccessorClaimPost(ctx *context.Context) {
	if ctx.FormTrim("reason") == "" {
		ctx.JSONErrorWithField(ctx.Tr("settings.successor.reason_required"), "reason")
		return
	}
	asSuccessor(ctx, "settings.successor.claimed", func(r *handover.Relation) error {
		return handover.Claim(ctx, ctx.Doer, r, ctx.FormTrim("reason"))
	})
}

func SuccessorClaimWithdrawPost(ctx *context.Context) {
	asSuccessor(ctx, "settings.successor.claim_withdrawn", func(r *handover.Relation) error {
		return handover.WithdrawClaim(ctx, ctx.Doer, r)
	})
}

// HandoverObject is where the link in the notice leads. It works without signing in, for owners who lost access
func HandoverObject(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("handover.object.title")
	ctx.Resp.Header().Set("Referrer-Policy", "no-referrer")
	r, err := handover.GetRelationByToken(ctx, ctx.PathParam("token"))
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Claim"] = r
	ctx.HTML(http.StatusOK, tplHandoverObject)
}

func HandoverObjectPost(ctx *context.Context) {
	link := setting.AppSubURL + "/user/handover/" + ctx.PathParam("token")
	r, err := handover.GetRelationByToken(ctx, ctx.PathParam("token"))
	if err == nil {
		err = handover.Object(ctx, r, "the link in the mail")
	}
	if err != nil && !errors.Is(err, util.ErrNotExist) && !errors.Is(err, handover.ErrChanged) {
		ctx.ServerErrorAuto(err)
		return
	}
	if err == nil {
		ctx.Flash.Success(ctx.Tr("handover.object.done"))
	}
	ctx.Redirect(link)
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/handover"
	"gitea.dev/services/offboard"
)

const tplUserLeaving templates.TplName = "admin/user/leaving"

func leavingUser(ctx *context.Context) *user_model.User {
	u, err := user_model.GetUserByID(ctx, ctx.PathParamInt64("userid"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return nil
	}
	if u.IsOrganization() {
		ctx.NotFound()
		return nil
	}
	return u
}

// UserLeaving shows what an account can still use, and after the button what is left of it
func UserLeaving(ctx *context.Context) {
	u := leavingUser(ctx)
	if ctx.Written() {
		return
	}
	access, err := offboard.FindAccess(ctx, u)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	tokens, err := offboard.FindResponsibleTokens(ctx, u)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ownerIDs := make(container.Set[int64])
	for _, token := range tokens {
		ownerIDs.Add(token.UID)
	}
	owners, err := user_model.GetUsersMapByIDs(ctx, ownerIDs.Values())
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if ctx.Data["Holdings"], err = handover.FindHoldings(ctx, u); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("admin.users.leaving.title", u.Name)
	ctx.Data["PageIsAdminUsers"] = true
	ctx.Data["User"] = u
	ctx.Data["Access"] = access
	ctx.Data["ResponsibleTokens"] = tokens
	ctx.Data["TokenOwners"] = owners
	ctx.Data["IsSelf"] = u.ID == ctx.Doer.ID
	ctx.Data["IsLastAdmin"] = user_model.IsLastAdminUser(ctx, u)
	ctx.HTML(http.StatusOK, tplUserLeaving)
}

func UserLeavingPost(ctx *context.Context) {
	u := leavingUser(ctx)
	if ctx.Written() {
		return
	}
	failed, err := offboard.EndAccess(ctx, ctx.Doer, u)
	switch {
	case errors.Is(err, offboard.ErrSelf):
		ctx.Flash.Error(ctx.Tr("admin.users.leaving.self"))
	case errors.Is(err, offboard.ErrLastAdmin):
		ctx.Flash.Error(ctx.Tr("admin.users.leaving.last_admin"))
	case err != nil:
		log.Error("UserLeavingPost %s: %v", u.Name, err)
		names := make([]string, 0, len(failed))
		for _, key := range failed {
			names = append(names, ctx.Locale.TrString("admin.users.leaving.step."+key))
		}
		ctx.Flash.Error(ctx.Tr("admin.users.leaving.failed", strings.Join(names, ", ")))
	default:
		ctx.Flash.Success(ctx.Tr("admin.users.leaving.success", u.Name))
	}
	ctx.Redirect(ctx.Link)
}

// UserHandoverPost gives the repositories of an account to someone else
func UserHandoverPost(ctx *context.Context) {
	u := leavingUser(ctx)
	if ctx.Written() {
		return
	}
	to, err := user_model.GetUserByName(ctx, ctx.FormTrim("to"))
	if err != nil {
		if errors.Is(err, util.ErrNotExist) {
			ctx.JSONErrorWithField(ctx.Tr("admin.users.handover.invalid"), "to")
			return
		}
		ctx.ServerErrorAuto(err)
		return
	}
	moved, left, err := handover.MoveRepositories(ctx, ctx.Doer, u, to, handover.MoveOptions{
		IncludePrivate:   ctx.FormBool("include_private"),
		RetireWorkspaces: ctx.FormBool("retire_workspaces"),
	})
	if errors.Is(err, handover.ErrInvalidReceiver) {
		ctx.JSONErrorWithField(ctx.Tr("admin.users.handover.invalid"), "to")
		return
	} else if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	flashMoved(ctx, to, moved, left)
	ctx.JSONRedirect(setting.AppSubURL + "/-/admin/users/" + strconv.FormatInt(u.ID, 10) + "/leaving")
}

func flashMoved(ctx *context.Context, to *user_model.User, moved int, left []handover.LeftRepository) {
	if moved > 0 {
		ctx.Flash.Success(ctx.TrN(moved, "admin.users.handover.moved_1", "admin.users.handover.moved_n", moved, to.Name))
	}
	if len(left) > 0 {
		names := make([]string, 0, len(left))
		for _, l := range left {
			names = append(names, l.Repo.Name+" ("+ctx.Locale.TrString("admin.users.handover.reason."+string(l.Reason))+")")
		}
		ctx.Flash.Warning(ctx.Tr("admin.users.handover.left", strings.Join(names, ", ")))
	}
}

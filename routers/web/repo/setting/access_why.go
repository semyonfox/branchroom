// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"
	"slices"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	branchroom_service "gitea.dev/services/branchroom"
	"gitea.dev/services/context"
)

const tplAccessWhy templates.TplName = "repo/settings/access/why"

// AccessWhy explains what one person can do in the repository and what gives it to them
func AccessWhy(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("repo.settings.access_why")
	ctx.Data["PageIsSettingsCollaboration"] = true

	name := ctx.FormString("user")
	ctx.Data["UserName"] = name

	var person *user_model.User
	if name != "" {
		u, err := user_model.GetUserByName(ctx, name)
		if err != nil && !user_model.IsErrUserNotExist(err) {
			ctx.ServerErrorAuto(err)
			return
		}
		if err != nil || u.IsOrganization() || !user_model.IsUserVisibleToViewer(ctx, u, ctx.Doer) {
			ctx.Data["PersonNotFound"] = true
			ctx.HTML(http.StatusOK, tplAccessWhy)
			return
		}
		person = u
	}

	explanation, err := access.ExplainUserRepoPermission(ctx, ctx.Repo.Repository, person)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Person"] = person
	ctx.Data["Explanation"] = explanation

	// an administrator who can't manage private areas must not learn that one exists
	if setting.Branchroom.Enabled && person != nil {
		canManage, err := branchroom_service.CanManageRepositoryScopes(ctx, ctx.Repo.Repository.ID, branchroom_service.ActorFromUser(ctx.Doer))
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if canManage {
			grants, err := branchroom_model.FindUserAccess(ctx, person.ID)
			if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			ctx.Data["ShowPrivateAreas"] = true
			ctx.Data["PrivateAreas"] = slices.DeleteFunc(grants, func(grant *branchroom_model.UserAccess) bool {
				return grant.RepoID != ctx.Repo.Repository.ID || grant.ScopeState != branchroom_model.ScopeStateActive || !grant.IsActiveAt(timeutil.TimeStampNow())
			})
		}
	}
	ctx.HTML(http.StatusOK, tplAccessWhy)
}

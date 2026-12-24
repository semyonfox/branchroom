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
	"gitea.dev/services/privatearea"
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
	if person != nil {
		if err := loadHiddenAreasOf(ctx, person); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
	}
	ctx.HTML(http.StatusOK, tplAccessWhy)
}

type hiddenArea struct {
	Name string
	*branchroom_model.AreaMember
}

// loadHiddenAreasOf only looks at the areas the viewer manages, and says nothing when there are none
func loadHiddenAreasOf(ctx *context.Context, person *user_model.User) error {
	areas, err := privatearea.FindManageable(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil || len(areas) == 0 {
		return err
	}
	var hidden []hiddenArea
	for _, area := range areas {
		members, err := branchroom_model.FindAreaMembers(ctx, area.ScopeID, timeutil.TimeStampNow())
		if err != nil {
			return err
		}
		for _, member := range members {
			if member.UserID == person.ID {
				hidden = append(hidden, hiddenArea{area.Name, member})
			}
		}
	}
	ctx.Data["ShowPrivateAreas"] = true
	ctx.Data["HiddenAreas"] = hidden
	return nil
}

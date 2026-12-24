// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"slices"

	activities_model "gitea.dev/models/activities"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	inbox_service "gitea.dev/services/inbox"

	"xorm.io/builder"
)

type homeUpdate struct {
	Action *activities_model.Action
	Pushes int
}

func Home(ctx *context.Context) {
	prepareDashboardContextUserOrgTeams(ctx)
	if ctx.Written() {
		return
	}
	ctx.Data["Title"] = ctx.Tr("inbox.home")
	ctx.Data["PageIsDashboard"] = true
	ctx.Data["MirrorsEnabled"] = setting.Mirror.Enabled
	count, err := organization.GetOrganizationCount(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["UserOrgsCount"] = count
	ctx.PageData["dashboardRepoList"] = map[string]any{"searchLimit": setting.UI.User.RepoPagingNum, "uid": ctx.Doer.ID}
	prepares := []func(*context.Context) error{prepareHomeInbox, prepareHomeUpdates, prepareHomeDiscover}
	if ctx.DoerNeedTwoFactorAuth() {
		prepares = nil // the page only says what to do first
	}
	for _, prepare := range prepares {
		if err := prepare(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
	}
	ctx.HTML(http.StatusOK, templates.TplName("user/home/page"))
}

func prepareHomeInbox(ctx *context.Context) error {
	inbox, err := inbox_service.GetHome(ctx, ctx.Locale, ctx.Doer)
	if err != nil {
		return err
	}
	if err := prepareInboxItems(ctx, inbox); err != nil {
		return err
	}
	ctx.Data["Inbox"] = inbox
	ctx.Data["InboxViews"] = inbox_service.Views
	return nil
}

func prepareHomeUpdates(ctx *context.Context) error {
	cond, err := activities_model.ActivityQueryCondition(ctx, activities_model.GetFeedsOptions{Actor: ctx.Doer, IncludePrivate: true})
	if err != nil {
		return err
	}
	uid := ctx.Doer.ID
	watched := builder.Select("repo_id").From("watch").Where(builder.Eq{"user_id": uid}.And(builder.In("mode", repo_model.WatchModeNormal, repo_model.WatchModeAuto, repo_model.WatchModeCustom)))
	starred := builder.Select("repo_id").From("star").Where(builder.Eq{"uid": uid})
	followed := builder.Select("follow_id").From("follow").Where(builder.Eq{"user_id": uid})
	network := builder.Or(builder.Eq{"act_user_id": uid}, builder.In("repo_id", watched), builder.In("repo_id", starred), builder.In("act_user_id", followed))
	canRead := func(unitType unit.Type) builder.Cond {
		return builder.In("repo_id", builder.Select("id").From("repository").Where(repo_model.AccessibleRepositoryCondition(ctx.Doer, unitType)))
	}
	readable := builder.Or(
		builder.In("op_type", activities_model.ActionCreateRepo, activities_model.ActionRenameRepo, activities_model.ActionTransferRepo, activities_model.ActionStarRepo, activities_model.ActionWatchRepo),
		builder.In("op_type", activities_model.ActionCommitRepo, activities_model.ActionPushTag, activities_model.ActionDeleteTag, activities_model.ActionDeleteBranch,
			activities_model.ActionMirrorSyncPush, activities_model.ActionMirrorSyncCreate, activities_model.ActionMirrorSyncDelete).And(canRead(unit.TypeCode)),
		builder.Eq{"op_type": activities_model.ActionPublishRelease}.And(canRead(unit.TypeReleases)),
		builder.In("op_type", activities_model.ActionCreateIssue, activities_model.ActionCommentIssue, activities_model.ActionCloseIssue, activities_model.ActionReopenIssue).And(canRead(unit.TypeIssues)),
		builder.In("op_type", activities_model.ActionCreatePullRequest, activities_model.ActionMergePullRequest, activities_model.ActionClosePullRequest,
			activities_model.ActionReopenPullRequest, activities_model.ActionCommentPull, activities_model.ActionApprovePullRequest, activities_model.ActionRejectPullRequest,
			activities_model.ActionPullReviewDismissed, activities_model.ActionPullRequestReadyForReview, activities_model.ActionAutoMergePullRequest).And(canRead(unit.TypePullRequests)),
	)
	var actions activities_model.ActionList
	if err := db.GetEngine(ctx).Where(cond).And(network).And(readable).And("`action`.user_id = `action`.act_user_id").
		Desc("created_unix", "id").Limit(30).Find(&actions); err != nil {
		return err
	}
	if err := actions.LoadAttributes(ctx); err != nil {
		return err
	}
	updates := groupHomeUpdates(actions)
	ctx.Data["HomeUpdates"] = updates[:min(len(updates), 15)]
	return nil
}

func groupHomeUpdates(actions activities_model.ActionList) []homeUpdate {
	var updates []homeUpdate
	for _, action := range actions {
		if action.Repo == nil || action.ActUser == nil {
			continue
		}
		push := action.OpType == activities_model.ActionCommitRepo || action.OpType == activities_model.ActionMirrorSyncPush
		if push && len(updates) > 0 {
			last := &updates[len(updates)-1]
			if last.Pushes > 0 && last.Action.RepoID == action.RepoID {
				last.Pushes++
				continue
			}
		}
		update := homeUpdate{Action: action}
		if push {
			update.Pushes = 1
		}
		updates = append(updates, update)
	}
	return updates
}

func prepareHomeDiscover(ctx *context.Context) error {
	repos, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
		Actor: ctx.Doer, AllPublic: true, OrderBy: db.SearchOrderByNewest,
		ListOptions: db.ListOptions{Page: 1, PageSize: 8},
	})
	if err != nil {
		return err
	}
	// your own repositories are already on the left, discover is for everyone else's
	repos = slices.DeleteFunc(repos, func(repo *repo_model.Repository) bool { return repo.OwnerID == ctx.Doer.ID })
	ctx.Data["HomeDiscoverRepos"] = repos[:min(len(repos), 3)]
	starred := repo_model.SearchRepositoryCondition(repo_model.SearchRepoOptions{
		Actor: ctx.Doer, AllPublic: true, Private: true, StarredByID: ctx.Doer.ID, UnitType: unit.TypeReleases,
	}).And(repo_model.AccessibleRepositoryCondition(ctx.Doer, unit.TypeReleases))
	var releases []*repo_model.Release
	if err := db.GetEngine(ctx).Where("is_draft = ? AND is_tag = ?", false, false).
		And(builder.In("repo_id", builder.Select("id").From("repository").Where(starred))).
		Desc("published_unix", "id").Limit(3).Find(&releases); err != nil {
		return err
	}
	if len(releases) > 0 {
		ids := make([]int64, 0, len(releases))
		for _, release := range releases {
			ids = append(ids, release.RepoID)
		}
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
		if err != nil {
			return err
		}
		for _, release := range releases {
			release.Repo = repos[release.RepoID]
		}
	}
	ctx.Data["HomeReleases"] = releases
	return nil
}

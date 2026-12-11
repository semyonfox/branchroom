// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	issue_service "gitea.dev/services/issue"
)

// ListSubIssues lists child issues linked under a parent issue.
func ListSubIssues(ctx *context.APIContext) {
	parent := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if parent == nil {
		return
	}
	children, err := issues_model.GetSubIssues(ctx, parent.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	refs := make([]*api.IssueRef, 0, len(children))
	for _, child := range children {
		refs = append(refs, convert.ToIssueRef(ctx, child))
	}
	ctx.JSON(http.StatusOK, refs)
}

// AddSubIssue links an existing issue (same repo or cross-repo) as a sub-issue.
func AddSubIssue(ctx *context.APIContext) {
	parent := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if parent == nil {
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.Status(http.StatusForbidden)
		return
	}
	form := web.GetForm[*api.AddSubIssueOption](ctx)
	targetRepo := ctx.Repo.Repository
	if form.Owner != "" && form.Repo != "" {
		var err error
		targetRepo, err = repo_model.GetRepositoryByOwnerAndName(ctx, form.Owner, form.Repo)
		if err != nil {
			ctx.APIErrorAuto(err)
			return
		}
	}
	child, err := issues_model.GetIssueByIndex(ctx, targetRepo.ID, form.SubIssueIndex)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	child.Repo = targetRepo
	if err := issue_service.AddSubIssue(ctx, parent, child, ctx.Doer); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusCreated, convert.ToIssueRef(ctx, child))
}

// RemoveSubIssue detaches a child issue from its parent.
func RemoveSubIssue(ctx *context.APIContext) {
	parent := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if parent == nil {
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.Status(http.StatusForbidden)
		return
	}
	child, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("sub_index"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	if err := issue_service.RemoveSubIssue(ctx, parent, child); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// ListSavedViews lists shared repository views and the doer's personal views.
func ListSavedViews(ctx *context.APIContext) {
	var userID int64
	if ctx.Doer != nil {
		userID = ctx.Doer.ID
	}
	views, err := issues_model.ListSavedViews(ctx, ctx.Repo.Repository.ID, userID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.SavedView, 0, len(views))
	for _, v := range views {
		out = append(out, toAPISavedView(v))
	}
	ctx.JSON(http.StatusOK, out)
}

// CreateSavedView creates a personal or shared repository view.
func CreateSavedView(ctx *context.APIContext) {
	form := web.GetForm[*api.CreateSavedViewOption](ctx)
	if form.IsShared && !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.Status(http.StatusForbidden)
		return
	}
	v := &issues_model.SavedView{
		RepoID:   ctx.Repo.Repository.ID,
		UserID:   ctx.Doer.ID,
		Name:     form.Name,
		Query:    form.Query,
		SortType: form.SortType,
		ViewType: form.ViewType,
		IsShared: form.IsShared,
	}
	if err := issues_model.CreateSavedView(ctx, v); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusCreated, toAPISavedView(v))
}

// DeleteSavedView deletes a saved view owned by the doer or any shared view for repo writers.
func DeleteSavedView(ctx *context.APIContext) {
	v, err := issues_model.GetSavedViewByID(ctx, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	if v.RepoID != ctx.Repo.Repository.ID {
		ctx.Status(http.StatusNotFound)
		return
	}
	if v.UserID != ctx.Doer.ID && !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.Status(http.StatusForbidden)
		return
	}
	if err := issues_model.DeleteSavedView(ctx, v.ID); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

func toAPISavedView(v *issues_model.SavedView) *api.SavedView {
	return &api.SavedView{
		ID:       v.ID,
		RepoID:   v.RepoID,
		UserID:   v.UserID,
		Name:     v.Name,
		Query:    v.Query,
		SortType: v.SortType,
		ViewType: v.ViewType,
		IsShared: v.IsShared,
	}
}

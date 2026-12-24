// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	issue_service "gitea.dev/services/issue"
)

func issueFilters(ctx *context.APIContext) ([]int, bool) {
	switch ctx.FormString("type") {
	case "", "issues", "pulls", "questions":
	default:
		ctx.APIError(http.StatusBadRequest, "type must be issues, pulls or questions")
		return nil, false
	}
	switch ctx.FormString("state") {
	case "", "open", "closed", "all":
	default:
		ctx.APIError(http.StatusBadRequest, "state must be open, closed or all")
		return nil, false
	}
	for _, name := range []string{"page", "limit"} {
		if raw := ctx.FormString(name); raw != "" {
			n, err := strconv.ParseUint(raw, 10, 31)
			if err != nil || name == "page" && n == 0 {
				ctx.APIError(http.StatusBadRequest, "invalid "+name)
				return nil, false
			}
		}
	}
	raw := ctx.FormString("priority")
	if strings.TrimSpace(raw) == "" {
		return nil, true
	}
	var out []int
	seen := make(map[int]bool)
	for part := range strings.SplitSeq(raw, ",") {
		p, ok := issues_model.ParsePriority(part)
		if !ok || strings.TrimSpace(part) == "" {
			ctx.APIError(http.StatusBadRequest, "invalid priority, expected none, low, medium, high or urgent")
			return nil, false
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, true
}

func ListSubIssues(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issues/{index}/sub_issues issue issueListSubIssues
	// ---
	// summary: List visible child issues
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// - name: index
	//   in: path
	//   required: true
	//   type: integer
	//   format: int64
	// responses:
	//   "200":
	//     "$ref": "#/responses/IssueRefList"
	//   default:
	//     "$ref": "#/responses/error"

	parent := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if parent == nil {
		return
	}
	_, children, err := issue_service.SubIssuesVisibleTo(ctx, parent, ctx.Doer)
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

func AddSubIssue(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/sub_issues issue issueAddSubIssue
	// ---
	// summary: Link a child issue. Supply both owner and repo for a different repository.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// - name: index
	//   in: path
	//   required: true
	//   type: integer
	//   format: int64
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/AddSubIssueOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/IssueRef"
	//   default:
	//     "$ref": "#/responses/error"

	parent := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if parent == nil {
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.Status(http.StatusForbidden)
		return
	}
	form := web.GetForm[*api.AddSubIssueOption](ctx)
	if (form.Owner == "") != (form.Repo == "") {
		ctx.APIError(http.StatusBadRequest, "provide both owner and repo or omit both")
		return
	}
	targetRepo := ctx.Repo.Repository
	if form.Owner != "" && form.Repo != "" {
		var err error
		targetRepo, err = repo_model.GetRepositoryByOwnerAndName(ctx, form.Owner, form.Repo)
		if errors.Is(err, util.ErrNotExist) {
			ctx.APIErrorAuto(util.ErrNotExist) // the same answer as for a repository or issue the doer can't read
			return
		} else if err != nil {
			ctx.APIErrorAuto(err)
			return
		}
	}
	child, err := issues_model.GetIssueByIndex(ctx, targetRepo.ID, form.SubIssueIndex)
	if errors.Is(err, util.ErrNotExist) {
		ctx.APIErrorAuto(util.ErrNotExist)
		return
	} else if err != nil {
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

func RemoveSubIssue(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/issues/{index}/sub_issues/{sub_index} issue issueRemoveSubIssue
	// ---
	// summary: Unlink a child issue in this repository
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// - name: index
	//   in: path
	//   required: true
	//   type: integer
	//   format: int64
	// - name: sub_index
	//   in: path
	//   required: true
	//   type: integer
	//   format: int64
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"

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

func ListSavedViews(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issues/saved_views issue issueListSavedViews
	// ---
	// summary: List visible saved issue views
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/SavedViewList"
	//   default:
	//     "$ref": "#/responses/error"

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

func CreateSavedView(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/saved_views issue issueCreateSavedView
	// ---
	// summary: Save an issue view
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/CreateSavedViewOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/SavedView"
	//   default:
	//     "$ref": "#/responses/error"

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

func DeleteSavedView(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/issues/saved_views/{id} issue issueDeleteSavedView
	// ---
	// summary: Delete a saved issue view
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// - name: id
	//   in: path
	//   required: true
	//   type: integer
	//   format: int64
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"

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

func RolloverMilestoneAPI(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/milestones/{id}/rollover issue issueRolloverMilestone
	// ---
	// summary: Move open issues to an existing or new milestone and close the source
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   required: true
	//   type: string
	// - name: repo
	//   in: path
	//   required: true
	//   type: string
	// - name: id
	//   in: path
	//   required: true
	//   type: integer
	//   format: int64
	// - name: target_milestone_id
	//   in: query
	//   type: integer
	//   format: int64
	//   minimum: 1
	//   description: Existing open destination milestone. Omit to create the next milestone.
	// responses:
	//   "200":
	//     description: Destination milestone and number of issues moved
	//     schema:
	//       type: object
	//       properties:
	//         target_milestone:
	//           "$ref": "#/definitions/Milestone"
	//         moved_issues:
	//           type: integer
	//   default:
	//     "$ref": "#/responses/error"

	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) || ctx.Repo.Repository.IsArchived {
		ctx.Status(http.StatusForbidden)
		return
	}
	source, err := issues_model.GetMilestoneByRepoID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	var targetID int64
	if ctx.Req.URL.Query().Has("target_milestone_id") {
		targetID, err = strconv.ParseInt(ctx.FormString("target_milestone_id"), 10, 64)
		if err != nil || targetID <= 0 {
			ctx.APIError(http.StatusBadRequest, "target_milestone_id must be a positive integer")
			return
		}
	}
	target, moved, err := issue_service.RolloverMilestone(ctx, ctx.Repo.Repository, source, ctx.Doer, targetID)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{
		"target_milestone": convert.ToAPIMilestone(target),
		"moved_issues":     moved,
	})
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

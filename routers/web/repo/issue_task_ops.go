// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	"gitea.dev/models/renderhelper"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	issue_service "gitea.dev/services/issue"
)

func parsePriorityFilter(raw string) []int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []int
	seen := make(map[int]bool)
	for part := range strings.SplitSeq(raw, ",") {
		if p, ok := issues_model.ParsePriority(part); ok && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func UpdateIssuePriority(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if !ctx.Repo.Permission.CanWriteIssuesOrPulls(issue.IsPull) || ctx.Repo.Repository.IsArchived {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	p, ok := issues_model.ParsePriority(ctx.FormString("priority"))
	if !ok {
		ctx.JSONError("invalid priority")
		return
	}
	if err := issue_service.ChangePriority(ctx, issue, ctx.Doer, p); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{
		"ok":             true,
		"priority":       issue.Priority,
		"priority_label": issues_model.PriorityName(issue.Priority),
	})
}

func QuickCreateIssue(ctx *context.Context) {
	if !ctx.IsSigned || ctx.Repo.Repository.IsArchived || !ctx.Repo.Permission.CanRead(unit.TypeIssues) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	title := strings.TrimSpace(ctx.FormString("title"))
	if title == "" {
		ctx.JSONError("title is required")
		return
	}
	issue := &issues_model.Issue{
		RepoID:   ctx.Repo.Repository.ID,
		Repo:     ctx.Repo.Repository,
		Title:    title,
		Content:  strings.TrimSpace(ctx.FormString("body")),
		PosterID: ctx.Doer.ID,
		Poster:   ctx.Doer,
	}

	var labelIDs []int64
	var assigneeIDs []int64
	var projectIDs []int64
	canWrite := ctx.Repo.Permission.CanWrite(unit.TypeIssues)

	if canWrite {
		if rawPriority := ctx.FormString("priority"); rawPriority != "" {
			if p, ok := issues_model.ParsePriority(rawPriority); ok {
				issue.Priority = p
			}
		}
		if due := strings.TrimSpace(ctx.FormString("due_date")); due != "" {
			if t, err := time.Parse("2006-01-02", due); err == nil {
				issue.DeadlineUnix = timeutil.TimeStamp(t.Add(24*time.Hour - time.Second).Unix())
			}
		}
		if rawLabels := strings.TrimSpace(ctx.FormString("labels")); rawLabels != "" {
			var names []string
			for n := range strings.SplitSeq(rawLabels, ",") {
				if trimmed := strings.TrimSpace(n); trimmed != "" {
					names = append(names, trimmed)
				}
			}
			if len(names) > 0 {
				if ids, err := issues_model.GetLabelIDsInRepoByNames(ctx, ctx.Repo.Repository.ID, names); err == nil {
					labelIDs = ids
				}
			}
		}
		if rawAssignees := strings.TrimSpace(ctx.FormString("assignees")); rawAssignees != "" {
			var names []string
			for n := range strings.SplitSeq(rawAssignees, ",") {
				if trimmed := strings.TrimSpace(n); trimmed != "" {
					names = append(names, trimmed)
				}
			}
			if users, err := user_model.GetRealDoerUsersByNames(ctx, names); err == nil {
				for _, u := range users {
					if ok, err := access_model.CanBeAssigned(ctx, u, ctx.Repo.Repository); err == nil && ok {
						assigneeIDs = append(assigneeIDs, u.ID)
					}
				}
			}
		}
		if pid := ctx.FormInt64("project_id"); pid > 0 {
			projectIDs = []int64{pid}
		}
	}

	if err := issue_service.NewIssue(ctx, ctx.Repo.Repository, ctx.Repo.Permission, issue, labelIDs, nil, assigneeIDs, projectIDs); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	if canWrite {
		if colID := ctx.FormInt64("column_id"); colID > 0 {
			if col, err := project_model.GetColumn(ctx, colID); err == nil && col != nil {
				_, _ = db.GetEngine(ctx).Where("project_id = ? AND issue_id = ?", col.ProjectID, issue.ID).Cols("project_board_id").Update(&project_model.ProjectIssue{ProjectColumnID: col.ID})
			}
		}
		if parentIdx := ctx.FormInt64("parent_index"); parentIdx > 0 {
			if parent, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, parentIdx); err == nil {
				_ = issue_service.AddSubIssue(ctx, parent, issue, ctx.Doer)
			}
		}
		issueType := ctx.FormString("issue_type")
		recurRule := ctx.FormString("recur_rule")
		startRaw := strings.TrimSpace(ctx.FormString("start_date"))
		if issueType != "" || recurRule != "" || startRaw != "" {
			meta := &issues_model.IssueTaskMeta{IssueID: issue.ID, IssueType: issueType, RecurRule: recurRule}
			if startRaw != "" {
				if t, err := time.Parse("2006-01-02", startRaw); err == nil {
					meta.StartUnix = timeutil.TimeStamp(t.Unix())
				}
			}
			_ = issues_model.UpsertIssueTaskMeta(ctx, meta)
		}
	}

	ctx.JSON(http.StatusCreated, map[string]any{
		"ok":             true,
		"id":             issue.ID,
		"index":          issue.Index,
		"title":          issue.Title,
		"url":            issue.Link(),
		"priority":       issue.Priority,
		"priority_label": issues_model.PriorityName(issue.Priority),
	})
}

func AddSubIssueWeb(ctx *context.Context) {
	parent := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) || ctx.Repo.Repository.IsArchived {
		ctx.HTTPError(http.StatusForbidden)
		return
	}

	var child *issues_model.Issue
	var err error
	subIdx := ctx.FormInt64("sub_index")
	title := strings.TrimSpace(ctx.FormString("title"))
	if subIdx == 0 && strings.HasPrefix(title, "#") {
		if parsed, parseErr := strconv.ParseInt(strings.TrimPrefix(title, "#"), 10, 64); parseErr == nil && parsed > 0 {
			subIdx = parsed
		}
	}
	if subIdx > 0 {
		child, err = issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, subIdx)
		if err != nil {
			ctx.Flash.Error(ctx.Tr("repo.issues.sub_issue_not_found"))
			ctx.Redirect(parent.Link())
			return
		}
	} else if title != "" {
		child = &issues_model.Issue{
			RepoID:   ctx.Repo.Repository.ID,
			Repo:     ctx.Repo.Repository,
			Title:    title,
			PosterID: ctx.Doer.ID,
			Poster:   ctx.Doer,
		}
		if rawPriority := ctx.FormString("priority"); rawPriority != "" {
			if p, ok := issues_model.ParsePriority(rawPriority); ok {
				child.Priority = p
			}
		}
		if err = issue_service.NewIssue(ctx, ctx.Repo.Repository, ctx.Repo.Permission, child, nil, nil, nil, nil); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
	} else {
		ctx.Flash.Error(ctx.Tr("repo.issues.sub_issue_required"))
		ctx.Redirect(parent.Link())
		return
	}

	if err := issue_service.AddSubIssue(ctx, parent, child, ctx.Doer); err != nil {
		ctx.Flash.Error(err.Error())
	}
	ctx.Redirect(parent.Link())
}

func RemoveSubIssueWeb(ctx *context.Context) {
	parent := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) || ctx.Repo.Repository.IsArchived {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	child, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("sub_index"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if err := issue_service.RemoveSubIssue(ctx, parent, child); err != nil {
		ctx.Flash.Error(err.Error())
	}
	ctx.Redirect(parent.Link())
}

func PeekIssue(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if err := issue.LoadAttributes(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	rctx := renderhelper.NewRenderContextRepoComment(ctx, ctx.Repo.Repository)
	rendered, _ := markdown.RenderString(rctx, issue.Content)

	parent, subIssues, err := issue_service.SubIssuesVisibleTo(ctx, issue, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	subRefs := make([]any, 0, len(subIssues))
	completed := 0
	for _, s := range subIssues {
		if s.IsClosed {
			completed++
		}
		subRefs = append(subRefs, convert.ToIssueRef(ctx, s))
	}

	assignees := make([]string, 0, len(issue.Assignees))
	for _, a := range issue.Assignees {
		assignees = append(assignees, a.Name)
	}
	labels := make([]map[string]string, 0, len(issue.Labels))
	for _, l := range issue.Labels {
		labels = append(labels, map[string]string{"name": l.Name, "color": l.Color})
	}
	due := ""
	if issue.DeadlineUnix != 0 {
		due = issue.DeadlineUnix.AsTime().Format("2006-01-02")
	}
	agent, _ := issue.AgentIdentity(ctx)
	ctx.JSON(http.StatusOK, map[string]any{
		"index":          issue.Index,
		"title":          issue.Title,
		"state":          string(issue.State()),
		"is_pull":        issue.IsPull,
		"priority":       issue.Priority,
		"priority_label": issues_model.PriorityName(issue.Priority),
		"body_html":      string(rendered),
		"assignees":      assignees,
		"labels":         labels,
		"due_date":       due,
		"url":            issue.Link(),
		"agent":          agent,
		"can_write":      ctx.IsSigned && ctx.Repo.Permission.CanWriteIssuesOrPulls(issue.IsPull) && !ctx.Repo.Repository.IsArchived,
		"parent":         convert.ToIssueRef(ctx, parent),
		"sub_issues":     subRefs,
		"sub_completed":  completed,
	})
}

func CreateSavedViewWeb(ctx *context.Context) {
	if !ctx.IsSigned {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	isShared := ctx.FormBool("is_shared") && ctx.Repo.Permission.CanWrite(unit.TypeIssues)
	view := &issues_model.SavedView{
		RepoID:   ctx.Repo.Repository.ID,
		UserID:   ctx.Doer.ID,
		Name:     ctx.FormString("name"),
		Query:    ctx.FormString("query"),
		SortType: ctx.FormString("sort_type"),
		ViewType: ctx.FormString("view_type"),
		IsShared: isShared,
	}
	if err := issues_model.CreateSavedView(ctx, view); err != nil {
		ctx.Flash.Error(err.Error())
	}
	redirect := ctx.Repo.RepoLink + "/issues"
	if view.Query != "" {
		redirect += "?" + view.Query
	}
	ctx.Redirect(redirect)
}

func UpdateIssueTaskMeta(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if issue.IsPull || !ctx.Repo.Permission.CanWrite(unit.TypeIssues) || ctx.Repo.Repository.IsArchived {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	meta, err := issues_model.GetIssueTaskMeta(ctx, issue.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if _, has := ctx.Req.PostForm["issue_type"]; has {
		meta.IssueType = ctx.FormString("issue_type")
	}
	if _, has := ctx.Req.PostForm["recur_rule"]; has {
		meta.RecurRule = ctx.FormString("recur_rule")
	}
	if _, has := ctx.Req.PostForm["start_date"]; has {
		raw := strings.TrimSpace(ctx.FormString("start_date"))
		if raw == "" {
			meta.StartUnix = 0
		} else if t, parseErr := time.Parse("2006-01-02", raw); parseErr == nil {
			meta.StartUnix = timeutil.TimeStamp(t.Unix())
		}
	}
	if err := issues_model.UpsertIssueTaskMeta(ctx, meta); err != nil {
		ctx.JSONError(err.Error())
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{
		"ok":         true,
		"issue_type": meta.IssueType,
		"recur_rule": meta.RecurRule,
	})
}

func RolloverMilestoneWeb(ctx *context.Context) {
	if !ctx.Repo.Permission.CanWrite(unit.TypeIssues) || ctx.Repo.Repository.IsArchived {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	source, err := issues_model.GetMilestoneByRepoID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	target, moved, err := issue_service.RolloverMilestone(ctx, ctx.Repo.Repository, source, ctx.Doer, ctx.FormInt64("target_milestone_id"))
	if err != nil {
		ctx.Flash.Error(err.Error())
		ctx.Redirect(ctx.Repo.RepoLink + "/milestones")
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.milestones.rollover_success", moved, target.Name))
	ctx.Redirect(ctx.Repo.RepoLink + "/milestones")
}

func DeleteSavedViewWeb(ctx *context.Context) {
	if !ctx.IsSigned {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	v, err := issues_model.GetSavedViewByID(ctx, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if v.RepoID != ctx.Repo.Repository.ID || (v.UserID != ctx.Doer.ID && !ctx.Repo.Permission.CanWrite(unit.TypeIssues)) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	if err := issues_model.DeleteSavedView(ctx, v.ID); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(ctx.Repo.RepoLink + "/issues")
}

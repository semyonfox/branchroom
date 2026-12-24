// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	gitea_context "gitea.dev/services/context"
	issue_service "gitea.dev/services/issue"
)

type issueTableEdit struct {
	Column string `json:"column"`
	Value  string `json:"value"`
	Rows   []struct {
		Index    int64  `json:"index"`
		Expected string `json:"expected"`
	} `json:"rows"`
}

type issueTableEditResult struct {
	Index    int64             `json:"index"`
	Conflict bool              `json:"conflict,omitempty"`
	Error    string            `json:"error,omitempty"`
	Cells    map[string]string `json:"cells,omitempty"`
}

// EditIssueTable sets one column on one or more issues. Each row carries the value its editor saw,
// and a row whose value changed meanwhile is left alone and reported as a conflict.
func EditIssueTable(ctx *gitea_context.Context) {
	if !ctx.IsSigned || !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	var edit issueTableEdit
	if err := json.NewDecoder(ctx.Req.Body).Decode(&edit); err != nil || len(edit.Rows) == 0 || len(edit.Rows) > issueTablePageSize {
		ctx.JSONError("invalid table edit")
		return
	}
	fields, err := issues_model.GetIssueFields(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	var field *issues_model.IssueField
	if idText, ok := strings.CutPrefix(edit.Column, "field."); ok {
		if field = issues_model.FindIssueField(fields, idText); field == nil || strconv.FormatInt(field.ID, 10) != idText {
			ctx.JSONError("unknown column")
			return
		}
	} else if !isIssueTableBaseColumn(edit.Column) {
		ctx.JSONError("unknown column")
		return
	}

	results := make([]issueTableEditResult, 0, len(edit.Rows))
	for _, row := range edit.Rows {
		res := issueTableEditResult{Index: row.Index}
		issue, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, row.Index)
		if err != nil || issue.IsPull {
			res.Error = ctx.Locale.TrString("repo.issues.table.not_found")
			results = append(results, res)
			continue
		}
		issue.Repo = ctx.Repo.Repository
		if field != nil {
			err = issue_service.SetIssueFields(ctx, issue, ctx.Doer, []issue_service.FieldInput{{Field: field, Value: edit.Value, Expected: &row.Expected}})
		} else {
			err = globallock.LockAndDo(ctx, issue_service.EditLockKey(issue.ID), func(lockCtx context.Context) error {
				// read again, the copy from before the lock may miss an edit that just finished
				issue, err := issues_model.GetIssueByIndex(lockCtx, ctx.Repo.Repository.ID, row.Index)
				if err != nil {
					return err
				}
				issue.Repo = ctx.Repo.Repository
				return applyIssueTableEdit(lockCtx, ctx.Doer, issue, fields, edit.Column, row.Expected, edit.Value)
			})
		}
		if err != nil {
			if errors.Is(err, issue_service.ErrEditConflict) {
				res.Conflict = true
			} else if msg, _ := util.ErrorUnwrapForUser(err, ctx.Locale); msg != "" {
				res.Error = msg
			} else if issues_model.IsErrDependenciesLeft(err) {
				res.Error = ctx.Locale.TrString("repo.issues.dependency.issue_close_blocked")
			} else {
				ctx.ServerErrorAuto(err)
				return
			}
		}
		if cells, err := currentIssueTableCells(ctx, row.Index, fields); err == nil {
			res.Cells = cells
		}
		results = append(results, res)
	}
	ctx.JSON(http.StatusOK, map[string]any{"results": results})
}

func isIssueTableBaseColumn(col string) bool {
	return slices.Contains(issueTableBaseColumns, col)
}

func currentIssueTableCells(ctx *gitea_context.Context, index int64, fields []*issues_model.IssueField) (map[string]string, error) {
	issue, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, index)
	if err != nil {
		return nil, err
	}
	if err := issue.LoadAttributes(ctx); err != nil {
		return nil, err
	}
	values, err := issues_model.GetIssueFieldValues(ctx, []int64{issue.ID})
	if err != nil {
		return nil, err
	}
	return issueTableCells(issue, fields, values[issue.ID]), nil
}

func applyIssueTableEdit(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, fields []*issues_model.IssueField, column, expected, value string) error {
	if err := issue.LoadAttributes(ctx); err != nil {
		return err
	}
	values, err := issues_model.GetIssueFieldValues(ctx, []int64{issue.ID})
	if err != nil {
		return err
	}
	if current := issueTableCells(issue, fields, values[issue.ID])[column]; current != expected {
		return &issue_service.EditConflictError{Name: column, Current: current}
	}
	value = strings.TrimSpace(value)
	switch column {
	case "title":
		if value == "" || len(value) > 255 {
			return util.NewInvalidArgumentErrorf("title must be 1 to 255 characters")
		}
		return issue_service.ChangeTitle(ctx, issue, doer, value)
	case "state":
		switch value {
		case "closed":
			if !issue.IsClosed {
				return issue_service.CloseIssue(ctx, issue, doer, "")
			}
		case "open":
			if issue.IsClosed {
				return issue_service.ReopenIssue(ctx, issue, doer, "")
			}
		default:
			return util.NewInvalidArgumentErrorf("state must be open or closed")
		}
		return nil
	case "assignees":
		var names []string
		for n := range strings.SplitSeq(value, ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		err := issue_service.UpdateAssignees(ctx, issue, "", names, doer)
		if user_model.IsErrUserNotExist(err) {
			return util.NewInvalidArgumentErrorf("unknown assignee")
		}
		return err
	case "priority":
		p, ok := issues_model.ParsePriority(value)
		if !ok {
			return util.NewInvalidArgumentErrorf("invalid priority")
		}
		return issue_service.ChangePriority(ctx, issue, doer, p)
	case "labels":
		var ids []int64
		for part := range strings.SplitSeq(value, ",") {
			if part = strings.TrimSpace(part); part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil {
				return util.NewInvalidArgumentErrorf("invalid label")
			}
			ids = append(ids, id)
		}
		labels, err := issues_model.GetLabelsByIDs(ctx, ids)
		if err != nil {
			return err
		}
		if len(labels) != len(ids) {
			return util.NewInvalidArgumentErrorf("invalid label")
		}
		for _, l := range labels {
			if l.RepoID != issue.RepoID && (l.OrgID == 0 || l.OrgID != issue.Repo.OwnerID) {
				return util.NewInvalidArgumentErrorf("invalid label")
			}
		}
		return issue_service.ReplaceLabels(ctx, issue, doer, labels)
	case "milestone":
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id < 0 {
			return util.NewInvalidArgumentErrorf("invalid milestone")
		}
		if id > 0 {
			if _, err := issues_model.GetMilestoneByRepoID(ctx, issue.RepoID, id); err != nil {
				return util.NewInvalidArgumentErrorf("invalid milestone")
			}
		}
		old := issue.MilestoneID
		if old == id {
			return nil
		}
		issue.MilestoneID = id
		return issue_service.ChangeMilestoneAssign(ctx, issue, doer, old)
	}
	return util.NewInvalidArgumentErrorf("unknown column")
}

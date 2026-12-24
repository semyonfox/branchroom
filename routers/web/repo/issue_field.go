// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"strings"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	issue_service "gitea.dev/services/issue"
)

const tplIssueFields templates.TplName = "repo/issue/fields"

type issueFieldRow struct {
	Field      *issues_model.IssueField
	ValueCount int64
	Options    string
}

func canEditIssueFields(ctx *context.Context) bool {
	return ctx.IsSigned && ctx.Repo.Permission.IsAdmin() && !ctx.Repo.Repository.IsArchived
}

// IssueFields shows the repository's custom fields
func IssueFields(ctx *context.Context) {
	fields, err := issues_model.GetIssueFields(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	rows := make([]issueFieldRow, 0, len(fields))
	for _, f := range fields {
		count, err := issues_model.CountIssueFieldValues(ctx, f.ID)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		names := make([]string, 0, len(f.Options))
		for _, o := range f.Options {
			names = append(names, o.Name)
		}
		rows = append(rows, issueFieldRow{Field: f, ValueCount: count, Options: strings.Join(names, "\n")})
	}
	ctx.Data["Title"] = ctx.Tr("repo.issues.fields")
	ctx.Data["PageIsIssueFields"] = true
	ctx.Data["IssueFieldRows"] = rows
	ctx.Data["IssueFieldKinds"] = issues_model.IssueFieldKinds
	ctx.Data["CanEditIssueFields"] = canEditIssueFields(ctx)
	ctx.HTML(http.StatusOK, tplIssueFields)
}

func splitOptionLines(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' })
}

// IssueFieldsPost creates a field, or renames one and replaces its options
func IssueFieldsPost(ctx *context.Context) {
	if !canEditIssueFields(ctx) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	link := ctx.Repo.RepoLink + "/issues/fields"
	options := splitOptionLines(ctx.FormString("options"))
	var err error
	if id := ctx.FormInt64("id"); id > 0 {
		var field *issues_model.IssueField
		if field, err = issues_model.GetIssueField(ctx, ctx.Repo.Repository.ID, id); err == nil {
			err = issues_model.UpdateIssueField(ctx, field, ctx.FormString("name"), options)
		}
	} else {
		_, err = issues_model.CreateIssueField(ctx, ctx.Repo.Repository.ID, ctx.FormString("name"), issues_model.IssueFieldKind(ctx.FormString("kind")), options)
	}
	if err != nil {
		ctx.Flash.Error(err.Error())
	} else {
		ctx.Flash.Success(ctx.Tr("repo.issues.fields.saved"))
	}
	ctx.Redirect(link)
}

func DeleteIssueFieldWeb(ctx *context.Context) {
	if !canEditIssueFields(ctx) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	field, err := issues_model.GetIssueField(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if err := issues_model.DeleteIssueField(ctx, field); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.issues.fields.deleted", field.Name))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/issues/fields")
}

// UpdateIssueFieldWeb sets one field from the issue sidebar. expected guards against overwriting someone else's change.
func UpdateIssueFieldWeb(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if issue.IsPull || !ctx.Repo.Permission.CanWrite(unit.TypeIssues) {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	field, err := issues_model.GetIssueField(ctx, ctx.Repo.Repository.ID, ctx.FormInt64("field"))
	if err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	in := issue_service.FieldInput{Field: field, Value: ctx.FormString("value")}
	if ctx.Req.PostForm.Has("expected") {
		in.Expected = new(ctx.FormString("expected"))
	}
	if err := issue_service.SetIssueFields(ctx, issue, ctx.Doer, []issue_service.FieldInput{in}); err != nil {
		if conflict, ok := errors.AsType[*issue_service.EditConflictError](err); ok {
			ctx.JSON(http.StatusConflict, map[string]any{"errorMessage": ctx.Tr("repo.issues.fields.conflict", conflict.Name), "current": conflict.Current})
			return
		}
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.JSONOK()
}

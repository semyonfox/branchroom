// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	issues_model "gitea.dev/models/issues"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/context"
	issue_service "gitea.dev/services/issue"
)

func editIssueQuestion(ctx *context.APIContext, issue *issues_model.Issue, form *api.EditIssueOption, canWrite bool) bool {
	if form.IsQuestion != nil {
		if !canWrite {
			ctx.APIError(http.StatusForbidden, "only people who can edit issues can do this")
			return false
		}
		if err := issue_service.SetIsQuestion(ctx, issue, *form.IsQuestion); err != nil {
			ctx.APIErrorAuto(err)
			return false
		}
	}
	if form.AnswerCommentID == nil {
		return true
	}
	if err := issue.LoadQuestion(ctx); err != nil {
		ctx.APIErrorAuto(err)
		return false
	}
	if issue.Question == nil {
		ctx.APIError(http.StatusUnprocessableEntity, "this issue is not a question")
		return false
	}
	if !issue_service.CanMarkAnswer(ctx.Doer, ctx.Repo.Permission, issue) {
		ctx.APIError(http.StatusForbidden, "only the asker and people who can edit issues can do this")
		return false
	}
	if err := issue_service.SetAnswer(ctx, ctx.Doer, issue, *form.AnswerCommentID); err != nil {
		ctx.APIErrorAuto(err)
		return false
	}
	return true
}

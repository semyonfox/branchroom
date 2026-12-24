// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	issue_indexer "gitea.dev/modules/indexer/issues"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/context/upload"
	issue_service "gitea.dev/services/issue"
)

const tplQuestions templates.TplName = "repo/issue/questions"

// Questions lists the questions of a repository
func Questions(ctx *context.Context) {
	if ctx.Data["ShowQuestionsTab"] != true {
		ctx.NotFound()
		return
	}
	opts := &issues_model.IssuesOptions{
		RepoIDs:    []int64{ctx.Repo.Repository.ID},
		IsPull:     optional.Some(false),
		IsQuestion: optional.Some(true),
	}
	keyword := ctx.FormTrim("q")
	hasMatches := true
	if keyword != "" {
		ids, _, err := issue_indexer.SearchIssues(ctx, issue_indexer.ToSearchOptions(keyword, &issues_model.IssuesOptions{RepoIDs: opts.RepoIDs, IsPull: opts.IsPull}))
		if err != nil {
			if issue_indexer.IsAvailable(ctx) {
				ctx.ServerErrorAuto(err)
				return
			}
			ctx.Data["IssueIndexerUnavailable"] = true
		}
		opts.IssueIDs, hasMatches = ids, len(ids) > 0
	}

	state := ctx.FormString("state")
	switch state {
	case "unanswered":
		opts.IsClosed, opts.IsAnswered = optional.Some(false), optional.Some(false)
	case "answered":
		opts.IsAnswered = optional.Some(true)
	default:
		state = "all"
	}

	opts.SortType = "recentupdate"
	opts.Paginator = &db.ListOptions{Page: max(ctx.FormInt("page"), 1), PageSize: setting.UI.IssuePagingNum}
	var questions issues_model.IssueList
	var total int64
	if hasMatches {
		ids, count, err := issues_model.IssueIDs(ctx, opts)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if questions, err = issues_model.GetIssuesByIDs(ctx, ids, true); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if err := questions.LoadAttributes(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		total = count
	}

	ctx.Data["Title"] = ctx.Tr("repo.questions")
	ctx.Data["PageIsQuestions"] = true
	ctx.Data["Questions"] = questions
	ctx.Data["Keyword"] = keyword
	ctx.Data["State"] = state
	ctx.Data["CanAskQuestion"] = !ctx.Repo.Repository.IsArchived && canAskQuestion(ctx)
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(total).PerPageLimit(setting.UI.IssuePagingNum).CurPage(opts.Paginator.Page).Build()
	ctx.HTML(http.StatusOK, tplQuestions)
}

func canAskQuestion(ctx *context.Context) bool {
	if !issue_service.QuestionsEnabled(ctx, ctx.Repo.Repository) {
		return false
	}
	restriction := ctx.Repo.Repository.MustGetUnit(ctx, unit.TypeIssues).IssuesConfig().CreationRestriction
	return issue_service.CheckCreationRestriction(ctx.Repo.Permission, unit.TypeIssues, restriction) == nil
}

// NewQuestionContext makes the new issue handlers ask a question instead
func NewQuestionContext(ctx *context.Context) {
	if !canAskQuestion(ctx) {
		ctx.NotFound()
		return
	}
	ctx.Data["PageIsQuestions"] = true
	ctx.Data["IsNewQuestion"] = true
}

func showNewQuestion(ctx *context.Context, status int) {
	ctx.Data["Title"] = ctx.Tr("repo.questions.ask")
	ctx.Data["TitleQuery"] = ctx.FormString("title")
	ctx.Data["BodyQuery"] = ctx.FormString("body")
	ctx.Data["IsProjectsEnabled"] = ctx.Repo.Permission.CanRead(unit.TypeProjects)
	ctx.Data["HasIssuesOrPullsWritePermission"] = ctx.Repo.Permission.CanWrite(unit.TypeIssues)
	ctx.Data["IsIssuePoster"] = true
	upload.AddUploadContext(ctx, "comment")
	retrieveRepoIssueMetaDataWithPrefill(ctx, ctx.Repo.Repository, false)
	if ctx.Written() {
		return
	}
	ctx.HTML(status, tplIssueNew)
}

func prepareIssueViewQuestion(ctx *context.Context, issue *issues_model.Issue) {
	if issue.IsPull {
		return
	}
	if err := issue.LoadQuestion(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	canChange := !ctx.Repo.Repository.IsArchived
	ctx.Data["CanConvertQuestion"] = canChange && ctx.Repo.Permission.CanWrite(unit.TypeIssues) &&
		(issue.Question != nil || issue_service.QuestionsEnabled(ctx, ctx.Repo.Repository))
	if issue.Question == nil {
		return
	}
	ctx.Data["PageIsQuestions"] = true
	ctx.Data["CanMarkAnswer"] = canChange && ctx.IsSigned && issue_service.CanMarkAnswer(ctx.Doer, ctx.Repo.Permission, issue)
	if !issue.Question.IsAnswered() {
		return
	}
	for _, comment := range issue.Comments {
		if comment.ID == issue.Question.AnswerCommentID {
			ctx.Data["AnswerComment"] = comment
			break
		}
	}
	_, answeredBy, err := user_model.GetPossibleUserByID(ctx, issue.Question.AnsweredByID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["AnsweredBy"] = answeredBy
}

// ConvertQuestion turns an issue into a question or a question into an issue
func ConvertQuestion(ctx *context.Context) {
	issue := GetActionIssue(ctx, perm.AccessModeWrite)
	if ctx.Written() {
		return
	}
	if err := issue_service.SetIsQuestion(ctx, issue, ctx.FormBool("is_question")); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.JSONRedirect(issue.Link())
}

// MarkAnswer marks a comment as the answer, or clears the mark without a comment
func MarkAnswer(ctx *context.Context) {
	issue := GetActionIssue(ctx)
	if ctx.Written() {
		return
	}
	if err := issue.LoadQuestion(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if !issue_service.CanMarkAnswer(ctx.Doer, ctx.Repo.Permission, issue) {
		ctx.JSONErrorNotFound()
		return
	}
	if err := issue_service.SetAnswer(ctx, ctx.Doer, issue, ctx.FormInt64("comment_id")); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.JSONRedirect(issue.Link())
}

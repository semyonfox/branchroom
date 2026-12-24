// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"errors"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
)

var errQuestionsDisabled = util.ErrorWrapTranslatable(util.ErrUnprocessableContent, "repo.questions.disabled")

// QuestionsEnabled tells whether new questions can be asked. Existing ones stay usable when it is off.
func QuestionsEnabled(ctx context.Context, repo *repo_model.Repository) bool {
	issuesUnit, err := repo.GetUnit(ctx, unit.TypeIssues)
	return err == nil && issuesUnit.IssuesConfig().EnableQuestions
}

// CanMarkAnswer allows the asker and writers
func CanMarkAnswer(doer *user_model.User, doerPerm access_model.Permission, issue *issues_model.Issue) bool {
	return issue.Question != nil && CanSelfChangeOrAccessContent(doer, doerPerm, issue, issue.PosterID, perm.AccessModeWrite)
}

// SetIsQuestion turns an issue into a question or a question into ordinary work, the caller checks for write access
func SetIsQuestion(ctx context.Context, issue *issues_model.Issue, isQuestion bool) error {
	if err := issue.LoadQuestion(ctx); err != nil {
		return err
	}
	if (issue.Question != nil) == isQuestion {
		return nil
	}
	if issue.IsPull {
		return util.ErrorWrapTranslatable(util.ErrUnprocessableContent, "repo.questions.not_for_pulls")
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return err
	}
	if isQuestion && !QuestionsEnabled(ctx, issue.Repo) {
		return errQuestionsDisabled
	}
	return issues_model.SetIssueIsQuestion(ctx, issue, isQuestion)
}

// SetAnswer marks a comment as the answer to a question, 0 clears the mark. The caller checks CanMarkAnswer.
func SetAnswer(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, commentID int64) error {
	if err := issue.LoadRepo(ctx); err != nil {
		return err
	}
	if user_model.IsUserBlockedBy(ctx, doer, issue.PosterID, issue.Repo.OwnerID) && !access_model.IsUserRepoAdmin(ctx, issue.Repo, doer) {
		return user_model.ErrBlockedUser
	}
	if commentID != 0 {
		comment, err := issues_model.GetCommentByID(ctx, commentID)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
		if err != nil || comment.IssueID != issue.ID || comment.Type != issues_model.CommentTypeComment {
			return util.ErrorWrapTranslatable(util.ErrUnprocessableContent, "repo.questions.not_a_comment")
		}
	}
	return issues_model.SetQuestionAnswer(ctx, issue, doer.ID, commentID)
}

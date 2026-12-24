// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Question marks an issue as a question
type Question struct {
	IssueID         int64              `xorm:"pk"`
	RepoID          int64              `xorm:"INDEX NOT NULL"`
	AsIssue         bool               `xorm:"NOT NULL DEFAULT false"` // turned into ordinary work, the row stays so turning it back keeps the answer
	AnswerCommentID int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	AnsweredByID    int64              `xorm:"NOT NULL DEFAULT 0"`
	AnsweredUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix     timeutil.TimeStamp `xorm:"created"`
}

func (Question) TableName() string { return "branchroom_question" }

func init() {
	db.RegisterModel(new(Question))
}

// IsAnswered tells whether a comment is marked as the answer
func (q *Question) IsAnswered() bool {
	return q != nil && q.AnswerCommentID > 0
}

// LoadQuestion sets issue.Question, which stays nil for ordinary issues
func (issue *Issue) LoadQuestion(ctx context.Context) error {
	if issue.isQuestionLoaded {
		return nil
	}
	return IssueList{issue}.LoadQuestions(ctx)
}

// LoadQuestions sets Question on every issue that is one
func (issues IssueList) LoadQuestions(ctx context.Context) error {
	questions := make(map[int64]*Question)
	if err := db.QueryAndProcessByChunk(issues.getIssueIDs(), func(chunk []int64) (out []*Question, err error) {
		return out, db.GetEngine(ctx).In("issue_id", chunk).Where("as_issue = ?", false).Find(&out)
	}, func(q *Question) error {
		questions[q.IssueID] = q
		return nil
	}); err != nil {
		return fmt.Errorf("IssueList.LoadQuestions: %w", err)
	}
	for _, issue := range issues {
		issue.isQuestionLoaded, issue.Question = true, questions[issue.ID]
	}
	return nil
}

// SetIssueIsQuestion turns an issue into a question or back
func SetIssueIsQuestion(ctx context.Context, issue *Issue, isQuestion bool) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		has, err := db.GetEngine(ctx).Where("issue_id = ?", issue.ID).Exist(new(Question))
		if err != nil {
			return err
		}
		switch {
		case has:
			_, err = db.GetEngine(ctx).ID(issue.ID).Cols("as_issue").Update(&Question{AsIssue: !isQuestion})
		case isQuestion:
			err = db.Insert(ctx, &Question{IssueID: issue.ID, RepoID: issue.RepoID})
		}
		if err != nil {
			return err
		}
		issue.isQuestionLoaded = false
		return issue.LoadQuestion(ctx)
	})
}

// SetQuestionAnswer marks a comment as the answer, 0 clears the mark
func SetQuestionAnswer(ctx context.Context, issue *Issue, doerID, commentID int64) error {
	q := &Question{AnswerCommentID: commentID}
	if commentID > 0 {
		q.AnsweredByID, q.AnsweredUnix = doerID, timeutil.TimeStampNow()
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).ID(issue.ID).Cols("answer_comment_id", "answered_by_id", "answered_unix").Update(q); err != nil {
			return err
		}
		if err := UpdateIssueCols(ctx, issue, "updated_unix"); err != nil {
			return err
		}
		issue.isQuestionLoaded = false
		return issue.LoadQuestion(ctx)
	})
}

func clearDeletedAnswer(ctx context.Context, commentID int64) error {
	_, err := db.GetEngine(ctx).Where("answer_comment_id = ?", commentID).
		Cols("answer_comment_id", "answered_by_id", "answered_unix").Update(new(Question))
	return err
}

// QuestionStats counts the questions of a repository
type QuestionStats struct {
	Total      int64
	Open       int64
	Answered   int64
	Unanswered int64 // open ones without an answer
}

// GetQuestionStats counts the questions of a repository
func GetQuestionStats(ctx context.Context, repoID int64) (*QuestionStats, error) {
	const answered = "CASE WHEN branchroom_question.answer_comment_id > 0 THEN 1 ELSE 0 END"
	var rows []struct {
		IsClosed bool
		Answered int
		Num      int64
	}
	if err := db.GetEngine(ctx).Table("branchroom_question").
		Join("INNER", "issue", "issue.id = branchroom_question.issue_id").
		Where("branchroom_question.repo_id = ? AND branchroom_question.as_issue = ?", repoID, false).
		Select("issue.is_closed AS is_closed, " + answered + " AS answered, COUNT(*) AS num").
		GroupBy("issue.is_closed, " + answered).
		Find(&rows); err != nil {
		return nil, fmt.Errorf("GetQuestionStats: %w", err)
	}
	stats := &QuestionStats{}
	for _, row := range rows {
		stats.Total += row.Num
		if row.Answered != 0 {
			stats.Answered += row.Num
		}
		if !row.IsClosed {
			stats.Open += row.Num
			if row.Answered == 0 {
				stats.Unanswered += row.Num
			}
		}
	}
	return stats, nil
}

// HasQuestions tells whether any repository has a question
func HasQuestions(ctx context.Context) (bool, error) {
	return db.GetEngine(ctx).Where("as_issue = ?", false).Exist(new(Question))
}

func applyQuestionConditions(sess db.Session, opts *IssuesOptions) {
	if opts.IsQuestion.Has() {
		sess.And(questionCond(opts.IsQuestion.Value(), builder.NewCond()))
	}
	if opts.IsAnswered.Has() {
		sess.And(questionCond(opts.IsAnswered.Value(), builder.Gt{"answer_comment_id": 0}))
	}
}

func questionCond(in bool, cond builder.Cond) builder.Cond {
	ids := builder.Select("issue_id").From("branchroom_question").Where(builder.Eq{"as_issue": false}.And(cond))
	if in {
		return builder.In("issue.id", ids)
	}
	return builder.NotIn("issue.id", ids)
}

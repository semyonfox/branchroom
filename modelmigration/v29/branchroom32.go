// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

type questionMigration struct {
	IssueID         int64              `xorm:"pk"`
	RepoID          int64              `xorm:"INDEX NOT NULL"`
	AsIssue         bool               `xorm:"NOT NULL DEFAULT false"`
	AnswerCommentID int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	AnsweredByID    int64              `xorm:"NOT NULL DEFAULT 0"`
	AnsweredUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix     timeutil.TimeStamp `xorm:"created"`
}

func (questionMigration) TableName() string { return "branchroom_question" }

func AddQuestions(_ context.Context, x base.EngineMigration) error {
	return x.Sync(new(questionMigration))
}

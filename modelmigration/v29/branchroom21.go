// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

type branchroomReviewMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	WorkspaceID int64              `xorm:"UNIQUE(workspace_ref) NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	Ref         string             `xorm:"VARCHAR(277) NOT NULL"`
	RefKey      string             `xorm:"CHAR(64) UNIQUE(workspace_ref) NOT NULL"`
	Title       string             `xorm:"VARCHAR(255) NOT NULL"`
	CreatedByID int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (branchroomReviewMigration) TableName() string { return "branchroom_review" }

type branchroomReviewRevisionMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	ReviewID    int64              `xorm:"UNIQUE(review_commit) NOT NULL"`
	CommitSHA   string             `xorm:"VARCHAR(64) UNIQUE(review_commit) NOT NULL"`
	CreatedByID int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (branchroomReviewRevisionMigration) TableName() string { return "branchroom_review_revision" }

type branchroomReviewResponseMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	RevisionID  int64              `xorm:"INDEX NOT NULL"`
	AuthorID    int64              `xorm:"NOT NULL"`
	Verdict     string             `xorm:"VARCHAR(16) NOT NULL"`
	Body        string             `xorm:"TEXT NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (branchroomReviewResponseMigration) TableName() string { return "branchroom_review_response" }

func AddBranchroomReviews(_ context.Context, x base.EngineMigration) error {
	return x.Sync(new(branchroomReviewMigration), new(branchroomReviewRevisionMigration), new(branchroomReviewResponseMigration))
}

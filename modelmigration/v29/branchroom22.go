// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

type branchroomPublicationMigration struct {
	ID               int64              `xorm:"pk autoincr"`
	RevisionID       int64              `xorm:"INDEX NOT NULL"`
	TargetRef        string             `xorm:"VARCHAR(277) NOT NULL"`
	SourceSHA        string             `xorm:"VARCHAR(64) NOT NULL"`
	TargetSHA        string             `xorm:"VARCHAR(64) NOT NULL"`
	CandidateSHA     string             `xorm:"VARCHAR(64) NOT NULL"`
	CreatedUnix      timeutil.TimeStamp `xorm:"NOT NULL"`
	ApproverID       int64              `xorm:"NOT NULL DEFAULT 0"`
	ApprovedUnix     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ApprovingGrantID int64              `xorm:"NOT NULL DEFAULT 0"`
	PublisherID      int64              `xorm:"NOT NULL DEFAULT 0"`
	PublishedUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (branchroomPublicationMigration) TableName() string { return "branchroom_publication" }

func AddBranchroomPublications(_ context.Context, x base.EngineMigration) error {
	return x.Sync(new(branchroomPublicationMigration))
}

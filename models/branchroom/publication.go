// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

type Publication struct {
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

func (Publication) TableName() string { return "branchroom_publication" }

func GetPublication(ctx context.Context, revisionID, publicationID int64) (*Publication, error) {
	publication := new(Publication)
	found, err := db.GetEngine(ctx).Where("revision_id = ? AND id = ?", revisionID, publicationID).Get(publication)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, util.NewNotExistErrorf("Branchroom publication does not exist")
	}
	return publication, nil
}

func ListPublications(ctx context.Context, revisionID int64) ([]*Publication, error) {
	var publications []*Publication
	err := db.GetEngine(ctx).Where("revision_id = ?", revisionID).Desc("id").Find(&publications)
	return publications, err
}

func init() {
	db.RegisterModel(new(Publication))
}

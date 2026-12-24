// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// AreaPublication is one squash commit built from a private pull request.
// It is the only thing that may carry private work onto a public branch, and only as exactly CandidateSHA.
type AreaPublication struct {
	ID            int64              `xorm:"pk autoincr"`
	AreaID        int64              `xorm:"INDEX NOT NULL"`
	PullID        int64              `xorm:"NOT NULL"`
	TargetBranch  string             `xorm:"VARCHAR(255) NOT NULL"`
	TargetSHA     string             `xorm:"VARCHAR(64) NOT NULL"`
	HeadSHA       string             `xorm:"VARCHAR(64) NOT NULL"`
	CandidateSHA  string             `xorm:"INDEX VARCHAR(64) NOT NULL"`
	Message       string             `xorm:"TEXT NOT NULL"`
	CreatedByID   int64              `xorm:"NOT NULL"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created NOT NULL"`
	PublisherID   int64              `xorm:"NOT NULL DEFAULT 0"`
	PublishedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (AreaPublication) TableName() string { return "branchroom_area_publication" }

func init() {
	db.RegisterModel(new(AreaPublication))
}

// GetLatestAreaPublication returns the newest candidate of a private pull request.
func GetLatestAreaPublication(ctx context.Context, areaID, pullID int64) (*AreaPublication, error) {
	publication := new(AreaPublication)
	has, err := db.GetEngine(ctx).Where("area_id = ? AND pull_id = ?", areaID, pullID).Desc("id").Get(publication)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.NewNotExistErrorf("publication does not exist")
	}
	return publication, nil
}

// GetAreaPublicationInFlight returns the publication when publisherID claimed exactly this commit for this branch of repoID, nil otherwise.
func GetAreaPublicationInFlight(ctx context.Context, repoID, publisherID int64, branch, candidateSHA string) (*AreaPublication, error) {
	if publisherID <= 0 {
		return nil, nil //nolint:nilnil // no publisher
	}
	publication := new(AreaPublication)
	has, err := db.GetEngine(ctx).Table("branchroom_area_publication").Select("branchroom_area_publication.*").
		Join("INNER", "branchroom_area", "branchroom_area.id = branchroom_area_publication.area_id").
		Where("branchroom_area.repo_id = ? AND branchroom_area_publication.publisher_id = ? AND branchroom_area_publication.published_unix = 0", repoID, publisherID).
		And("branchroom_area_publication.target_branch = ? AND branchroom_area_publication.candidate_sha = ?", branch, candidateSHA).
		Get(publication)
	if err != nil || !has {
		return nil, err
	}
	return publication, nil
}

// FindClaimedAreaPublications returns what somebody started to publish for repoID and nobody recorded as finished.
func FindClaimedAreaPublications(ctx context.Context, repoID int64) ([]*AreaPublication, error) {
	var publications []*AreaPublication
	err := db.GetEngine(ctx).Table("branchroom_area_publication").Select("branchroom_area_publication.*").
		Join("INNER", "branchroom_area", "branchroom_area.id = branchroom_area_publication.area_id").
		Where("branchroom_area.repo_id = ? AND branchroom_area_publication.publisher_id <> 0 AND branchroom_area_publication.published_unix = 0", repoID).
		Find(&publications)
	return publications, err
}

// SetAreaPublisher claims a candidate for publisherID, or lets go of it with 0.
func SetAreaPublisher(ctx context.Context, publication *AreaPublication, publisherID int64) error {
	publication.PublisherID = publisherID
	_, err := db.GetEngine(ctx).ID(publication.ID).Where("published_unix = 0").Cols("publisher_id").Update(publication)
	return err
}

func FinishAreaPublication(ctx context.Context, publication *AreaPublication) error {
	publication.PublishedUnix = timeutil.TimeStampNow()
	_, err := db.GetEngine(ctx).ID(publication.ID).Where("published_unix = 0").Cols("published_unix").Update(publication)
	return err
}

func ReleasePublicationClaims(ctx context.Context, userID, ghostID int64) error {
	if _, err := db.GetEngine(ctx).Where("publisher_id = ? AND published_unix = 0", userID).
		Cols("publisher_id").Update(new(Publication)); err != nil {
		return err
	}
	// a nonzero publisher tells recovery to check whether the commit already landed
	_, err := db.GetEngine(ctx).Where("publisher_id = ? AND published_unix = 0", userID).
		Cols("publisher_id").Update(&AreaPublication{PublisherID: ghostID})
	return err
}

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

// PublicationPhase is the lifecycle stored on a publication row.
// A stale preview and a candidate that has already landed are service views, not stored phases.
type PublicationPhase string

const (
	PublicationPhaseDraft           PublicationPhase = "draft"
	PublicationPhaseApproved        PublicationPhase = "approved"
	PublicationPhasePublishing      PublicationPhase = "publishing"
	PublicationPhasePublished       PublicationPhase = "published"
	PublicationPhaseLandedElsewhere PublicationPhase = "landed_elsewhere"
)

func (publication *Publication) Phase() PublicationPhase {
	if publication == nil {
		return ""
	}
	if publication.PublishedUnix != 0 {
		if publication.PublisherID == 0 {
			return PublicationPhaseLandedElsewhere
		}
		return PublicationPhasePublished
	}
	if publication.PublisherID != 0 {
		return PublicationPhasePublishing
	}
	if publication.ApprovedUnix != 0 {
		return PublicationPhaseApproved
	}
	return PublicationPhaseDraft
}

// CanTransitionPublication reports whether a stored phase may move directly to another.
// Retrying a push that this publisher already claimed stays in publishing and is not a transition.
func CanTransitionPublication(from, to PublicationPhase) bool {
	switch from {
	case PublicationPhaseDraft:
		return to == PublicationPhaseApproved
	case PublicationPhaseApproved:
		return to == PublicationPhasePublishing || to == PublicationPhaseLandedElsewhere
	case PublicationPhasePublishing:
		return to == PublicationPhasePublished || to == PublicationPhaseLandedElsewhere
	default:
		return false
	}
}

// ClaimPublicationPush moves an approved publication to publishing for publisherID.
// The publisher who already claimed it may retry. Another publisher may not.
func ClaimPublicationPush(ctx context.Context, publicationID, publisherID int64) (bool, error) {
	if publicationID <= 0 || publisherID <= 0 {
		return false, util.NewInvalidArgumentErrorf("invalid Cearta publication push")
	}
	affected, err := db.GetEngine(ctx).ID(publicationID).
		Where("published_unix = 0 AND approved_unix > 0 AND publisher_id = 0").
		Cols("publisher_id").
		Update(&Publication{PublisherID: publisherID})
	if err != nil || affected == 1 {
		return affected == 1, err
	}
	return db.GetEngine(ctx).
		Where("id = ? AND published_unix = 0 AND approved_unix > 0 AND publisher_id = ?", publicationID, publisherID).
		Exist(new(Publication))
}

// FinishPublication records published or landed elsewhere only when the row was approved.
// The caller chooses the resulting publisher. An unapproved draft is left unchanged.
func FinishPublication(ctx context.Context, publication *Publication) (bool, error) {
	if publication == nil || publication.ID <= 0 || publication.PublishedUnix <= 0 {
		return false, util.NewInvalidArgumentErrorf("invalid Cearta publication finish")
	}
	switch publication.Phase() {
	case PublicationPhasePublished, PublicationPhaseLandedElsewhere:
	default:
		return false, util.NewInvalidArgumentErrorf("invalid Cearta publication finish")
	}
	affected, err := db.GetEngine(ctx).ID(publication.ID).
		Where("published_unix = 0 AND approved_unix > 0").
		Cols("published_unix", "publisher_id").
		Update(publication)
	return affected == 1, err
}

func GetPublication(ctx context.Context, revisionID, publicationID int64) (*Publication, error) {
	publication := new(Publication)
	found, err := db.GetEngine(ctx).Where("revision_id = ? AND id = ?", revisionID, publicationID).Get(publication)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, util.NewNotExistErrorf("Cearta publication does not exist")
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

// ReleasePublicationClaims lets somebody else publish what a deleted user had started.
func ReleasePublicationClaims(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where("publisher_id = ? AND published_unix = 0", userID).Cols("publisher_id").Update(new(Publication))
	return err
}

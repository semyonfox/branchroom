// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

type Review struct {
	ID          int64              `xorm:"pk autoincr"`
	WorkspaceID int64              `xorm:"UNIQUE(workspace_ref) NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	Ref         string             `xorm:"VARCHAR(277) NOT NULL"`
	RefKey      string             `xorm:"CHAR(64) UNIQUE(workspace_ref) NOT NULL"`
	Title       string             `xorm:"VARCHAR(255) NOT NULL"`
	CreatedByID int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (Review) TableName() string { return "branchroom_review" }

type ReviewRevision struct {
	ID          int64              `xorm:"pk autoincr"`
	ReviewID    int64              `xorm:"UNIQUE(review_commit) NOT NULL"`
	CommitSHA   string             `xorm:"VARCHAR(64) UNIQUE(review_commit) NOT NULL"`
	CreatedByID int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (ReviewRevision) TableName() string { return "branchroom_review_revision" }

type ReviewVerdict string

const (
	ReviewComment        ReviewVerdict = "comment"
	ReviewApprove        ReviewVerdict = "approve"
	ReviewRequestChanges ReviewVerdict = "request_changes"
)

type ReviewResponse struct {
	ID          int64              `xorm:"pk autoincr"`
	RevisionID  int64              `xorm:"INDEX NOT NULL"`
	AuthorID    int64              `xorm:"NOT NULL"`
	Verdict     ReviewVerdict      `xorm:"VARCHAR(16) NOT NULL"`
	Body        string             `xorm:"TEXT NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (ReviewResponse) TableName() string { return "branchroom_review_response" }

func GetReview(ctx context.Context, repoID, workspaceID, reviewID int64) (*Review, error) {
	return getReview(ctx, builder.Eq{"repo_id": repoID, "workspace_id": workspaceID, "id": reviewID})
}

func GetReviewByRef(ctx context.Context, workspaceID int64, ref string) (*Review, error) {
	return getReview(ctx, builder.Eq{"workspace_id": workspaceID, "ref_key": reviewRefKey(ref)})
}

func InsertReview(ctx context.Context, review *Review) error {
	review.RefKey = reviewRefKey(review.Ref)
	return db.Insert(ctx, review)
}

// reviewRefKey preserves Git's case-sensitive ref identity under case-insensitive database collations.
func reviewRefKey(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return hex.EncodeToString(sum[:])
}

func getReview(ctx context.Context, condition builder.Cond) (*Review, error) {
	review := new(Review)
	has, err := db.GetEngine(ctx).Where(condition).Get(review)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, util.NewNotExistErrorf("Branchroom review does not exist")
	}
	return review, nil
}

func ListReviews(ctx context.Context, workspaceID int64) ([]*Review, error) {
	var reviews []*Review
	err := db.GetEngine(ctx).Where("workspace_id = ?", workspaceID).Desc("id").Find(&reviews)
	return reviews, err
}

func ListReviewRevisions(ctx context.Context, reviewID int64) ([]*ReviewRevision, error) {
	var revisions []*ReviewRevision
	err := db.GetEngine(ctx).Where("review_id = ?", reviewID).Desc("id").Find(&revisions)
	return revisions, err
}

func ListReviewResponses(ctx context.Context, revisionID int64) ([]*ReviewResponse, error) {
	var responses []*ReviewResponse
	err := db.GetEngine(ctx).Where("revision_id = ?", revisionID).Asc("id").Find(&responses)
	return responses, err
}

func DeleteWorkspaceReviews(ctx context.Context, workspaceID int64) error {
	engine := db.GetEngine(ctx)
	if _, err := engine.Where("revision_id IN (SELECT id FROM branchroom_review_revision WHERE review_id IN (SELECT id FROM branchroom_review WHERE workspace_id = ?))", workspaceID).Delete(new(Publication)); err != nil {
		return err
	}
	if _, err := engine.Where("revision_id IN (SELECT id FROM branchroom_review_revision WHERE review_id IN (SELECT id FROM branchroom_review WHERE workspace_id = ?))", workspaceID).Delete(new(ReviewResponse)); err != nil {
		return err
	}
	if _, err := engine.Where("review_id IN (SELECT id FROM branchroom_review WHERE workspace_id = ?)", workspaceID).Delete(new(ReviewRevision)); err != nil {
		return err
	}
	_, err := engine.Where("workspace_id = ?", workspaceID).Delete(new(Review))
	return err
}

func init() {
	db.RegisterModel(new(Review))
	db.RegisterModel(new(ReviewRevision))
	db.RegisterModel(new(ReviewResponse))
}

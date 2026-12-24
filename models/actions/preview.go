// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type PreviewState string

const (
	PreviewStarting   PreviewState = "starting"
	PreviewReady      PreviewState = "ready"
	PreviewFailed     PreviewState = "failed" // what the start run left on the host still has to go
	PreviewStopping   PreviewState = "stopping"
	PreviewStopFailed PreviewState = "stop_failed"
	PreviewStopped    PreviewState = "stopped"
)

// Preview is the before and after deployment of one pull request, the row is reused when it is started again
type Preview struct {
	ID           int64              `xorm:"pk autoincr"`
	RepoID       int64              `xorm:"INDEX NOT NULL"`
	PullID       int64              `xorm:"UNIQUE NOT NULL"`
	State        PreviewState       `xorm:"VARCHAR(20) INDEX NOT NULL"`
	Reason       string             `xorm:"VARCHAR(20) NOT NULL DEFAULT ''"` // why it was stopped or not started
	BaseSHA      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	HeadSHA      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	BeforeURL    string             `xorm:"TEXT"`
	AfterURL     string             `xorm:"TEXT"`
	LoginURL     string             `xorm:"TEXT"` // encrypted, opening it signs in as the preview's test user
	RequesterID  int64              `xorm:"NOT NULL DEFAULT 0"`
	StartRunID   int64              `xorm:"NOT NULL DEFAULT 0"`
	StopRunID    int64              `xorm:"NOT NULL DEFAULT 0"`
	StopTries    int                `xorm:"NOT NULL DEFAULT 0"`
	NextStopUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ExpiresUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix  timeutil.TimeStamp `xorm:"created NOT NULL"`
	UpdatedUnix  timeutil.TimeStamp `xorm:"updated NOT NULL"`
}

// the default branch has these two workflows when a repository uses previews
const (
	PreviewStartWorkflow = "preview-start"
	PreviewStopWorkflow  = "preview-stop"
)

func IsPreviewWorkflow(workflowID string) bool {
	name := strings.TrimSuffix(strings.TrimSuffix(workflowID, ".yaml"), ".yml")
	return name == PreviewStartWorkflow || name == PreviewStopWorkflow
}

func init() {
	db.RegisterModel(new(Preview))
}

func (Preview) TableName() string { return "branchroom_preview" }

// IsUp means the host may be running something that a stop has not been asked for yet
func (p *Preview) IsUp() bool {
	return p.State == PreviewStarting || p.State == PreviewReady || p.State == PreviewFailed
}

// GetPreviewByPullID returns nil when the pull request never had one
func GetPreviewByPullID(ctx context.Context, pullID int64) (*Preview, error) {
	p, has, err := db.Get[Preview](ctx, builder.Eq{"pull_id": pullID})
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

func GetPreviewByRepoAndID(ctx context.Context, repoID, id int64) (*Preview, error) {
	p, has, err := db.Get[Preview](ctx, builder.Eq{"id": id, "repo_id": repoID})
	if err != nil {
		return nil, err
	} else if !has {
		return nil, db.ErrNotExist{Resource: "preview", ID: id}
	}
	return p, nil
}

// CountOccupyingPreviews counts the previews that may still use the host
func CountOccupyingPreviews(ctx context.Context, repoID, exceptPullID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(builder.Neq{"state": PreviewStopped, "pull_id": exceptPullID})).Count(new(Preview))
}

// FindUnsettledPreviews returns the previews that time or a finished run can move on
func FindUnsettledPreviews(ctx context.Context) (previews []*Preview, err error) {
	return previews, db.GetEngine(ctx).NotIn("state", PreviewStopped, PreviewStopFailed).OrderBy("id").Find(&previews)
}

func SavePreview(ctx context.Context, p *Preview) error {
	if p.ID == 0 {
		return db.Insert(ctx, p)
	}
	_, err := db.GetEngine(ctx).ID(p.ID).AllCols().Update(p)
	return err
}

func DeletePreview(ctx context.Context, id int64) error {
	_, err := db.DeleteByID[Preview](ctx, id)
	return err
}

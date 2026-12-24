// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type runnerRequirementMigration struct {
	RepoID  int64 `xorm:"pk"`
	GroupID int64 `xorm:"INDEX NOT NULL"`
}

func (runnerRequirementMigration) TableName() string { return "branchroom_runner_requirement" }

type packageVisibilityMigration struct {
	PackageID int64 `xorm:"pk"`
	Closed    bool  `xorm:"NOT NULL DEFAULT false"`
}

func (packageVisibilityMigration) TableName() string { return "branchroom_package_visibility" }

type previewMigration struct {
	ID           int64              `xorm:"pk autoincr"`
	RepoID       int64              `xorm:"INDEX NOT NULL"`
	PullID       int64              `xorm:"UNIQUE NOT NULL"`
	State        string             `xorm:"VARCHAR(20) INDEX NOT NULL"`
	Reason       string             `xorm:"VARCHAR(20) NOT NULL DEFAULT ''"`
	BaseSHA      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	HeadSHA      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	BeforeURL    string             `xorm:"TEXT"`
	AfterURL     string             `xorm:"TEXT"`
	LoginURL     string             `xorm:"TEXT"`
	RequesterID  int64              `xorm:"NOT NULL DEFAULT 0"`
	StartRunID   int64              `xorm:"NOT NULL DEFAULT 0"`
	StopRunID    int64              `xorm:"NOT NULL DEFAULT 0"`
	StopTries    int                `xorm:"NOT NULL DEFAULT 0"`
	NextStopUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	ExpiresUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix  timeutil.TimeStamp `xorm:"created NOT NULL"`
	UpdatedUnix  timeutil.TimeStamp `xorm:"updated NOT NULL"`
}

func (previewMigration) TableName() string { return "branchroom_preview" }

// AddRunnerRequirementsPackageVisibilityAndPreviews keeps every package that is linked to a private repository as
// visible as it was, only packages linked from now on are closed
func AddRunnerRequirementsPackageVisibilityAndPreviews(_ context.Context, x base.EngineMigration) error {
	if err := x.Sync(new(runnerRequirementMigration), new(packageVisibilityMigration), new(previewMigration)); err != nil {
		return err
	}
	var ids []int64
	if err := x.Table("package").Cols("id").
		Where(builder.In("repo_id", builder.Select("id").From("repository").Where(builder.Eq{"is_private": true}))).
		And(builder.NotIn("id", builder.Select("package_id").From("branchroom_package_visibility"))).
		Find(&ids); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := x.Insert(&packageVisibilityMigration{PackageID: id}); err != nil {
			return err
		}
	}
	return nil
}

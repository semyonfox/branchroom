// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

func AddPrivateAreas(_ context.Context, x base.EngineMigration) error {
	type BranchroomArea struct {
		ID           int64              `xorm:"pk autoincr"`
		ScopeID      int64              `xorm:"UNIQUE NOT NULL"`
		RepoID       int64              `xorm:"INDEX NOT NULL"`
		HiddenRepoID int64              `xorm:"UNIQUE NOT NULL"`
		Name         string             `xorm:"VARCHAR(100) NOT NULL"`
		Kind         string             `xorm:"VARCHAR(16) NOT NULL"`
		FolderPath   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
		CreatedByID  int64              `xorm:"NOT NULL"`
		CreatedUnix  timeutil.TimeStamp `xorm:"created NOT NULL"`
	}
	type BranchroomAreaPublication struct {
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
	type BranchroomReport struct {
		ID          int64              `xorm:"pk autoincr"`
		RepoID      int64              `xorm:"INDEX NOT NULL"`
		PublicKey   string             `xorm:"CHAR(26) UNIQUE NOT NULL"`
		ReporterID  int64              `xorm:"INDEX NOT NULL"`
		Title       string             `xorm:"VARCHAR(255) NOT NULL"`
		Body        string             `xorm:"LONGTEXT NOT NULL"`
		Version     string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
		State       string             `xorm:"VARCHAR(16) NOT NULL"`
		AreaID      int64              `xorm:"NOT NULL DEFAULT 0"`
		CreatedUnix timeutil.TimeStamp `xorm:"INDEX created NOT NULL"`
		UpdatedUnix timeutil.TimeStamp `xorm:"updated NOT NULL"`
	}
	type BranchroomReportComment struct {
		ID          int64              `xorm:"pk autoincr"`
		ReportID    int64              `xorm:"INDEX NOT NULL"`
		PosterID    int64              `xorm:"NOT NULL"`
		Body        string             `xorm:"LONGTEXT NOT NULL"`
		CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
	}
	type BranchroomReportReader struct {
		ID     int64 `xorm:"pk autoincr"`
		RepoID int64 `xorm:"UNIQUE(repo_user) NOT NULL"`
		UserID int64 `xorm:"UNIQUE(repo_user) INDEX NOT NULL"`
	}
	return x.Sync(new(BranchroomArea), new(BranchroomAreaPublication), new(BranchroomReport), new(BranchroomReportComment), new(BranchroomReportReader))
}

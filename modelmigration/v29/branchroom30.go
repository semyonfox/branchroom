// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

type branchroomScanMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(scan) NOT NULL"`
	ReporterID  int64              `xorm:"UNIQUE(scan) NOT NULL"`
	Ref         string             `xorm:"VARCHAR(255) UNIQUE(scan) NOT NULL"`
	Source      string             `xorm:"VARCHAR(100) UNIQUE(scan) NOT NULL"`
	Category    string             `xorm:"VARCHAR(255) UNIQUE(scan) NOT NULL DEFAULT ''"`
	HeadSHA     string             `xorm:"VARCHAR(64) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (branchroomScanMigration) TableName() string { return "branchroom_scan" }

type branchroomFindingMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	ScanID      int64              `xorm:"UNIQUE(finding) NOT NULL"`
	Fingerprint string             `xorm:"CHAR(64) UNIQUE(finding) NOT NULL"`
	State       string             `xorm:"VARCHAR(16) NOT NULL"`
	Severity    string             `xorm:"VARCHAR(16) NOT NULL"`
	Rule        string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Message     string             `xorm:"TEXT"`
	Path        string             `xorm:"TEXT"`
	Line        int                `xorm:"NOT NULL DEFAULT 0"`
	EndLine     int                `xorm:"NOT NULL DEFAULT 0"`
	DismissedBy int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (branchroomFindingMigration) TableName() string { return "branchroom_finding" }

func AddScanFindings(_ context.Context, x base.EngineMigration) error {
	_, err := x.SyncWithOptions(xorm.SyncOptions{IgnoreDropIndices: true, IgnoreConstrains: true}, new(branchroomScanMigration), new(branchroomFindingMigration))
	return err
}

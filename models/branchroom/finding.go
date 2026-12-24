// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Scan is the latest report one account sent for a ref. The next report with the same source and category replaces its findings
type Scan struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(scan) NOT NULL"`
	ReporterID  int64              `xorm:"UNIQUE(scan) NOT NULL"` // part of the key, so one bot can't close another's findings
	Ref         string             `xorm:"VARCHAR(255) UNIQUE(scan) NOT NULL"`
	Source      string             `xorm:"VARCHAR(100) UNIQUE(scan) NOT NULL"`
	Category    string             `xorm:"VARCHAR(255) UNIQUE(scan) NOT NULL DEFAULT ''"`
	HeadSHA     string             `xorm:"VARCHAR(64) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (Scan) TableName() string { return "branchroom_scan" }

type FindingState string

const (
	FindingOpen      FindingState = "open"
	FindingFixed     FindingState = "fixed"
	FindingDismissed FindingState = "dismissed"
)

type FindingSeverity string

const (
	FindingError   FindingSeverity = "error"
	FindingWarning FindingSeverity = "warning"
	FindingNote    FindingSeverity = "note"
)

type Finding struct {
	ID          int64              `xorm:"pk autoincr"`
	ScanID      int64              `xorm:"UNIQUE(finding) NOT NULL"`
	Fingerprint string             `xorm:"CHAR(64) UNIQUE(finding) NOT NULL"`
	State       FindingState       `xorm:"VARCHAR(16) NOT NULL"`
	Severity    FindingSeverity    `xorm:"VARCHAR(16) NOT NULL"`
	Rule        string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Message     string             `xorm:"TEXT"`
	Path        string             `xorm:"TEXT"`
	Line        int                `xorm:"NOT NULL DEFAULT 0"` // 0 is the whole file
	EndLine     int                `xorm:"NOT NULL DEFAULT 0"`
	DismissedBy int64              `xorm:"NOT NULL DEFAULT 0"` // kept while the finding is gone, so it comes back dismissed
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`

	Scan   *Scan `xorm:"-"`
	OnBase bool  `xorm:"-"` // the target branch of the pull request has it too
}

func (Finding) TableName() string { return "branchroom_finding" }

func init() {
	db.RegisterModel(new(Scan))
	db.RegisterModel(new(Finding))
}

func GetScan(ctx context.Context, repoID, id int64) (*Scan, error) {
	scan := new(Scan)
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND id = ?", repoID, id).Get(scan)
	if err != nil || !has {
		return nil, err
	}
	return scan, nil
}

// FindScan finds the scan a report belongs to by its key, nil when this is the first one
func FindScan(ctx context.Context, key *Scan) (*Scan, error) {
	scan := new(Scan)
	has, err := db.GetEngine(ctx).
		Where("repo_id = ? AND reporter_id = ? AND ref = ? AND source = ? AND category = ?", key.RepoID, key.ReporterID, key.Ref, key.Source, key.Category).
		Get(scan)
	if err != nil || !has {
		return nil, err
	}
	return scan, nil
}

func FindFindingsOfScan(ctx context.Context, scanID int64) (findings []*Finding, err error) {
	return findings, db.GetEngine(ctx).Where("scan_id = ?", scanID).OrderBy("id").Find(&findings)
}

// FindFindingsOfRef returns what every scan of the ref still reports or had dismissed, each with its scan
func FindFindingsOfRef(ctx context.Context, repoID int64, ref string) ([]*Scan, []*Finding, error) {
	var scans []*Scan
	if err := db.GetEngine(ctx).Where("repo_id = ? AND ref = ?", repoID, ref).OrderBy("source, category, id").Find(&scans); err != nil || len(scans) == 0 {
		return nil, nil, err
	}
	byID := make(map[int64]*Scan, len(scans))
	ids := make([]int64, 0, len(scans))
	for _, scan := range scans {
		byID[scan.ID] = scan
		ids = append(ids, scan.ID)
	}
	var findings []*Finding
	if err := db.GetEngine(ctx).In("scan_id", ids).And("state <> ?", FindingFixed).OrderBy("id").Find(&findings); err != nil {
		return nil, nil, err
	}
	for _, f := range findings {
		f.Scan = byID[f.ScanID]
	}
	return scans, findings, nil
}

// GetFinding returns nil when the repository has no such finding
func GetFinding(ctx context.Context, repoID, id int64) (*Finding, error) {
	f := new(Finding)
	if has, err := db.GetEngine(ctx).ID(id).Get(f); err != nil || !has {
		return nil, err
	}
	var err error
	if f.Scan, err = GetScan(ctx, repoID, f.ScanID); err != nil || f.Scan == nil {
		return nil, err
	}
	return f, nil
}

func DeleteFindingsOfRepo(ctx context.Context, repoID int64) error {
	if _, err := db.GetEngine(ctx).Where(builder.In("scan_id", builder.Select("id").From("branchroom_scan").Where(builder.Eq{"repo_id": repoID}))).Delete(new(Finding)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(Scan))
	return err
}

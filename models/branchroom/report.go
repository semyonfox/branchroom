// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

type ReportState string

const (
	ReportStateNew      ReportState = "new"
	ReportStateAccepted ReportState = "accepted"
	ReportStateDeclined ReportState = "declined"
)

// Report is a private message from anyone signed in to the people a repository named to read them.
type Report struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	PublicKey   string             `xorm:"CHAR(26) UNIQUE NOT NULL"` // sequential numbers would tell strangers how many there are
	ReporterID  int64              `xorm:"INDEX NOT NULL"`
	Title       string             `xorm:"VARCHAR(255) NOT NULL"`
	Body        string             `xorm:"LONGTEXT NOT NULL"`
	Version     string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	State       ReportState        `xorm:"VARCHAR(16) NOT NULL"`
	AreaID      int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"INDEX created NOT NULL"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated NOT NULL"` // when it was accepted or declined
}

func (Report) TableName() string { return "branchroom_report" }

type ReportComment struct {
	ID          int64              `xorm:"pk autoincr"`
	ReportID    int64              `xorm:"INDEX NOT NULL"`
	PosterID    int64              `xorm:"NOT NULL"`
	Body        string             `xorm:"LONGTEXT NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (ReportComment) TableName() string { return "branchroom_report_comment" }

type ReportReader struct {
	ID     int64 `xorm:"pk autoincr"`
	RepoID int64 `xorm:"UNIQUE(repo_user) NOT NULL"`
	UserID int64 `xorm:"UNIQUE(repo_user) INDEX NOT NULL"`
}

func (ReportReader) TableName() string { return "branchroom_report_reader" }

func init() {
	db.RegisterModel(new(Report))
	db.RegisterModel(new(ReportComment))
	db.RegisterModel(new(ReportReader))
}

func GetReport(ctx context.Context, repoID int64, publicKey string) (*Report, error) {
	report := new(Report)
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND public_key = ?", repoID, publicKey).Get(report)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.NewNotExistErrorf("private report does not exist")
	}
	return report, nil
}

// FindReports returns a repository's reports newest first, only those sent by reporterID unless it is 0.
func FindReports(ctx context.Context, repoID, reporterID int64) ([]*Report, error) {
	cond := builder.And(builder.Eq{"repo_id": repoID})
	if reporterID != 0 {
		cond = cond.And(builder.Eq{"reporter_id": reporterID})
	}
	reports := make([]*Report, 0, 10)
	return reports, db.GetEngine(ctx).Where(cond).Desc("id").Find(&reports)
}

// CountReportsSince counts by repository or by reporter, whichever is not 0.
func CountReportsSince(ctx context.Context, repoID, reporterID int64, since timeutil.TimeStamp) (int64, error) {
	cond := builder.And(builder.Gte{"created_unix": since})
	if repoID != 0 {
		cond = cond.And(builder.Eq{"repo_id": repoID})
	}
	if reporterID != 0 {
		cond = cond.And(builder.Eq{"reporter_id": reporterID})
	}
	return db.GetEngine(ctx).Where(cond).Count(new(Report))
}

func FindReportComments(ctx context.Context, reportID int64) ([]*ReportComment, error) {
	comments := make([]*ReportComment, 0, 10)
	return comments, db.GetEngine(ctx).Where("report_id = ?", reportID).Asc("id").Find(&comments)
}

func FindReportReaderIDs(ctx context.Context, repoID int64) ([]int64, error) {
	ids := make([]int64, 0, 2)
	return ids, db.GetEngine(ctx).Table("branchroom_report_reader").Where("repo_id = ?", repoID).Asc("id").Cols("user_id").Find(&ids)
}

// SetReportState moves a report on only from the state the caller saw.
func SetReportState(ctx context.Context, report *Report, from ReportState) error {
	n, err := db.GetEngine(ctx).ID(report.ID).Where("state = ?", from).Cols("state", "area_id").Update(report)
	if err == nil && n != 1 {
		return util.NewInvalidArgumentErrorf("this report was already answered")
	}
	return err
}

// DeletePrivateRowsOfRepo clears what a public or hidden repository leaves behind.
func DeletePrivateRowsOfRepo(ctx context.Context, repoID int64) error {
	e := db.GetEngine(ctx)
	if _, err := e.Where(builder.In("area_id", builder.Select("id").From("branchroom_area").Where(builder.Eq{"hidden_repo_id": repoID}))).Delete(new(AreaPublication)); err != nil {
		return err
	}
	if _, err := e.Where("hidden_repo_id = ?", repoID).Delete(new(Area)); err != nil {
		return err
	}
	if _, err := e.Where(builder.In("report_id", builder.Select("id").From("branchroom_report").Where(builder.Eq{"repo_id": repoID}))).Delete(new(ReportComment)); err != nil {
		return err
	}
	return db.DeleteBeans(ctx, &Report{RepoID: repoID}, &ReportReader{RepoID: repoID})
}

// DeletePrivateRowsOfUser deletes what the user sent as a reporter. Their answers to other people stay, shown as the ghost user.
func DeletePrivateRowsOfUser(ctx context.Context, userID int64) error {
	if _, err := db.GetEngine(ctx).Where(builder.In("report_id", builder.Select("id").From("branchroom_report").Where(builder.Eq{"reporter_id": userID}))).Delete(new(ReportComment)); err != nil {
		return err
	}
	return db.DeleteBeans(ctx, &Report{ReporterID: userID}, &ReportReader{UserID: userID})
}

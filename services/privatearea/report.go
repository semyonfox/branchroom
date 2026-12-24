// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	audit_model "gitea.dev/models/audit"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	audit_service "gitea.dev/services/audit"
	issue_service "gitea.dev/services/issue"
	"gitea.dev/services/mailer"
)

const (
	maxReportsPerPerson     = 5
	maxReportsPerRepository = 10
	reportWindow            = 24 * time.Hour
	maxReportLength         = 64 * 1024
)

// FindReportReaders returns the named people who can still read the repository.
func FindReportReaders(ctx context.Context, repo *repo_model.Repository) ([]*user_model.User, error) {
	if !setting.Branchroom.PrivateAreas || repo.IsPrivateArea() {
		return nil, nil
	}
	ids, err := branchroom_model.FindReportReaderIDs(ctx, repo.ID)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	readers := make([]*user_model.User, 0, len(ids))
	for _, id := range ids {
		reader, err := user_model.GetUserByID(ctx, id)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		permission, err := access_model.GetIndividualUserRepoPermission(ctx, repo, reader)
		if err != nil {
			return nil, err
		}
		if reader.IsActive && !reader.ProhibitLogin && permission.CanRead(unit.TypeCode) {
			readers = append(readers, reader)
		}
	}
	return readers, nil
}

func AddReportReader(ctx context.Context, repo *repo_model.Repository, reader *user_model.User) error {
	permission, err := access_model.GetIndividualUserRepoPermission(ctx, repo, reader)
	if err != nil {
		return err
	}
	if !reader.IsIndividual() || !permission.CanRead(unit.TypeCode) {
		return util.NewInvalidArgumentErrorf("%s can't read this repository yet. Give them access to it first.", reader.Name)
	}
	ids, err := branchroom_model.FindReportReaderIDs(ctx, repo.ID)
	if err != nil || slices.Contains(ids, reader.ID) {
		return err
	}
	if err := db.Insert(ctx, &branchroom_model.ReportReader{RepoID: repo.ID, UserID: reader.ID}); err != nil {
		return err
	}
	audit_service.Record(ctx, audit_model.RepositoryReportReaderAdd, repo, "person", reader.Name)
	return nil
}

func RemoveReportReader(ctx context.Context, repo *repo_model.Repository, reader *user_model.User) error {
	n, err := db.GetEngine(ctx).Where("repo_id = ? AND user_id = ?", repo.ID, reader.ID).Delete(new(branchroom_model.ReportReader))
	if err == nil && n > 0 {
		audit_service.Record(ctx, audit_model.RepositoryReportReaderRemove, repo, "person", reader.Name)
	}
	return err
}

func isReader(readers []*user_model.User, doer *user_model.User) bool {
	return slices.ContainsFunc(readers, func(reader *user_model.User) bool { return reader.ID == doer.ID })
}

// CanReadReports is for the people who answer reports. Repository admins aren't among them unless they were named.
func CanReadReports(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) (bool, error) {
	readers, err := FindReportReaders(ctx, repo)
	return err == nil && (isReader(readers, doer) || doer.IsAdmin && setting.Branchroom.PrivateAreas), err
}

func reportLink(ctx context.Context, repo *repo_model.Repository, report *branchroom_model.Report) string {
	return repo.HTMLURL(ctx) + "/-/reports/" + report.PublicKey
}

func SendReport(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, title, body, version string) (*branchroom_model.Report, error) {
	readers, err := FindReportReaders(ctx, repo)
	if err != nil {
		return nil, err
	}
	if len(readers) == 0 || !doer.IsIndividual() {
		return nil, util.NewNotExistErrorf("private reports are not available")
	}
	title, body, version = strings.TrimSpace(title), strings.TrimSpace(body), strings.TrimSpace(version)
	if title == "" || body == "" || utf8.RuneCountInString(title) > 255 || utf8.RuneCountInString(version) > 255 || len(body) > maxReportLength {
		return nil, util.NewInvalidArgumentErrorf("Give the report a title and say what you found, in at most 64 KB.")
	}
	key, err := branchroom_model.NewWorkspaceRouteKey()
	if err != nil {
		return nil, err
	}
	report := &branchroom_model.Report{RepoID: repo.ID, PublicKey: key, ReporterID: doer.ID, Title: title, Body: body, Version: version, State: branchroom_model.ReportStateNew}
	if err := globallock.LockAndDo(ctx, "private-area-report", func(ctx context.Context) error {
		since := timeutil.TimeStampNow().AddDuration(-reportWindow)
		byPerson, err := branchroom_model.CountReportsSince(ctx, 0, doer.ID, since)
		if err != nil {
			return err
		}
		byRepo, err := branchroom_model.CountReportsSince(ctx, repo.ID, 0, since)
		if err != nil {
			return err
		}
		if byPerson >= maxReportsPerPerson || byRepo >= maxReportsPerRepository {
			return util.NewInvalidArgumentErrorf("This report can't be sent right now. Try again tomorrow.") // the same words for both limits
		}
		return db.Insert(ctx, report)
	}); err != nil {
		return nil, err
	}
	mailer.SendPrivateItemMail(reportLink(ctx, repo, report), readers)
	return report, nil
}

// ReportView is a report for someone allowed to read it.
type ReportView struct {
	*branchroom_model.Report
	Reporter *user_model.User
	IsReader bool
}

func GetReport(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, key string) (*ReportView, error) {
	report, err := branchroom_model.GetReport(ctx, repo.ID, key)
	if err != nil {
		return nil, err
	}
	reads, err := CanReadReports(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if !setting.Branchroom.PrivateAreas || !reads && report.ReporterID != doer.ID {
		return nil, util.NewNotExistErrorf("private report does not exist")
	}
	_, reporter, err := user_model.GetPossibleUserByID(ctx, report.ReporterID)
	if errors.Is(err, util.ErrNotExist) {
		reporter = user_model.NewGhostUser()
	} else if err != nil {
		return nil, err
	}
	return &ReportView{Report: report, Reporter: reporter, IsReader: reads}, nil
}

func (view *ReportView) mailOtherSide(ctx context.Context, repo *repo_model.Repository) error {
	recipients := []*user_model.User{view.Reporter}
	if !view.IsReader {
		var err error
		if recipients, err = FindReportReaders(ctx, repo); err != nil {
			return err
		}
	}
	mailer.SendPrivateItemMail(reportLink(ctx, repo, view.Report), recipients)
	return nil
}

func (view *ReportView) Comment(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, body string) error {
	if body = strings.TrimSpace(body); body == "" || len(body) > maxReportLength {
		return util.NewInvalidArgumentErrorf("Write a comment of at most 64 KB.")
	}
	if err := db.Insert(ctx, &branchroom_model.ReportComment{ReportID: view.ID, PosterID: doer.ID, Body: body}); err != nil {
		return err
	}
	return view.mailOtherSide(ctx, repo)
}

func (view *ReportView) Decline(ctx context.Context, repo *repo_model.Repository) error {
	if !view.IsReader {
		return util.NewNotExistErrorf("private report does not exist")
	}
	view.State = branchroom_model.ReportStateDeclined
	if err := branchroom_model.SetReportState(ctx, view.Report, branchroom_model.ReportStateNew); err != nil {
		return err
	}
	return view.mailOtherSide(ctx, repo)
}

// Accept opens an ordinary issue in a private area. Without areaID it makes one for doer and people.
func (view *ReportView) Accept(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, areaID int64, people []*user_model.User) (*issues_model.Issue, error) {
	if !view.IsReader {
		return nil, util.NewNotExistErrorf("private report does not exist")
	}
	if view.State != branchroom_model.ReportStateNew {
		return nil, util.NewInvalidArgumentErrorf("This report was already answered.")
	}
	created := false
	if areaID == 0 {
		area, err := Create(ctx, repo, doer, CreateOptions{Name: "report-" + view.PublicKey[:8], People: append([]*user_model.User{doer}, people...), Role: branchroom_model.AreaRoleWrite})
		if errors.Is(err, util.ErrNotExist) {
			return nil, util.NewInvalidArgumentErrorf("Only repository admins can start a private area. Ask one, or choose an area you can already write to.")
		} else if err != nil {
			return nil, err
		}
		areaID, created = area.ID, true
	}
	views, err := FindVisible(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(views, func(area *View) bool { return area.ID == areaID && area.CanWrite() })
	if i < 0 {
		return nil, util.NewInvalidArgumentErrorf("Choose a private area you can write to.")
	}
	hidden := views[i].Hidden
	issue, err := func() (*issues_model.Issue, error) {
		permission, err := access_model.GetIndividualUserRepoPermission(ctx, hidden, doer)
		if err != nil {
			return nil, err
		}
		content := view.Body + "\n\n" + reportLink(ctx, repo, view.Report)
		if view.Version != "" {
			content = view.Version + "\n\n" + content
		}
		issue := &issues_model.Issue{RepoID: hidden.ID, Repo: hidden, Title: view.Title, PosterID: doer.ID, Poster: doer, Content: content}
		if err := issue_service.NewIssue(ctx, hidden, permission, issue, issue_service.NewIssueOptions{}); err != nil {
			return nil, err
		}
		view.State, view.AreaID = branchroom_model.ReportStateAccepted, areaID
		return issue, branchroom_model.SetReportState(ctx, view.Report, branchroom_model.ReportStateNew)
	}()
	if err != nil {
		if created {
			err = errors.Join(err, Delete(ctx, views[i].Area, doer))
		}
		return nil, err
	}
	return issue, view.mailOtherSide(ctx, repo)
}

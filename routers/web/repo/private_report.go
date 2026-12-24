// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

const (
	tplPrivateReports   templates.TplName = "repo/private/reports"
	tplPrivateReport    templates.TplName = "repo/private/report"
	tplPrivateReportNew templates.TplName = "repo/private/report_new"
)

func preparePrivateReportReaders(ctx *context.Context) error {
	readers, err := privatearea.FindReportReaders(ctx, ctx.Repo.Repository)
	ctx.Data["ReportReaders"] = readers
	return err
}

func postReportReader(ctx *context.Context, change func(user *user_model.User) error) {
	finishPrivateAreaPost(ctx, func() error {
		if allowed, err := privatearea.CanTurnOn(ctx, ctx.Repo.Repository, ctx.Doer); err != nil {
			return err
		} else if !allowed {
			return util.NewNotExistErrorf("private reports are not available")
		}
		people, err := findPeople(ctx, ctx.FormString("people"))
		if err != nil {
			return err
		}
		for _, person := range people {
			if err := change(person); err != nil {
				return err
			}
		}
		return nil
	}())
}

func PrivateReportReaderAdd(ctx *context.Context) {
	postReportReader(ctx, func(person *user_model.User) error {
		return privatearea.AddReportReader(ctx, ctx.Repo.Repository, person)
	})
}

func PrivateReportReaderRemove(ctx *context.Context) {
	postReportReader(ctx, func(person *user_model.User) error {
		return privatearea.RemoveReportReader(ctx, ctx.Repo.Repository, person)
	})
}

func PrivateReports(ctx *context.Context) {
	readers, err := privatearea.FindReportReaders(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	readsAll, err := privatearea.CanReadReports(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if len(readers) == 0 && !readsAll {
		ctx.NotFound()
		return
	}
	reports, err := branchroom_model.FindReports(ctx, ctx.Repo.Repository.ID, util.Iif(readsAll, 0, ctx.Doer.ID))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.private.reports")
	ctx.Data["Reports"] = reports
	ctx.Data["CanSendReport"] = len(readers) > 0
	ctx.HTML(http.StatusOK, tplPrivateReports)
}

func PrivateReportNew(ctx *context.Context) {
	readers, err := privatearea.FindReportReaders(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	} else if len(readers) == 0 {
		ctx.NotFound()
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.private.report")
	ctx.HTML(http.StatusOK, tplPrivateReportNew)
}

func PrivateReportSend(ctx *context.Context) {
	report, err := privatearea.SendReport(ctx, ctx.Repo.Repository, ctx.Doer, ctx.FormString("title"), ctx.FormString("content"), ctx.FormString("version"))
	switch {
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.Flash.Error(err.Error(), true)
		ctx.Data["ReportTitle"], ctx.Data["ReportBody"], ctx.Data["ReportVersion"] = ctx.FormString("title"), ctx.FormString("content"), ctx.FormString("version")
		PrivateReportNew(ctx)
	case errors.Is(err, util.ErrNotExist):
		ctx.NotFound()
	case err != nil:
		ctx.ServerErrorAuto(err)
	default:
		ctx.Flash.Success(ctx.Tr("repo.private.report_sent"))
		ctx.Redirect(ctx.Repo.RepoLink + "/-/reports/" + report.PublicKey)
	}
}

type reportCommentData struct {
	*branchroom_model.ReportComment
	Poster *user_model.User
}

func PrivateReport(ctx *context.Context) {
	report, err := privatearea.GetReport(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParam("key"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound()
		return
	} else if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	rows, err := branchroom_model.FindReportComments(ctx, report.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	comments := make([]*reportCommentData, 0, len(rows))
	for _, row := range rows {
		_, poster, err := user_model.GetPossibleUserByID(ctx, row.PosterID)
		if errors.Is(err, util.ErrNotExist) {
			poster = user_model.NewGhostUser()
		} else if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		comments = append(comments, &reportCommentData{ReportComment: row, Poster: poster})
	}
	if report.IsReader {
		if ctx.Data["PrivateAreas"], err = privatearea.FindVisible(ctx, ctx.Repo.Repository, ctx.Doer); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if ctx.Data["CanTurnOnPrivateAreas"], err = privatearea.CanTurnOn(ctx, ctx.Repo.Repository, ctx.Doer); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if err := preparePrivateReportReaders(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
	}
	ctx.Data["Title"] = ctx.Tr("repo.private.report")
	ctx.Data["Report"] = report
	ctx.Data["ReportComments"] = comments
	ctx.Data["MailerEnabled"] = setting.MailService != nil && ctx.Doer.IsMailable() && ctx.Doer.EmailNotificationsPreference != user_model.EmailNotificationsDisabled
	ctx.HTML(http.StatusOK, tplPrivateReport)
}

func PrivateReportPost(ctx *context.Context) {
	report, err := privatearea.GetReport(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParam("key"))
	link := ctx.Repo.RepoLink + "/-/reports/" + ctx.PathParam("key")
	if err == nil {
		switch ctx.PathParam("action") {
		case "comment":
			err = report.Comment(ctx, ctx.Repo.Repository, ctx.Doer, ctx.FormString("content"))
		case "decline":
			err = report.Decline(ctx, ctx.Repo.Repository)
		case "accept":
			var people []*user_model.User
			if people, err = findPeople(ctx, ctx.FormString("people")); err != nil {
				break
			}
			var issue *issues_model.Issue
			if issue, err = report.Accept(ctx, ctx.Repo.Repository, ctx.Doer, ctx.FormInt64("area_id"), people); err == nil {
				link = issue.Link()
			}
		default:
			err = util.NewNotExistErrorf("unknown action")
		}
	}
	switch {
	case errors.Is(err, util.ErrNotExist):
		ctx.NotFound()
		return
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.Flash.Error(err.Error())
	case err != nil:
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(link)
}

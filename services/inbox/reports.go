// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/translation"

	"xorm.io/builder"
)

// an answer needs no reply, so it leaves the reporter's inbox by itself
const reportAnswerAge = 7 * 24 * time.Hour

// addReports puts private reports first: new ones for the people named to read them until they answer, and answers for the reporter.
// The items never carry the report's title, limited tokens read the inbox too
func addReports(ctx context.Context, locale translation.Locale, doer *user_model.User, needs api.InboxGroup) (api.InboxGroup, error) {
	if !setting.Branchroom.PrivateAreas {
		return needs, nil
	}
	var reports []*branchroom_model.Report
	readsFor := builder.Select("repo_id").From("branchroom_report_reader").Where(builder.Eq{"user_id": doer.ID})
	if err := db.GetEngine(ctx).
		Where(builder.Eq{"reporter_id": doer.ID}.Or(builder.Eq{"state": branchroom_model.ReportStateNew}.And(builder.In("repo_id", readsFor)))).
		Desc("id").Limit(candidateLimit).Cols("id", "repo_id", "public_key", "reporter_id", "state", "created_unix", "updated_unix").Find(&reports); err != nil {
		return needs, fmt.Errorf("addReports: %w", err)
	}
	if len(reports) == 0 {
		return needs, nil
	}
	ids := container.FilterSlice(reports, func(report *branchroom_model.Report) (int64, bool) { return report.ID, true })
	var last []*branchroom_model.ReportComment
	if err := db.GetEngine(ctx).
		In("id", builder.Select("MAX(id)").From("branchroom_report_comment").Where(builder.In("report_id", ids)).GroupBy("report_id")).
		Cols("report_id", "poster_id", "created_unix").Find(&last); err != nil {
		return needs, fmt.Errorf("addReports: %w", err)
	}
	var items []api.InboxItem
	repos := map[int64]*repo_model.Repository{} // nil when doer lost access to its code
	for _, report := range reports {
		updated, answered := report.UpdatedUnix, report.State != branchroom_model.ReportStateNew
		if i := slices.IndexFunc(last, func(c *branchroom_model.ReportComment) bool { return c.ReportID == report.ID }); i >= 0 {
			updated, answered = max(updated, last[i].CreatedUnix), answered || last[i].PosterID != report.ReporterID
		}
		mine := report.ReporterID == doer.ID
		if mine != answered || mine && time.Since(updated.AsTime()) > reportAnswerAge {
			continue
		}
		repo, loaded := repos[report.RepoID]
		if !loaded {
			var err error
			if repo, err = repo_model.GetRepositoryByID(ctx, report.RepoID); err != nil {
				return needs, fmt.Errorf("addReports: %w", err)
			}
			perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
			if err != nil {
				return needs, fmt.Errorf("addReports: %w", err)
			}
			if !perm.CanRead(unit.TypeCode) {
				repo = nil
			}
			repos[report.RepoID] = repo
		}
		if repo == nil {
			continue
		}
		reason, action := "inbox.reason.report_new", "inbox.action.answer_report"
		if mine {
			reason, action = "inbox.reason.report_answered", "inbox.action.read_answer"
		}
		link := repo.HTMLURL(ctx) + "/-/reports/" + report.PublicKey
		items = append(items, api.InboxItem{
			Kind: "report", Repo: repo.FullName(), Title: locale.TrString("inbox.kind_report"), HTMLURL: link,
			CreatedAt: report.CreatedUnix.AsTime(), UpdatedAt: updated.AsTime(), Reason: locale.TrString(reason),
			Action: api.InboxAction{Label: locale.TrString(action), URL: link},
		})
	}
	needs.Items = append(items, needs.Items...)
	needs.Count = len(needs.Items)
	return needs, nil
}

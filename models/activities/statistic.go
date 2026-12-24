// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package activities

import (
	"context"

	asymkey_model "gitea.dev/models/asymkey"
	"gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/models/webhook"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
)

// Statistic contains the database statistics
type Statistic struct {
	Counter struct {
		UsersActive, UsersNotActive,
		Org, PublicKey,
		Repo, Watch, Star, Access,
		Issue, IssueClosed, IssueOpen,
		Comment, Oauth, Follow,
		Mirror, Release, AuthSource, Webhook,
		Milestone, Label, HookTask,
		Team, UpdateTask, Project,
		ProjectColumn, Attachment,
		Branches, Tags, CommitStatus int64
		IssueByLabel      []IssueByLabelCount
		IssueByRepository []IssueByRepositoryCount
	}
}

// IssueByLabelCount contains the number of issue group by label
type IssueByLabelCount struct {
	Count int64
	Label string
}

// IssueByRepositoryCount contains the number of issue group by repository
type IssueByRepositoryCount struct {
	Count      int64
	OwnerName  string
	Repository string
}

// GetStatistic returns the database statistics
func GetStatistic(ctx context.Context) Statistic {
	return getStatistic(ctx, statisticScope{})
}

func getStatistic(ctx context.Context, scope statisticScope) (stats Statistic) {
	e := db.GetEngine(ctx)

	// Number of active users
	usersActiveOpts := user_model.CountUserFilter{
		IsActive: optional.Some(true),
	}
	stats.Counter.UsersActive = user_model.CountUsers(ctx, &usersActiveOpts)

	// Number of inactive users
	usersNotActiveOpts := user_model.CountUserFilter{
		IsActive: optional.Some(false),
	}
	stats.Counter.UsersNotActive = user_model.CountUsers(ctx, &usersNotActiveOpts)

	stats.Counter.Org, _ = db.Count[organization.Organization](ctx, organization.FindOrgOptions{IncludeVisibility: structs.VisibleTypePrivate})
	stats.Counter.PublicKey, _ = e.Count(new(asymkey_model.PublicKey))
	stats.Counter.Repo, _ = e.Where("id > 0").And(scope.repositories("id")).Count(new(repo_model.Repository))
	repos := scope.repositories("repo_id")
	stats.Counter.Watch, _ = e.Where(repos).Count(new(repo_model.Watch))
	stats.Counter.Star, _ = e.Where(repos).Count(new(repo_model.Star))
	stats.Counter.Access, _ = e.Where(repos).Count(new(access_model.Access))
	stats.Counter.Branches, _ = e.Where(repos).Count(new(git_model.Branch))
	stats.Counter.Tags, _ = e.Where("is_draft=?", false).And(repos).Count(new(repo_model.Release))
	stats.Counter.CommitStatus, _ = e.Where(repos).Count(new(git_model.CommitStatus))

	type IssueCount struct {
		Count    int64
		IsClosed bool
	}

	if setting.Metrics.EnabledIssueByLabel {
		stats.Counter.IssueByLabel = []IssueByLabelCount{}

		_ = e.Select("COUNT(*) AS count, l.name AS label").
			Join("LEFT", "label l", "l.id=il.label_id").
			Table("issue_label il").
			Where(scope.related("il.issue_id", "issue")).And(scope.repositories("l.repo_id")).
			GroupBy("l.name").
			Find(&stats.Counter.IssueByLabel)
	}

	if setting.Metrics.EnabledIssueByRepository {
		stats.Counter.IssueByRepository = []IssueByRepositoryCount{}

		_ = e.Select("COUNT(*) AS count, r.owner_name, r.name AS repository").
			Join("LEFT", "repository r", "r.id=i.repo_id").
			Table("issue i").
			Where(scope.repositories("i.repo_id")).
			GroupBy("r.owner_name, r.name").
			Find(&stats.Counter.IssueByRepository)
	}

	var issueCounts []IssueCount

	_ = e.Select("COUNT(*) AS count, is_closed").Table("issue").Where(repos).GroupBy("is_closed").Find(&issueCounts)
	for _, c := range issueCounts {
		if c.IsClosed {
			stats.Counter.IssueClosed = c.Count
		} else {
			stats.Counter.IssueOpen = c.Count
		}
	}

	stats.Counter.Issue = stats.Counter.IssueClosed + stats.Counter.IssueOpen

	stats.Counter.Comment, _ = e.Where(scope.related("issue_id", "issue")).Count(new(issues_model.Comment))
	stats.Counter.Oauth = 0
	stats.Counter.Follow, _ = e.Count(new(user_model.Follow))
	stats.Counter.Mirror, _ = e.Where(repos).Count(new(repo_model.Mirror))
	stats.Counter.Release, _ = e.Where(repos).Count(new(repo_model.Release))
	stats.Counter.AuthSource, _ = db.Count[auth.Source](ctx, auth.FindSourcesOptions{})
	stats.Counter.Webhook, _ = e.Where(repos).Count(new(webhook.Webhook))
	stats.Counter.Milestone, _ = e.Where(repos).Count(new(issues_model.Milestone))
	stats.Counter.Label, _ = e.Where(repos).Count(new(issues_model.Label))
	stats.Counter.HookTask, _ = e.Where(scope.related("hook_id", "webhook")).Count(new(webhook.HookTask))
	stats.Counter.Team, _ = e.Count(new(organization.Team))
	stats.Counter.Attachment, _ = e.Where(repos).Count(new(repo_model.Attachment))
	stats.Counter.Project, _ = e.Where(repos).Count(new(project_model.Project))
	stats.Counter.ProjectColumn, _ = e.Where(scope.related("project_id", "project")).Count(new(project_model.Column))
	return stats
}

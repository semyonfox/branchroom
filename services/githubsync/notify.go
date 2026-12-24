// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	notify_service "gitea.dev/services/notify"
)

// notifier sends what people do here right away instead of with the next poll. Imports insert rows without notifying,
// so nothing goes in circles.
type notifier struct {
	notify_service.NullNotifier
}

func wake(ctx context.Context, repoID int64) {
	mode, err := repo_model.GetGitHubSyncMode(ctx, repoID)
	if err != nil {
		log.Error("GetGitHubSyncMode: %v", err)
	} else if mode.WritesDiscussions() {
		RequestSync(repoID)
	}
}

func (*notifier) CreateIssueComment(ctx context.Context, _ *user_model.User, repo *repo_model.Repository, _ *issues_model.Issue, _ *issues_model.Comment, _ []*user_model.User) {
	wake(ctx, repo.ID)
}

func (*notifier) UpdateComment(ctx context.Context, _ *user_model.User, c *issues_model.Comment, _ string) {
	if err := c.LoadIssue(ctx); err != nil {
		log.Error("LoadIssue: %v", err)
		return
	}
	wake(ctx, c.Issue.RepoID)
}

func (*notifier) PullRequestReview(ctx context.Context, pr *issues_model.PullRequest, _ *issues_model.Review, _ *issues_model.Comment, _ []*user_model.User) {
	wake(ctx, pr.BaseRepoID)
}

func (*notifier) IssueChangeStatus(ctx context.Context, _ *user_model.User, _ string, issue *issues_model.Issue, _ *issues_model.Comment, _ bool) {
	wake(ctx, issue.RepoID)
}

func (*notifier) IssueChangeTitle(ctx context.Context, _ *user_model.User, issue *issues_model.Issue, _ string) {
	wake(ctx, issue.RepoID)
}

func (*notifier) IssueChangeContent(ctx context.Context, _ *user_model.User, issue *issues_model.Issue, _ string) {
	wake(ctx, issue.RepoID)
}

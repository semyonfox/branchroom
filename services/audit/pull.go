// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package audit

import (
	"context"

	audit_model "gitea.dev/models/audit"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
)

// RecordPullRequest names the pull request like the notifier's events do
func RecordPullRequest(ctx context.Context, doer *user_model.User, action audit_model.Action, pr *issues_model.PullRequest) {
	if repo := loadPullRequestRepo(ctx, pr); repo != nil {
		RecordAs(ctx, doer, action, repo, issueMeta(pr.Issue, "pull_request")...)
	}
}

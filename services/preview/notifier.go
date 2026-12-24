// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"errors"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	notify_service "gitea.dev/services/notify"
)

// Label starts a preview when someone who may run workflows adds it to a pull request
const Label = "preview"

func Init() {
	if setting.Actions.Enabled {
		notify_service.RegisterNotifier(&notifier{})
	}
}

type notifier struct {
	notify_service.NullNotifier
}

func hasPreviewLabel(labels []*issues_model.Label) bool {
	return slices.ContainsFunc(labels, func(l *issues_model.Label) bool { return strings.EqualFold(l.Name, Label) })
}

func refreshPull(ctx context.Context, pr *issues_model.PullRequest) {
	p, err := actions_model.GetPreviewByPullID(ctx, pr.ID)
	if err == nil && p != nil {
		err = Refresh(ctx, p.RepoID, p.ID)
	}
	if err != nil {
		log.Error("refresh preview of %-v: %v", pr, err)
	}
}

func startByLabel(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) {
	if err := StartByLabel(ctx, doer, pr); err != nil {
		log.Error("start preview of %-v: %v", pr, err)
	}
}

func (*notifier) NewPullRequest(ctx context.Context, pr *issues_model.PullRequest, _ []*user_model.User) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("LoadIssue: %v", err)
		return
	}
	if err := pr.Issue.LoadAttributes(ctx); err != nil {
		log.Error("LoadAttributes: %v", err)
		return
	}
	if hasPreviewLabel(pr.Issue.Labels) {
		startByLabel(ctx, pr.Issue.Poster, pr)
	}
}

func (*notifier) IssueChangeLabels(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, added, removed []*issues_model.Label) {
	if !issue.IsPull || (!hasPreviewLabel(added) && !hasPreviewLabel(removed)) {
		return
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		log.Error("LoadPullRequest: %v", err)
		return
	}
	if hasPreviewLabel(added) {
		startByLabel(ctx, doer, issue.PullRequest)
	} else if err := Stop(ctx, issue.PullRequest); err != nil {
		log.Error("stop preview of %-v: %v", issue.PullRequest, err)
	}
}

// clearedPreviewLabel reports whether the last thing that happened to a preview label was its removal, after p last started
func clearedPreviewLabel(ctx context.Context, p *actions_model.Preview, issueID int64) (bool, error) {
	var started timeutil.TimeStamp
	if run, err := actions_model.GetRunByRepoAndID(ctx, p.RepoID, p.StartRunID); err == nil {
		started = run.Created
	} else if !errors.Is(err, util.ErrNotExist) {
		return false, err
	}
	last := new(issues_model.Comment)
	has, err := db.GetEngine(ctx).Table("comment").Join("INNER", "label", "label.id = comment.label_id").
		Where("comment.issue_id = ? AND comment.type = ? AND LOWER(label.name) = ?", issueID, issues_model.CommentTypeLabel, Label).
		Desc("comment.id").Cols("comment.content", "comment.created_unix").Get(last)
	return has && last.Content == "" && last.CreatedUnix >= started, err
}

// IssueClearLabels isn't told which labels there were
func (*notifier) IssueClearLabels(ctx context.Context, _ *user_model.User, issue *issues_model.Issue) {
	if !issue.IsPull {
		return
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		log.Error("LoadPullRequest: %v", err)
	} else if p, err := actions_model.GetPreviewByPullID(ctx, issue.PullRequest.ID); err != nil {
		log.Error("GetPreviewByPullID: %v", err)
	} else if p == nil {
		return
	} else if cleared, err := clearedPreviewLabel(ctx, p, issue.ID); err != nil {
		log.Error("clearedPreviewLabel: %v", err)
	} else if !cleared {
		return
	} else if err := Stop(ctx, issue.PullRequest); err != nil {
		log.Error("stop preview of %-v: %v", issue.PullRequest, err)
	}
}

func (*notifier) PullRequestSynchronized(ctx context.Context, _ *user_model.User, pr *issues_model.PullRequest, _, _ string) {
	refreshPull(ctx, pr)
}

func (*notifier) MergePullRequest(ctx context.Context, _ *user_model.User, pr *issues_model.PullRequest) {
	refreshPull(ctx, pr)
}

func (*notifier) AutoMergePullRequest(ctx context.Context, _ *user_model.User, pr *issues_model.PullRequest) {
	refreshPull(ctx, pr)
}

func (*notifier) IssueChangeStatus(ctx context.Context, _ *user_model.User, _ string, issue *issues_model.Issue, _ *issues_model.Comment, _ bool) {
	if !issue.IsPull {
		return
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		log.Error("LoadPullRequest: %v", err)
		return
	}
	refreshPull(ctx, issue.PullRequest)
}

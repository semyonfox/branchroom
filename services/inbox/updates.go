// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"fmt"

	activities_model "gitea.dev/models/activities"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"

	"xorm.io/builder"
)

// getUpdates lists unread notifications, newest first, each with the reason the doer got it
func getUpdates(ctx context.Context, locale translation.Locale, doer *user_model.User) (api.InboxGroup, error) {
	group := api.InboxGroup{Kind: "updates", Items: []api.InboxItem{}}
	var list activities_model.NotificationList
	err := db.GetEngine(ctx).Table("notification").
		Where(builder.Eq{"user_id": doer.ID, "status": activities_model.NotificationStatusUnread}).
		And(builder.NotIn("issue_id", builder.Select("issue_id").From("user_inbox_state").Where(builder.Eq{"user_id": doer.ID, "state": "snoozed"}.And(builder.Gt{"snoozed_until": timeutil.TimeStampNow()})))).
		Desc("updated_unix", "id").Limit(candidateLimit).Find(&list)
	if err != nil {
		return group, fmt.Errorf("getUpdates: %w", err)
	}
	// each load drops the rows whose repository, issue or comment is gone
	_, failures, err := list.LoadRepos(ctx)
	if err != nil {
		return group, fmt.Errorf("getUpdates: %w", err)
	}
	list = list.Without(failures)
	if failures, err = list.LoadIssues(ctx); err != nil {
		return group, fmt.Errorf("getUpdates: %w", err)
	}
	list = list.Without(failures)
	if failures, err = list.LoadComments(ctx); err != nil {
		return group, fmt.Errorf("getUpdates: %w", err)
	}
	list = list.Without(failures)
	reasons, err := list.LoadReasons(ctx, doer.ID)
	if err != nil {
		return group, fmt.Errorf("getUpdates: %w", err)
	}
	permissions := map[int64]access_model.Permission{}
	for _, n := range list {
		permission, ok := permissions[n.RepoID]
		if !ok {
			if permission, err = access_model.GetDoerRepoPermission(ctx, n.Repository, doer); err != nil {
				return group, fmt.Errorf("getUpdates: %w", err)
			}
			permissions[n.RepoID] = permission
		}
		item := api.InboxItem{
			Kind: "repository", Repo: n.Repository.FullName(), Title: n.Repository.FullName(), HTMLURL: n.Repository.HTMLURL(ctx),
			CreatedAt: n.CreatedUnix.AsTime(), UpdatedAt: n.UpdatedUnix.AsTime(), Reason: locale.TrString("inbox.reason.update_repository"),
		}
		if n.Issue == nil {
			if !permission.HasAnyUnitAccessOrPublicAccess() {
				continue
			}
		} else {
			if !permission.CanReadIssuesOrPulls(n.Issue.IsPull) {
				continue
			}
			item.ID, item.Index, item.Title, item.HTMLURL, item.Kind = n.Issue.ID, n.Issue.Index, n.Issue.Title, n.Issue.HTMLURL(ctx), "issue"
			if n.Issue.IsPull {
				item.Kind = "pull"
			}
			item.Priority, item.PriorityLabel = n.Issue.Priority, issues_model.PriorityName(n.Issue.Priority)
			item.Reason = locale.TrString("inbox.reason.update_" + string(reasons[n.ID]))
		}
		item.Action = api.InboxAction{Label: locale.TrString("inbox.action.read"), URL: n.HTMLURL(ctx)}
		group.Items = append(group.Items, item)
		if len(group.Items) == groupLimit {
			break
		}
	}
	group.Count = len(group.Items)
	return group, nil
}

func loadSnoozedUntil(ctx context.Context, userID int64, issueIDs []int64) (map[int64]string, error) {
	var states []*issues_model.UserInboxState
	if err := db.GetEngine(ctx).Where("user_id = ?", userID).In("issue_id", issueIDs).Find(&states); err != nil {
		return nil, fmt.Errorf("loadSnoozedUntil: %w", err)
	}
	until := make(map[int64]string, len(states))
	for _, state := range states {
		until[state.IssueID] = timeutil.TimeStamp(state.SnoozedUntil).FormatDate()
	}
	return until, nil
}

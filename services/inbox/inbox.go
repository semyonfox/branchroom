// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"fmt"
	"strings"
	"time"

	activities_model "gitea.dev/models/activities"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

const (
	groupLimit     = 25
	candidateLimit = 100
)

// Get returns recent attention items. Counts describe returned items. Each group scans
// at most 100 candidates, with readiness evaluated only for those candidate PRs.
func Get(ctx context.Context, doer *user_model.User) (*api.Inbox, error) {
	return get(ctx, translation.NewLocale("en-US"), doer, "decision", "blocked", "agents", "mentions")
}

func get(ctx context.Context, locale translation.Locale, doer *user_model.User, kinds ...string) (*api.Inbox, error) {
	result := &api.Inbox{}
	permissions := map[int64]access_model.Permission{}
	readiness := map[int64]*pull_service.Readiness{}
	loadReadiness := func(issue *issues_model.Issue) (*pull_service.Readiness, error) {
		r, ok := readiness[issue.ID]
		if ok {
			return r, nil
		}
		r, err := getReadiness(ctx, issue)
		if err == nil {
			readiness[issue.ID] = r
		}
		return r, err
	}
	statuses := map[int64]pullStatus{}
	since := time.Now().Add(-7 * 24 * time.Hour).Unix()
	for _, kind := range kinds {
		group := api.InboxGroup{Kind: kind, Items: []api.InboxItem{}}
		cond := builder.NewCond()
		switch kind {
		case "triage":
			cond = maintainedRepos(doer).And(builder.Gte{"issue.created_unix": time.Now().Add(-30 * 24 * time.Hour).Unix()}, builder.NotIn("issue.id", builder.Select("issue_id").From("issue_assignees")), builder.NotIn("issue.id", builder.Select("issue_id").From("review").Where(builder.In("type", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment))))
		case "yours":
			cond = builder.Eq{"issue.poster_id": doer.ID}
		case "done", "snoozed":
			cond = activeState(doer.ID, kind)
		case "decision":
			teams := builder.Select("team_id").From("team_user").Where(builder.Eq{"uid": doer.ID})
			cond = builder.In("issue.id", builder.Select("issue_id").From("review").Where(builder.Eq{"type": issues_model.ReviewTypeRequest}.And(builder.Or(builder.Eq{"reviewer_id": doer.ID}, builder.In("reviewer_team_id", teams).And(builder.Expr(issues_model.NotAnsweredBySelf, doer.ID, false, false))))))
		case "blocked", "yourturn", "waiting":
			cond = builder.Eq{"issue.poster_id": doer.ID}
		case "assigned":
			cond = builder.In("issue.id", builder.Select("issue_id").From("issue_assignees").Where(builder.Eq{"assignee_id": doer.ID}))
		case "agents":
			cond = agentCandidates(since).And(writableIssues(doer))
		case "mentions":
			cond = builder.In("issue.id", builder.Select("issue_id").From("notification").Where(builder.Eq{"user_id": doer.ID, "status": activities_model.NotificationStatusUnread})).And(builder.In("issue.id", builder.Select("issue_id").From("issue_user").Where(builder.Eq{"uid": doer.ID, "is_mentioned": true})))
		}
		opts := &issues_model.IssuesOptions{RepoCond: repo_model.SearchRepositoryCondition(repo_model.SearchRepoOptions{Actor: doer, Private: true, Collaborate: optional.None[bool]()}), SortType: "recentupdate", Paginator: &db.ListOptions{Page: 1, PageSize: candidateLimit}}
		if kind == "decision" || kind == "blocked" || kind == "yourturn" || kind == "waiting" {
			opts.IsPull = optional.Some(true)
			opts.IsClosed = optional.Some(false)
			cond = cond.And(builder.In("issue.id", builder.Select("issue_id").From("pull_request").Where(builder.Eq{"has_merged": false})))
		}
		if kind == "triage" || kind == "yours" || kind == "assigned" {
			opts.IsClosed = optional.Some(false)
		}
		if kind != "mentions" && kind != "done" && kind != "snoozed" {
			// the IsArchived option makes SQLite walk every repository
			cond = cond.And(builder.NotIn("issue.repo_id", builder.Select("id").From("repository").Where(builder.Eq{"is_archived": true})))
		}
		if kind == "yourturn" {
			cond = cond.And(builder.Or(builder.NotIn("issue.id", stateIDs(doer.ID, "")), activeState(doer.ID, "done").And(builder.Expr(repoFailedSinceDone, doer.ID))))
		} else if kind != "done" && kind != "snoozed" {
			cond = cond.And(builder.NotIn("issue.id", stateIDs(doer.ID, "")))
		}
		if kind == "triage" {
			opts.SortType = "priority"
		}
		ids, _, err := issues_model.IssueIDs(ctx, opts, cond)
		if err != nil {
			return nil, fmt.Errorf("get: %w", err)
		}
		issues, err := issues_model.GetIssuesByIDs(ctx, ids, true)
		if err != nil {
			return nil, fmt.Errorf("get: %w", err)
		}
		if err = issues.LoadPullRequests(ctx); err != nil {
			return nil, fmt.Errorf("get: %w", err)
		}
		if _, err = issues.LoadRepositories(ctx); err != nil {
			return nil, fmt.Errorf("get: %w", err)
		}
		visible := issues[:0]
		for _, issue := range issues {
			permission, ok := permissions[issue.RepoID]
			if !ok {
				permission, err = access_model.GetDoerRepoPermission(ctx, issue.Repo, doer)
				if err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				permissions[issue.RepoID] = permission
			}
			if (kind != "triage" || permission.IsAdmin() || permission.CanWrite(unit.TypeCode)) && permission.CanReadIssuesOrPulls(issue.IsPull) && (kind != "agents" || permission.CanWriteIssuesOrPulls(issue.IsPull)) {
				visible = append(visible, issue)
			}
		}
		issues = visible
		agents, err := loadAgents(ctx, locale, ids, since)
		if err != nil {
			return nil, fmt.Errorf("get: %w", err)
		}
		var nonPullIDs []int64
		for _, issue := range issues {
			if !issue.IsPull {
				nonPullIDs = append(nonPullIDs, issue.ID)
			}
		}
		subSummaries, err := issues_model.GetSubIssueSummaries(ctx, doer, nonPullIDs)
		if err != nil {
			return nil, fmt.Errorf("get: %w", err)
		}
		var snoozedUntil map[int64]string
		if kind == "snoozed" {
			if snoozedUntil, err = loadSnoozedUntil(ctx, doer.ID, ids); err != nil {
				return nil, fmt.Errorf("get: %w", err)
			}
		}
		reviewed := map[int64]bool{}
		agentReviews := map[int64]string{}
		if kind == "decision" {
			answered := container.Set[int64]{}
			if len(ids) > 0 {
				var answeredIDs []int64
				if err := db.GetEngine(ctx).Table("review").Distinct("issue_id").In("issue_id", ids).And(builder.Eq{"reviewer_id": doer.ID, "dismissed": false}).
					In("type", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment).Find(&answeredIDs); err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				answered.AddMultiple(answeredIDs...)
			}
			headCond := builder.NewCond()
			for _, issue := range issues {
				if !answered.Contains(issue.ID) {
					continue // reading a head starts a git process
				}
				head, err := getHeadSHA(ctx, issue)
				if err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				if head != "" {
					headCond = headCond.Or(builder.Eq{"issue_id": issue.ID, "commit_id": head})
				}
			}
			if headCond.IsValid() {
				var reviewedIDs []int64
				err := db.GetEngine(ctx).Table("review").Distinct("issue_id").Where(headCond).And(builder.Eq{"reviewer_id": doer.ID, "dismissed": false}).In("type", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment).And(humanReview()).
					// asking again on the same commit puts it back
					And("NOT EXISTS (SELECT 1 FROM review again WHERE again.issue_id = review.issue_id AND again.reviewer_id = review.reviewer_id AND again.type = ? AND again.id > review.id)", issues_model.ReviewTypeRequest).
					Find(&reviewedIDs)
				if err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				for _, id := range reviewedIDs {
					reviewed[id] = true
				}
				var rows []struct {
					IssueID int64
					Agent   string
					Type    int
				}
				err = db.GetEngine(ctx).Table("review").Select("review.issue_id, review.type, branchroom_agent_action.agent").
					Join("INNER", "branchroom_agent_action", "branchroom_agent_action.target_id = review.id AND branchroom_agent_action.kind = 'review'").
					Where(builder.Eq{"branchroom_agent_action.as_owner": false}).
					Where(headCond).And(builder.Eq{"reviewer_id": doer.ID, "dismissed": false}).
					In("type", issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeComment).
					OrderBy("review.id ASC").Find(&rows)
				if err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				for _, row := range rows {
					agentReviews[row.IssueID] = locale.TrString("inbox.reason.agent_reviewed", agentEvent(locale, &branchroom_model.AgentAction{Agent: row.Agent, Kind: "review"}, row.Type))
				}
			}
		}
		var doneAt map[int64]timeutil.TimeStamp
		if kind == "yourturn" {
			if doneAt, err = loadDoneAt(ctx, doer.ID, issues); err != nil {
				return nil, fmt.Errorf("get: %w", err)
			}
		}
		for _, issue := range issues {
			if kind == "decision" && (reviewed[issue.ID] || issue.PosterID == doer.ID) {
				continue
			}
			item := api.InboxItem{ID: issue.ID, CreatedAt: issue.CreatedUnix.AsTime(), Kind: "issue", Repo: issue.Repo.FullName(), Index: issue.Index, Title: issue.Title, HTMLURL: issue.HTMLURL(ctx), UpdatedAt: issue.UpdatedUnix.AsTime(), Priority: issue.Priority, PriorityLabel: issues_model.PriorityName(issue.Priority)}
			if sum, ok := subSummaries[issue.ID]; ok && sum.Total > 0 {
				item.SubIssues = &api.SubIssuesSummary{Total: sum.Total, Completed: sum.Completed}
			}
			if issue.IsPull {
				item.Kind = "pull"
			}
			item.Action = api.InboxAction{Label: locale.TrString("inbox.action.read"), URL: item.HTMLURL}
			if agent := agents[issue.ID].author; agent != nil {
				item.Agent = &api.InboxAgent{Name: agent.Agent, TaskURL: agent.TaskURL, Sponsor: agent.Sponsor, Model: agent.Model, Harness: agent.Harness}
			}
			var r *pull_service.Readiness
			if issue.IsPull && !issue.IsClosed && !issue.PullRequest.HasMerged && kind != "mentions" && kind != "done" && kind != "snoozed" {
				if r, err = loadReadiness(issue); err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
			}
			if r != nil {
				item.Checks = string(r.ChecksState)
				if item.Checks == "" {
					item.Checks = "none"
				}
			}
			if kind == "triage" {
				if err := triageDetails(ctx, issue, &item, r); err != nil {
					return nil, err
				}
			}
			switch kind {
			case "triage":
				item.Reason, err = triageReason(ctx, locale, issue.ID)
				if err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				if issue.IsPull {
					item.Action = api.InboxAction{Label: locale.TrString("inbox.action.review"), URL: item.HTMLURL + "/files"}
				}
			case "decision":
				item.Reason = locale.TrString("inbox.reason.review_requested")
				if reason := agentReviews[issue.ID]; reason != "" {
					item.Reason = reason
				}
				item.Action = api.InboxAction{Label: locale.TrString("inbox.action.review"), URL: item.HTMLURL + "/files"}
			case "blocked":
				if r == nil {
					continue
				}
				if item.Reason, item.Action, err = blockedReason(ctx, locale, doer, issue.PullRequest, r, item.HTMLURL); err != nil {
					return nil, fmt.Errorf("get: %w", err)
				}
				if item.Reason == "" {
					continue
				}
			case "yourturn", "waiting":
				if at, done := doneAt[issue.ID]; done && !failedSince(r, at) {
					continue
				}
				status, ok := statuses[issue.ID]
				if !ok {
					if status, err = getPullStatus(ctx, locale, doer, permissions[issue.RepoID], issue, r, item.HTMLURL); err != nil {
						return nil, fmt.Errorf("get: %w", err)
					}
					statuses[issue.ID] = status
				}
				if status.Yours != (kind == "yourturn") {
					continue
				}
				item.Reason, item.Action = status.Reason, status.Action
			case "yours":
				item.Reason = locale.TrString("inbox.reason.yours")
			case "assigned":
				item.Reason = locale.TrString("inbox.reason.assigned")
			case "snoozed":
				item.Reason = locale.TrString("inbox.reason.snoozed", snoozedUntil[issue.ID])
			case "done":
				item.Reason = locale.TrString("inbox.reason.done")
			case "agents":
				if agents[issue.ID].latest == nil {
					continue
				}
				if r != nil {
					line, err := pull_service.GetStatusLine(ctx, doer, issue.PullRequest, r)
					if err != nil {
						return nil, fmt.Errorf("get: %w", err)
					}
					item.Reason = line.Text(locale)
				}
			case "mentions":
				item.Reason = locale.TrString("inbox.reason.mentioned")
			}
			if activity := agents[issue.ID]; activity.latest != nil && (activity.latest.Kind != "issue" || kind == "agents") && (kind != "decision" || agentReviews[issue.ID] == "") {
				if item.Reason != "" && !strings.HasSuffix(item.Reason, ".") {
					item.Reason += "."
				}
				item.Reason = strings.TrimSpace(item.Reason + " " + activity.event + ".")
			}
			item.Action.URL = httplib.MakeAbsoluteURL(ctx, item.Action.URL)
			group.Items = append(group.Items, item)
			if len(group.Items) == groupLimit {
				break
			}
		}
		group.Count = len(group.Items)
		result.Groups = append(result.Groups, group)
	}
	return result, nil
}

func agentCandidates(since int64) builder.Cond {
	created := builder.In("issue.id", builder.Select("target_id").From("branchroom_agent_action").Where(builder.Eq{"kind": "issue"}))
	recent := builder.Or(builder.Eq{"issue.is_closed": false}, builder.Gte{"issue.updated_unix": since})
	cond := created.And(recent)
	for _, kind := range []string{"comment", "review"} {
		targets := builder.Select(kind+".issue_id").From(kind).InnerJoin("branchroom_agent_action", "branchroom_agent_action.target_id = "+kind+".id").Where(builder.Eq{"branchroom_agent_action.kind": kind}.And(builder.Gte{kind + ".created_unix": since}))
		cond = cond.Or(builder.In("issue.id", targets))
	}
	return cond
}

type agentActivity struct {
	author *branchroom_model.AgentAction
	latest *branchroom_model.AgentAction
	event  string
}

func humanReview() builder.Cond {
	return builder.NotIn("review.id", builder.Select("target_id").From("branchroom_agent_action").Where(builder.Eq{"kind": "review", "as_owner": false}))
}

func loadAgents(ctx context.Context, locale translation.Locale, ids []int64, since int64) (map[int64]agentActivity, error) {
	result := map[int64]agentActivity{}
	if len(ids) == 0 {
		return result, nil
	}
	// actions have no timestamp, so use the immutable comment or review creation time
	for _, kind := range []string{"issue", "comment", "review"} {
		var rows []struct {
			branchroom_model.AgentAction `xorm:"extends"`
			IssueID                      int64
			Type                         int
		}
		targetColumn := kind + ".issue_id"
		cond := builder.NewCond()
		if kind == "issue" {
			targetColumn = "issue.id"
		} else {
			cond = builder.Gte{kind + ".created_unix": since}
		}
		columns := "branchroom_agent_action.*, " + targetColumn + " AS issue_id"
		if kind != "issue" {
			columns += ", " + kind + ".type"
		}
		err := db.GetEngine(ctx).Table("branchroom_agent_action").Select(columns).Join("INNER", kind, "branchroom_agent_action.target_id = "+kind+".id").Where(builder.Eq{"branchroom_agent_action.kind": kind}.And(builder.In(targetColumn, ids), cond)).OrderBy("branchroom_agent_action.id DESC").Limit(candidateLimit).Find(&rows)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			activity := result[row.IssueID]
			action := row.AgentAction
			if kind == "issue" {
				activity.author = &action
			}
			if activity.latest == nil || activity.latest.ID < row.ID {
				activity.latest = &action
				activity.event = agentEvent(locale, &action, row.Type)
			}
			result[row.IssueID] = activity
		}
	}
	return result, nil
}

func agentEvent(locale translation.Locale, action *branchroom_model.AgentAction, actionType int) string {
	event := "updated"
	switch action.Kind {
	case "issue":
		event = "opened"
	case "review":
		switch issues_model.ReviewType(actionType) {
		case issues_model.ReviewTypeApprove:
			event = "approved"
		case issues_model.ReviewTypeReject:
			event = "requested_changes"
		case issues_model.ReviewTypeComment:
			event = "commented"
		default:
			event = "started_review"
		}
	case "comment":
		switch issues_model.CommentType(actionType) {
		case issues_model.CommentTypeComment, issues_model.CommentTypeCode:
			event = "commented"
		// the review's own comment row lands after the review, so it names the event
		case issues_model.CommentTypeReview:
			event = "reviewed"
		case issues_model.CommentTypeLabel:
			event = "updated_labels"
		}
	}
	return locale.TrString("inbox.agent."+event, action.Agent)
}

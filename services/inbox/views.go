// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

func maintainedRepos(doer *user_model.User) builder.Cond {
	return builder.In("issue.repo_id", maintainedRepoIDs(doer))
}

func maintainedRepoIDs(doer *user_model.User) *builder.Builder {
	return writableRepoIDs(doer, unit.TypeCode)
}

func writableIssues(doer *user_model.User) builder.Cond {
	return builder.Or(
		builder.Eq{"issue.is_pull": false}.And(builder.In("issue.repo_id", writableRepoIDs(doer, unit.TypeIssues))),
		builder.Eq{"issue.is_pull": true}.And(builder.In("issue.repo_id", writableRepoIDs(doer, unit.TypePullRequests))),
	)
}

func writableRepoIDs(doer *user_model.User, unitType unit.Type) *builder.Builder {
	cond := builder.NewCond()
	if !doer.IsAdmin {
		unitRepos := builder.Select("repo_id").From("repo_unit").Where(builder.Eq{"type": unitType})
		teams := builder.Select("team_repo.repo_id").From("team_repo").
			InnerJoin("team_user", "team_user.team_id = team_repo.team_id").
			InnerJoin("team", "team.id = team_repo.team_id").
			LeftJoin("team_unit", builder.Expr("team_unit.team_id = team.id AND team_unit.type = ?", unitType)).
			Where(builder.Eq{"team_user.uid": doer.ID}.And(builder.Or(builder.Gte{"team.authorize": perm_model.AccessModeAdmin}, builder.Or(builder.Gte{"team.authorize": perm_model.AccessModeWrite}, builder.Gte{"team_unit.access_mode": perm_model.AccessModeWrite}).And(builder.In("team_repo.repo_id", unitRepos)))))
		collaborators := builder.Select("repo_id").From("collaboration").Where(builder.Eq{"user_id": doer.ID}.And(builder.Or(builder.Gte{"mode": perm_model.AccessModeAdmin}, builder.Gte{"mode": perm_model.AccessModeWrite}.And(builder.In("repo_id", unitRepos)))))
		cond = builder.Or(builder.Eq{"owner_id": doer.ID}, builder.In("id", collaborators), builder.In("id", teams))
	}
	return builder.Select("id").From("repository").Where(cond)
}

// Views are the lists the inbox can show, in the order it shows them
var Views = []string{"needs", "assigned", "waiting", "updates", "triage", "yours", "agents", "mentions", "snoozed", "done"}

// GetView returns the one group a view shows, or util.ErrNotExist for a view the doer doesn't have
func GetView(ctx context.Context, locale translation.Locale, doer *user_model.User, view string) (_ *api.Inbox, err error) {
	result := &api.Inbox{}
	if result.CanTriage, err = canTriage(ctx, doer); err != nil {
		return nil, err
	}
	var group api.InboxGroup
	switch {
	case !slices.Contains(Views, view) || view == "triage" && !result.CanTriage:
		return nil, util.NewNotExistErrorf("unknown or unavailable inbox view")
	case view == "needs":
		group, err = getNeeds(ctx, locale, doer)
	case view == "updates":
		group, err = getUpdates(ctx, locale, doer)
	default:
		var groups *api.Inbox
		if groups, err = get(ctx, locale, doer, view); err == nil {
			group = groups.Groups[0]
		}
	}
	if err != nil {
		return nil, err
	}
	result.Groups = []api.InboxGroup{group}
	return result, nil
}

// GetHome returns the groups that together hold everything open the doer has a part in
func GetHome(ctx context.Context, locale translation.Locale, doer *user_model.User) (*api.Inbox, error) {
	result, err := get(ctx, locale, doer, "decision", "yourturn", "assigned", "waiting")
	if err != nil {
		return nil, err
	}
	if result.CanTriage, err = canTriage(ctx, doer); err != nil {
		return nil, err
	}
	needs, err := finishNeeds(ctx, locale, doer, result.Groups[:2])
	if err != nil {
		return nil, err
	}
	updates, err := getUpdates(ctx, locale, doer)
	if err != nil {
		return nil, err
	}
	assigned := result.Groups[2]
	assigned.Items = slices.DeleteFunc(assigned.Items, func(item api.InboxItem) bool {
		return slices.ContainsFunc(needs.Items, func(other api.InboxItem) bool { return other.ID == item.ID })
	})
	assigned.Count = len(assigned.Items)
	result.Groups = []api.InboxGroup{needs, assigned, result.Groups[3], updates}
	return result, nil
}

func getNeeds(ctx context.Context, locale translation.Locale, doer *user_model.User) (api.InboxGroup, error) {
	result, err := get(ctx, locale, doer, "decision", "yourturn")
	if err != nil {
		return api.InboxGroup{}, err
	}
	return finishNeeds(ctx, locale, doer, result.Groups)
}

func finishNeeds(ctx context.Context, locale translation.Locale, doer *user_model.User, groups []api.InboxGroup) (api.InboxGroup, error) {
	needs, err := addRuns(ctx, locale, doer, needsGroup(groups))
	if err == nil {
		needs, err = addReports(ctx, locale, doer, needs)
	}
	// a token can see less than the header does
	if _, hasToken := user_model.GetDoerTokenScope(doer); err == nil && !hasToken {
		_ = cache.GetCache().PutJSON(needsCountKey(doer.ID), needs.Count, 60)
	}
	return needs, err
}

func needsCountKey(userID int64) string {
	return fmt.Sprintf("inbox-needs-count/%d", userID)
}

// GetNeedsCount counts what needs the user. It runs the whole inbox, so the header reads a copy up to a minute old,
// cleared whenever the user changes inbox state
func GetNeedsCount(ctx context.Context, doer *user_model.User) (int, error) {
	var count int
	if hit, _ := cache.GetCache().GetJSON(needsCountKey(doer.ID), &count); hit {
		return count, nil
	}
	needs, err := getNeeds(ctx, translation.NewLocale("en-US"), doer)
	if err != nil {
		return 0, err
	}
	return needs.Count, nil
}

func needsGroup(groups []api.InboxGroup) api.InboxGroup {
	needs := api.InboxGroup{Kind: "needs", Items: []api.InboxItem{}}
	seen := map[int64]bool{}
	for _, group := range groups {
		for _, item := range group.Items {
			if !seen[item.ID] && len(needs.Items) < groupLimit {
				needs.Items = append(needs.Items, item)
				seen[item.ID] = true
			}
		}
	}
	needs.Count = len(needs.Items)
	return needs
}

func canTriage(ctx context.Context, doer *user_model.User) (bool, error) {
	return db.GetEngine(ctx).Where(builder.In("id", maintainedRepoIDs(doer))).Exist(new(repo_model.Repository))
}

func triageDetails(ctx context.Context, issue *issues_model.Issue, item *api.InboxItem, readiness *pull_service.Readiness) error {
	trust, err := posterTrust(ctx, issue)
	if err != nil {
		return err
	}
	item.Trust = trust
	if !issue.IsPull {
		// issues have no merged-PR history to judge by
		if trust == "first-time contributor" {
			item.Trust = "contributor"
		}
		return nil
	}
	if readiness != nil {
		item.Size, err = pullSize(ctx, issue)
	}
	return err
}

func sizeLabel(lines int) string {
	switch {
	case lines < 10:
		return "XS"
	case lines < 30:
		return "S"
	case lines < 100:
		return "M"
	case lines < 500:
		return "L"
	default:
		return "XL"
	}
}

func triageReason(ctx context.Context, locale translation.Locale, issueID int64) (string, error) {
	var reviewers []struct{ Name string }
	err := db.GetEngine(ctx).Table("review").Select("`user`.name").
		Join("INNER", "user", "`user`.id = review.reviewer_id").
		Where(builder.Eq{"review.issue_id": issueID, "review.type": issues_model.ReviewTypeRequest}).
		OrderBy("`user`.name").Find(&reviewers)
	if err != nil {
		return "", err
	}
	var names []string
	for _, reviewer := range reviewers {
		names = append(names, reviewer.Name)
	}
	var teams []struct{ Name string }
	err = db.GetEngine(ctx).Table("review").Select("team.name").
		Join("INNER", "team", "team.id = review.reviewer_team_id").
		Where(builder.Eq{"review.issue_id": issueID, "review.type": issues_model.ReviewTypeRequest}).
		OrderBy("team.name").Find(&teams)
	if err != nil {
		return "", err
	}
	for _, team := range teams {
		names = append(names, team.Name)
	}
	if len(names) > 0 {
		return locale.TrString("inbox.reason.triage_requested", strings.Join(names, ", ")), nil
	}
	return locale.TrString("inbox.reason.triage_open"), nil
}

const QueueCookie = "inbox_queue"

// Queue returns the items of a view that can be gone through one by one. Runs have no page the queue bar shows on
func Queue(ctx context.Context, locale translation.Locale, doer *user_model.User, view string) ([]api.InboxItem, bool, error) {
	result, err := GetView(ctx, locale, doer, view)
	if errors.Is(err, util.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return slices.DeleteFunc(result.Groups[0].Items, func(item api.InboxItem) bool { return item.ID == 0 }), true, nil
}

func QueueOrder(items []api.InboxItem, skipped []int64) []api.InboxItem {
	ordered := make([]api.InboxItem, 0, len(items))
	for _, item := range items {
		if !slices.Contains(skipped, item.ID) {
			ordered = append(ordered, item)
		}
	}
	for _, id := range skipped {
		if i := slices.IndexFunc(items, func(item api.InboxItem) bool { return item.ID == id }); i >= 0 {
			ordered = append(ordered, items[i])
		}
	}
	return ordered
}

func ParseQueueCookie(value string) (view string, skipped []int64) {
	parts := strings.Split(value, "-")
	for _, part := range parts[1:] {
		if id, err := strconv.ParseInt(part, 10, 64); err == nil && id > 0 && len(skipped) < 50 {
			skipped = append(skipped, id)
		}
	}
	return parts[0], skipped
}

func FormatQueueCookie(view string, skipped []int64) string {
	var value strings.Builder
	value.WriteString(view)
	for _, id := range skipped {
		value.WriteByte('-')
		value.WriteString(strconv.FormatInt(id, 10))
	}
	return value.String()
}

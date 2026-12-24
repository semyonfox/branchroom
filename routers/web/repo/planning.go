// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"

	"xorm.io/builder"
)

const tplPlanning templates.TplName = "user/planning"

var planningSorts = []string{"latest", "oldest", "recentupdate", "priority", "nearduedate"}

// planningMilestone is one name that milestones share across repositories
type planningMilestone struct {
	Name         string
	Open, Closed int
	Due          timeutil.TimeStamp // the earliest one
	Milestones   []*issues_model.Milestone
}

func (m *planningMilestone) Percent() int {
	return m.Closed * 100 / max(m.Open+m.Closed, 1)
}

// planningRepoCond selects the repositories whose issues the user can read.
// SearchRepositoryCondition alone lets in anyone who can read any part of a repository
func planningRepoCond(doer *user_model.User, all bool, repoFilter string) builder.Cond {
	cond := repo_model.SearchRepositoryCondition(repo_model.SearchRepoOptions{
		Actor: doer, OwnerID: util.Iif(all, 0, doer.ID), Private: true, Archived: optional.Some(false), UnitType: unit.TypeIssues,
	})
	if user_model.DoerIsSiteAdminFullAccess(doer) {
		cond = cond.And(repo_model.HasAnyEnabledUnit(unit.TypeIssues))
	} else {
		cond = cond.And(repo_model.AccessibleRepositoryCondition(doer, unit.TypeIssues))
	}
	owner, name, hasOwner := strings.Cut(repoFilter, "/")
	if !hasOwner {
		owner, name = "", owner
	}
	if owner != "" {
		cond = cond.And(db.BuildCaseInsensitiveIn("`repository`.owner_name", []string{owner}))
	}
	if name != "" {
		cond = cond.And(db.BuildCaseInsensitiveLike("`repository`.name", name))
	}
	return cond
}

// Planning shows issues and milestones from every repository the user works in
func Planning(ctx *context.Context) {
	if unit.TypeIssues.UnitGlobalDisabled() {
		ctx.NotFound()
		return
	}
	if ctx.DoerNeedTwoFactorAuth() {
		ctx.Redirect(setting.AppSubURL + "/")
		return
	}
	filters := map[string]string{}
	for _, key := range []string{"q", "repo", "milestone", "assignee", "state", "sort", "scope"} {
		filters[key] = ctx.FormTrim(key)
	}
	if filters["state"] == "" {
		filters["state"] = "open"
	}
	if !slices.Contains(planningSorts, filters["sort"]) {
		filters["sort"] = planningSorts[0]
	}
	views, err := issues_model.ListSavedViews(ctx, 0, ctx.Doer.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	showMilestones := ctx.FormString("view") == "milestones"
	ctx.Data["Title"] = ctx.Tr("planning.title")
	ctx.Data["PageIsPlanning"] = true
	ctx.Data["PlanningFilters"] = filters
	ctx.Data["PlanningSorts"] = planningSorts
	ctx.Data["PlanningViews"] = views
	ctx.Data["ShowPlanningMilestones"] = showMilestones
	ctx.Data["CurrentQuery"] = ctx.Req.URL.RawQuery

	repoCond := planningRepoCond(ctx.Doer, filters["scope"] == "all", filters["repo"])
	if showMilestones {
		preparePlanningMilestones(ctx, repoCond, filters)
	} else {
		preparePlanningTable(ctx, repoCond, filters)
	}
	if ctx.Written() {
		return
	}
	ctx.HTML(http.StatusOK, tplPlanning)
}

func planningIsClosed(state string) optional.Option[bool] {
	switch state {
	case "all":
		return optional.None[bool]()
	case "closed":
		return optional.Some(true)
	}
	return optional.Some(false)
}

func preparePlanningTable(ctx *context.Context, repoCond builder.Cond, filters map[string]string) {
	page := max(ctx.FormInt("page"), 1)
	opts := &issues_model.IssuesOptions{
		RepoCond:   builder.In("issue.repo_id", builder.Select("id").From("repository").Where(repoCond)),
		IsPull:     optional.Some(false),
		IsQuestion: optional.Some(false),
		IsClosed:   planningIsClosed(filters["state"]),
		SortType:   filters["sort"],
		Paginator:  &db.ListOptions{Page: page, PageSize: issueTablePageSize},
	}
	switch filters["assignee"] {
	case "me":
		opts.AssigneeID = strconv.FormatInt(ctx.Doer.ID, 10)
	case "none":
		opts.AssigneeID = "(none)"
	}
	cond := builder.NewCond()
	if filters["q"] != "" {
		cond = cond.And(db.BuildCaseInsensitiveLike("issue.name", filters["q"]))
	}
	if filters["milestone"] != "" {
		cond = cond.And(builder.In("issue.milestone_id", builder.Select("id").From("milestone").Where(db.BuildCaseInsensitiveIn("name", []string{filters["milestone"]}))))
	}
	ids, total, err := issues_model.IssueIDs(ctx, opts, cond)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	issues, err := issues_model.GetIssuesByIDs(ctx, ids, true)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if err := issues.LoadAttributes(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	columns := issueTableColumns(ctx, nil)
	columns = slices.Insert(columns, 1, issueTableColumn{Key: "repo", Name: ctx.Locale.TrString("repository"), Kind: "repo"})
	props := issueTableProps{
		Rows:      []issueTableRow{},
		Columns:   chosenIssueTableColumns(util.IfZero(ctx.FormTrim("columns"), "title,repo,state,assignees,priority,milestone"), columns),
		Available: columns, Choices: map[string][]issueTableChoice{}, Locale: issueTableLocale(ctx), ChoicesPerRepo: true,
	}
	permissions := map[int64]access_model.Permission{}
	labels, milestones, users := map[int64]*issues_model.Label{}, map[int64]*issues_model.Milestone{}, map[int64]*user_model.User{}
	for _, issue := range issues {
		permission, ok := permissions[issue.RepoID]
		if !ok {
			if permission, err = access_model.GetDoerRepoPermission(ctx, issue.Repo, ctx.Doer); err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			permissions[issue.RepoID] = permission
		}
		if !permission.CanRead(unit.TypeIssues) {
			continue
		}
		row := issueTableRow{ID: issue.ID, Index: issue.Index, URL: issue.Link(), Cells: issueTableCells(issue, nil, nil)}
		if row.Cells["repo"], err = issue.Repo.ShownName(ctx); err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if permission.CanWrite(unit.TypeIssues) {
			row.EditURL = issue.Repo.Link() + "/issues/table"
		}
		props.Rows = append(props.Rows, row)
		for _, l := range issue.Labels {
			labels[l.ID] = l
		}
		for _, u := range issue.Assignees {
			users[u.ID] = u
		}
		if issue.Milestone != nil {
			milestones[issue.MilestoneID] = issue.Milestone
		}
	}
	addFixedIssueTableChoices(ctx, props.Choices)
	addIssueTableChoices(ctx, props.Choices, util.ValuesOfMap(labels), util.ValuesOfMap(milestones), util.ValuesOfMap(users))
	ctx.Data["IssueTableProps"] = props
	ctx.Data["PlanningColumns"] = strings.Join(props.Columns, ",")
	ctx.Data["PlanningTotal"] = total
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(total).PerPageLimit(issueTablePageSize).CurPage(page).Build()
}

func preparePlanningMilestones(ctx *context.Context, repoCond builder.Cond, filters map[string]string) {
	list, err := db.Find[issues_model.Milestone](ctx, issues_model.FindMilestoneOptions{RepoCond: repoCond, IsClosed: planningIsClosed(filters["state"]), Name: filters["q"]})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	repoIDs := make([]int64, 0, len(list))
	for _, m := range list {
		repoIDs = append(repoIDs, m.RepoID)
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, repoIDs)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["PlanningMilestones"] = groupPlanningMilestones(list, repos)
}

// groupPlanningMilestones puts milestones of the same name together, the nearest due date first
func groupPlanningMilestones(list []*issues_model.Milestone, repos map[int64]*repo_model.Repository) []*planningMilestone {
	byName := map[string]*planningMilestone{}
	var groups []*planningMilestone
	for _, m := range list {
		if m.Repo = repos[m.RepoID]; m.Repo == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(m.Name))
		group := byName[key]
		if group == nil {
			group = &planningMilestone{Name: m.Name}
			byName[key] = group
			groups = append(groups, group)
		}
		group.Milestones = append(group.Milestones, m)
		group.Open += m.NumOpenIssues
		group.Closed += m.NumClosedIssues
		if m.DeadlineUnix > 0 && (group.Due == 0 || m.DeadlineUnix < group.Due) {
			group.Due = m.DeadlineUnix
		}
	}
	slices.SortStableFunc(groups, func(a, b *planningMilestone) int {
		if (a.Due == 0) != (b.Due == 0) {
			return util.Iif(a.Due == 0, 1, -1)
		}
		if a.Due != b.Due {
			return util.Iif(a.Due < b.Due, -1, 1)
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return groups
}

func planningURL(query string) string {
	return setting.AppSubURL + "/planning" + util.Iif(query == "", "", "?"+query)
}

// CreatePlanningView saves the current filters. A view across repositories has no repository, so only its owner sees it
func CreatePlanningView(ctx *context.Context) {
	view := &issues_model.SavedView{UserID: ctx.Doer.ID, Name: ctx.FormString("name"), Query: ctx.FormString("query"), ViewType: "table"}
	if err := issues_model.CreateSavedView(ctx, view); err != nil {
		if msg, _ := util.ErrorUnwrapForUser(err, ctx.Locale); msg != "" {
			ctx.Flash.Error(msg)
		} else {
			ctx.ServerErrorAuto(err)
			return
		}
	}
	ctx.Redirect(planningURL(view.Query))
}

func DeletePlanningView(ctx *context.Context) {
	view, err := issues_model.GetSavedViewByID(ctx, ctx.PathParamInt64("id"))
	if err == nil && (view.RepoID != 0 || view.UserID != ctx.Doer.ID) {
		err = issues_model.ErrSavedViewNotExist
	}
	if err == nil {
		err = issues_model.DeleteSavedView(ctx, view.ID)
	}
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(planningURL(""))
}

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
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
)

// issueTablePageSize is also how many rows one edit may change
const issueTablePageSize = 100

var issueTableBaseColumns = []string{"title", "state", "assignees", "priority", "labels", "milestone"}

type issueTableColumn struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Options []string `json:"options,omitempty"`
}

type issueTableRow struct {
	ID    int64  `json:"id"`
	Index int64  `json:"index"`
	URL   string `json:"url"`
	// cells hold each column's value in the form the edit endpoint compares and accepts
	Cells map[string]string `json:"cells"`
	// EditURL is empty when the user can't edit the row
	EditURL string `json:"editUrl,omitempty"`
}

type issueTableChoice struct {
	Value string `json:"value"`
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
	Image string `json:"image,omitempty"`
}

type issueTableProps struct {
	Rows      []issueTableRow               `json:"rows"`
	Columns   []string                      `json:"columns"`
	Available []issueTableColumn            `json:"available"`
	Choices   map[string][]issueTableChoice `json:"choices"`
	Locale    map[string]string             `json:"locale"`
	// ChoicesPerRepo is set when Choices only names what the rows use, and each row's EditURL lists what it can be set to
	ChoicesPerRepo bool `json:"choicesPerRepo,omitempty"`
}

func issueTableFieldKey(f *issues_model.IssueField) string {
	return "field." + strconv.FormatInt(f.ID, 10)
}

// issueTableCells encodes the issue's values. Lists are sorted so the same set always compares equal.
func issueTableCells(issue *issues_model.Issue, fields []*issues_model.IssueField, values map[int64]*issues_model.IssueFieldValue) map[string]string {
	assignees := make([]string, 0, len(issue.Assignees))
	for _, a := range issue.Assignees {
		assignees = append(assignees, a.Name)
	}
	slices.SortFunc(assignees, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	labels := make([]int64, 0, len(issue.Labels))
	for _, l := range issue.Labels {
		labels = append(labels, l.ID)
	}
	slices.Sort(labels)
	labelText := make([]string, len(labels))
	for i, id := range labels {
		labelText[i] = strconv.FormatInt(id, 10)
	}
	cells := map[string]string{
		"title":     issue.Title,
		"state":     string(issue.State()),
		"assignees": strings.Join(assignees, ","),
		"priority":  strconv.Itoa(issue.Priority),
		"labels":    strings.Join(labelText, ","),
		"milestone": strconv.FormatInt(issue.MilestoneID, 10),
	}
	for _, f := range fields {
		cells[issueTableFieldKey(f)] = f.FormatValue(values[f.ID])
	}
	return cells
}

func issueTableColumns(ctx *context.Context, fields []*issues_model.IssueField) []issueTableColumn {
	cols := []issueTableColumn{
		{Key: "title", Name: ctx.Locale.TrString("repo.issues.table.title"), Kind: "text"},
		{Key: "state", Name: ctx.Locale.TrString("repo.issues.table.state"), Kind: "state"},
		{Key: "assignees", Name: ctx.Locale.TrString("repo.issues.table.assignees"), Kind: "users"},
		{Key: "priority", Name: ctx.Locale.TrString("repo.issues.priority"), Kind: "priority"},
		{Key: "labels", Name: ctx.Locale.TrString("repo.issues.table.labels"), Kind: "labels"},
		{Key: "milestone", Name: ctx.Locale.TrString("repo.issues.table.milestone"), Kind: "milestone"},
	}
	for _, f := range fields {
		col := issueTableColumn{Key: issueTableFieldKey(f), Name: f.Name, Kind: string(f.Kind)}
		for _, o := range f.Options {
			col.Options = append(col.Options, o.Name)
		}
		cols = append(cols, col)
	}
	return cols
}

// chosenIssueTableColumns keeps the requested known columns in order, title always first
func chosenIssueTableColumns(raw string, available []issueTableColumn) []string {
	known := make(map[string]bool, len(available))
	for _, c := range available {
		known[c.Key] = true
	}
	chosen := []string{"title"}
	for key := range strings.SplitSeq(raw, ",") {
		key = strings.TrimSpace(key)
		if known[key] && !slices.Contains(chosen, key) {
			chosen = append(chosen, key)
		}
	}
	if len(chosen) == 1 && strings.TrimSpace(raw) == "" {
		return issueTableBaseColumns
	}
	return chosen
}

func prepareIssueTable(ctx *context.Context) {
	issues, _ := ctx.Data["Issues"].(issues_model.IssueList)
	fields, _ := ctx.Data["IssueFields"].([]*issues_model.IssueField)
	ids := make([]int64, len(issues))
	for i, iss := range issues {
		ids[i] = iss.ID
	}
	values, err := issues_model.GetIssueFieldValues(ctx, ids)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	available := issueTableColumns(ctx, fields)
	props := issueTableProps{
		Columns:   chosenIssueTableColumns(ctx.FormString("columns"), available),
		Available: available,
		Choices:   map[string][]issueTableChoice{},
		Locale:    issueTableLocale(ctx),
	}
	editURL := util.Iif(ctx.Data["CanWriteIssuesOrPulls"] == true, ctx.Repo.RepoLink+"/issues/table", "")
	for _, iss := range issues {
		props.Rows = append(props.Rows, issueTableRow{ID: iss.ID, Index: iss.Index, URL: iss.Link(), Cells: issueTableCells(iss, fields, values[iss.ID]), EditURL: editURL})
	}
	addFixedIssueTableChoices(ctx, props.Choices)
	labels, _ := ctx.Data["Labels"].([]*issues_model.Label)
	openMilestones, _ := ctx.Data["OpenMilestones"].(issues_model.MilestoneList)
	closedMilestones, _ := ctx.Data["ClosedMilestones"].(issues_model.MilestoneList)
	users, _ := ctx.Data["Assignees"].([]*user_model.User)
	addIssueTableChoices(ctx, props.Choices, labels, slices.Concat(openMilestones, closedMilestones), users)
	ctx.Data["IssueTableProps"] = props
}

func addFixedIssueTableChoices(ctx *context.Context, choices map[string][]issueTableChoice) {
	choices["state"] = []issueTableChoice{
		{Value: "open", Name: ctx.Locale.TrString("repo.issues.open_title")},
		{Value: "closed", Name: ctx.Locale.TrString("repo.issues.closed_title")},
	}
	for p := issues_model.PriorityNone; p <= issues_model.PriorityUrgent; p++ {
		choices["priority"] = append(choices["priority"], issueTableChoice{Value: strconv.Itoa(p), Name: ctx.Locale.TrString("repo.issues.priority_" + issues_model.PriorityName(p))})
	}
}

func addIssueTableChoices(ctx *context.Context, choices map[string][]issueTableChoice, labels []*issues_model.Label, milestones []*issues_model.Milestone, users []*user_model.User) {
	for _, l := range labels {
		choices["labels"] = append(choices["labels"], issueTableChoice{Value: strconv.FormatInt(l.ID, 10), Name: l.Name, Color: l.Color})
	}
	choices["milestone"] = []issueTableChoice{{Value: "0", Name: ctx.Locale.TrString("repo.issues.new.no_milestone")}}
	for _, m := range milestones {
		choices["milestone"] = append(choices["milestone"], issueTableChoice{Value: strconv.FormatInt(m.ID, 10), Name: m.Name})
	}
	for _, u := range users {
		choices["assignees"] = append(choices["assignees"], issueTableChoice{Value: u.Name, Name: u.GetDisplayName(), Image: u.AvatarLinkWithSize(ctx, 40)})
	}
}

// IssueTableChoices lists what this repository's issues can be set to, for a table with rows from several repositories
func IssueTableChoices(ctx *context.Context) {
	repo := ctx.Repo.Repository
	labels, err := issues_model.GetLabelsByRepoID(ctx, repo.ID, "", db.ListOptions{})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if repo.Owner.IsOrganization() {
		orgLabels, err := issues_model.GetLabelsByOrgID(ctx, repo.OwnerID, "", db.ListOptions{})
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		labels = append(labels, orgLabels...)
	}
	labels = slices.DeleteFunc(labels, (*issues_model.Label).IsArchived)
	milestones, err := db.Find[issues_model.Milestone](ctx, issues_model.FindMilestoneOptions{RepoID: repo.ID, SortType: "name"})
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	users, err := repo_model.GetRepoAssignees(ctx, repo)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	choices := map[string][]issueTableChoice{"labels": {}, "assignees": {}}
	addIssueTableChoices(ctx, choices, labels, milestones, users)
	ctx.JSON(http.StatusOK, choices)
}

func issueTableLocale(ctx *context.Context) map[string]string {
	out := make(map[string]string)
	for _, key := range []string{"columns", "move_up", "move_down", "selected", "edit_selected", "conflict", "saved", "none", "help", "select_row", "select_all"} {
		out[key] = ctx.Locale.TrString("repo.issues.table." + key)
	}
	return out
}

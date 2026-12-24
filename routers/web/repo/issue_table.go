// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"slices"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/services/context"
)

var issueTableBaseColumns = []string{"title", "state", "assignees", "priority", "labels", "milestone"}

type issueTableColumn struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Options []string `json:"options,omitempty"`
}

type issueTableRow struct {
	Index int64  `json:"index"`
	URL   string `json:"url"`
	// cells hold each column's value in the form the edit endpoint compares and accepts
	Cells map[string]string `json:"cells"`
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
	CanWrite  bool                          `json:"canWrite"`
	EditURL   string                        `json:"editUrl"`
	Locale    map[string]string             `json:"locale"`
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
		CanWrite:  ctx.Data["CanWriteIssuesOrPulls"] == true,
		EditURL:   ctx.Repo.RepoLink + "/issues/table",
		Locale:    issueTableLocale(ctx),
	}
	for _, iss := range issues {
		props.Rows = append(props.Rows, issueTableRow{Index: iss.Index, URL: iss.Link(), Cells: issueTableCells(iss, fields, values[iss.ID])})
	}
	props.Choices["state"] = []issueTableChoice{
		{Value: "open", Name: ctx.Locale.TrString("repo.issues.open_title")},
		{Value: "closed", Name: ctx.Locale.TrString("repo.issues.closed_title")},
	}
	for p := issues_model.PriorityNone; p <= issues_model.PriorityUrgent; p++ {
		props.Choices["priority"] = append(props.Choices["priority"], issueTableChoice{Value: strconv.Itoa(p), Name: ctx.Locale.TrString("repo.issues.priority_" + issues_model.PriorityName(p))})
	}
	if labels, ok := ctx.Data["Labels"].([]*issues_model.Label); ok {
		for _, l := range labels {
			props.Choices["labels"] = append(props.Choices["labels"], issueTableChoice{Value: strconv.FormatInt(l.ID, 10), Name: l.Name, Color: l.Color})
		}
	}
	props.Choices["milestone"] = []issueTableChoice{{Value: "0", Name: ctx.Locale.TrString("repo.issues.new.no_milestone")}}
	for _, key := range []string{"OpenMilestones", "ClosedMilestones"} {
		if ms, ok := ctx.Data[key].(issues_model.MilestoneList); ok {
			for _, m := range ms {
				props.Choices["milestone"] = append(props.Choices["milestone"], issueTableChoice{Value: strconv.FormatInt(m.ID, 10), Name: m.Name})
			}
		}
	}
	if users, ok := ctx.Data["Assignees"].([]*user_model.User); ok {
		for _, u := range users {
			props.Choices["assignees"] = append(props.Choices["assignees"], issueTableChoice{Value: u.Name, Name: u.GetDisplayName(), Image: u.AvatarLinkWithSize(ctx, 40)})
		}
	}
	ctx.Data["IssueTableProps"] = props
}

func issueTableLocale(ctx *context.Context) map[string]string {
	out := make(map[string]string)
	for _, key := range []string{"columns", "move_up", "move_down", "selected", "edit_selected", "conflict", "saved", "none", "help", "select_row", "select_all"} {
		out[key] = ctx.Locale.TrString("repo.issues.table." + key)
	}
	return out
}

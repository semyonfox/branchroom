// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"math"
	"sort"
	"time"

	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
)

type ProjectTimelineRow struct {
	Issue      *issues_model.Issue
	ColumnName string
	DueDate    string
	LeftPct    float64
	WidthPct   float64
	IsOverdue  bool
}

type ProjectTimelineData struct {
	StartLabel  string
	EndLabel    string
	TodayPct    float64
	ShowToday   bool
	Scheduled   []ProjectTimelineRow
	Unscheduled []*issues_model.Issue
}

func buildProjectTimeline(columns []*project_model.Column, issuesMap map[int64]issues_model.IssueList, metaMap map[int64]*issues_model.IssueTaskMeta) *ProjectTimelineData {
	now := time.Now().UTC()
	var scheduled []*issues_model.Issue
	colNameByIssue := make(map[int64]string)
	var unscheduled []*issues_model.Issue

	for _, col := range columns {
		for _, iss := range issuesMap[col.ID] {
			colNameByIssue[iss.ID] = col.Title
			if iss.DeadlineUnix != 0 {
				scheduled = append(scheduled, iss)
			} else {
				unscheduled = append(unscheduled, iss)
			}
		}
	}

	data := &ProjectTimelineData{Unscheduled: unscheduled}
	if len(scheduled) == 0 {
		return data
	}

	sort.Slice(scheduled, func(i, j int) bool {
		if scheduled[i].DeadlineUnix == scheduled[j].DeadlineUnix {
			return scheduled[i].Priority > scheduled[j].Priority
		}
		return scheduled[i].DeadlineUnix < scheduled[j].DeadlineUnix
	})

	minStart := now.AddDate(0, 0, -3)
	maxEnd := now.AddDate(0, 0, 14)
	for _, iss := range scheduled {
		due := iss.DeadlineUnix.AsTime().UTC()
		start := iss.CreatedUnix.AsTime().UTC()
		if meta := metaMap[iss.ID]; meta != nil && meta.StartUnix != 0 {
			start = meta.StartUnix.AsTime().UTC()
		} else if due.Sub(start) > 60*24*time.Hour {
			start = due.AddDate(0, 0, -14)
		}
		if start.Before(minStart) {
			minStart = start
		}
		if due.After(maxEnd) {
			maxEnd = due
		}
	}
	minStart = minStart.AddDate(0, 0, -1)
	maxEnd = maxEnd.AddDate(0, 0, 2)
	span := maxEnd.Sub(minStart).Seconds()
	if span <= 0 {
		span = 1
	}

	data.StartLabel = minStart.Format("Jan 2")
	data.EndLabel = maxEnd.Format("Jan 2")
	if !now.Before(minStart) && !now.After(maxEnd) {
		data.ShowToday = true
		data.TodayPct = clampPct(now.Sub(minStart).Seconds() / span * 100)
	}

	data.Scheduled = make([]ProjectTimelineRow, 0, len(scheduled))
	for _, iss := range scheduled {
		due := iss.DeadlineUnix.AsTime().UTC()
		start := iss.CreatedUnix.AsTime().UTC()
		if meta := metaMap[iss.ID]; meta != nil && meta.StartUnix != 0 {
			start = meta.StartUnix.AsTime().UTC()
		} else if due.Sub(start) > 60*24*time.Hour || start.After(due) {
			start = due.AddDate(0, 0, -7)
		}
		if start.Before(minStart) {
			start = minStart
		}
		left := clampPct(start.Sub(minStart).Seconds() / span * 100)
		right := clampPct(due.Sub(minStart).Seconds() / span * 100)
		width := math.Max(right-left, 4)
		if left+width > 100 {
			left = math.Max(0, 100-width)
		}
		data.Scheduled = append(data.Scheduled, ProjectTimelineRow{
			Issue:      iss,
			ColumnName: colNameByIssue[iss.ID],
			DueDate:    due.Format("2006-01-02"),
			LeftPct:    math.Round(left*10) / 10,
			WidthPct:   math.Round(width*10) / 10,
			IsOverdue:  !iss.IsClosed && due.Before(now),
		})
	}
	return data
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

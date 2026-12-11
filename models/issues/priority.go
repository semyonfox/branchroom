// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/models/db"
)

const (
	PriorityNone   = 0
	PriorityLow    = 1
	PriorityMedium = 2
	PriorityHigh   = 3
	PriorityUrgent = 4
)

// ValidPriority reports whether p is a supported issue priority level.
func ValidPriority(p int) bool {
	return p >= PriorityNone && p <= PriorityUrgent
}

// PriorityName returns the lowercase canonical name for a priority level.
func PriorityName(p int) string {
	switch p {
	case PriorityLow:
		return "low"
	case PriorityMedium:
		return "medium"
	case PriorityHigh:
		return "high"
	case PriorityUrgent:
		return "urgent"
	default:
		return "none"
	}
}

// ParsePriority parses a priority name, shorthand (p0-p4), or integer string.
func ParsePriority(raw string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "none", "0", "p0":
		return PriorityNone, true
	case "low", "1", "p4":
		return PriorityLow, true
	case "medium", "med", "2", "p3":
		return PriorityMedium, true
	case "high", "3", "p2":
		return PriorityHigh, true
	case "urgent", "critical", "4", "p1":
		return PriorityUrgent, true
	default:
		return PriorityNone, false
	}
}

// PriorityName returns the lowercase canonical name for this issue's priority.
func (issue *Issue) PriorityName() string {
	return PriorityName(issue.Priority)
}

// UpdateIssuePriority persists a validated priority level on an issue.
func UpdateIssuePriority(ctx context.Context, issue *Issue, priority int) error {
	if !ValidPriority(priority) {
		return fmt.Errorf("UpdateIssuePriority: invalid priority %d", priority)
	}
	issue.Priority = priority
	_, err := db.GetEngine(ctx).ID(issue.ID).Cols("priority").Update(issue)
	return err
}

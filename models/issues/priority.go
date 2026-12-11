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

func ValidPriority(p int) bool {
	return p >= PriorityNone && p <= PriorityUrgent
}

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

func (issue *Issue) PriorityName() string {
	return PriorityName(issue.Priority)
}

func UpdateIssuePriority(ctx context.Context, issue *Issue, priority int) error {
	if !ValidPriority(priority) {
		return fmt.Errorf("UpdateIssuePriority: invalid priority %d", priority)
	}
	issue.Priority = priority
	_, err := db.GetEngine(ctx).ID(issue.ID).Cols("priority").Update(issue)
	return err
}

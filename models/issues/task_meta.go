// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

type IssueTaskMeta struct {
	IssueID     int64              `xorm:"pk"`
	IssueType   string             `xorm:"VARCHAR(32) INDEX NOT NULL DEFAULT ''"`
	StartUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	RecurRule   string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func init() {
	db.RegisterModel(new(IssueTaskMeta))
}

var issueTypes = []string{"bug", "feature", "task", "epic", "chore"}

func ValidIssueType(t string) bool {
	t = NormalizeIssueType(t)
	return t == "" || slices.Contains(issueTypes, t)
}

func NormalizeIssueType(t string) string {
	return strings.ToLower(strings.TrimSpace(t))
}

func ValidRecurRule(r string) bool {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "", "daily", "weekly", "biweekly", "monthly":
		return true
	default:
		return false
	}
}

func NormalizeRecurRule(r string) string {
	return strings.ToLower(strings.TrimSpace(r))
}

func NextRecurDeadline(base time.Time, rule string) time.Time {
	if base.IsZero() {
		base = time.Now().UTC()
	}
	switch NormalizeRecurRule(rule) {
	case "daily":
		return base.AddDate(0, 0, 1)
	case "weekly":
		return base.AddDate(0, 0, 7)
	case "biweekly":
		return base.AddDate(0, 0, 14)
	case "monthly":
		return base.AddDate(0, 1, 0)
	default:
		return base
	}
}

func GetIssueTaskMeta(ctx context.Context, issueID int64) (*IssueTaskMeta, error) {
	m := new(IssueTaskMeta)
	has, err := db.GetEngine(ctx).ID(issueID).Get(m)
	if err != nil {
		return nil, fmt.Errorf("GetIssueTaskMeta: %w", err)
	}
	if !has {
		return &IssueTaskMeta{IssueID: issueID}, nil
	}
	return m, nil
}

func GetIssueTaskMetaMap(ctx context.Context, issueIDs []int64) (map[int64]*IssueTaskMeta, error) {
	res := make(map[int64]*IssueTaskMeta)
	if len(issueIDs) == 0 {
		return res, nil
	}
	var rows []*IssueTaskMeta
	if err := db.GetEngine(ctx).Where(builder.In("issue_id", issueIDs)).Find(&rows); err != nil {
		return nil, fmt.Errorf("GetIssueTaskMetaMap: %w", err)
	}
	for _, r := range rows {
		res[r.IssueID] = r
	}
	return res, nil
}

func (meta *IssueTaskMeta) SetFields(issueType, recurRule, startDate *string) error {
	if issueType != nil {
		meta.IssueType = *issueType
	}
	if recurRule != nil {
		meta.RecurRule = *recurRule
	}
	if startDate != nil {
		meta.StartUnix = 0
		if raw := strings.TrimSpace(*startDate); raw != "" {
			var date time.Time
			var err error
			for _, layout := range []string{time.DateOnly, time.DateTime, time.RFC3339} {
				if date, err = time.Parse(layout, raw); err == nil {
					break
				}
			}
			if err != nil {
				return util.NewInvalidArgumentErrorf("invalid start date %q", raw)
			}
			meta.StartUnix = timeutil.TimeStamp(time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC).Unix())
		}
	}
	return meta.validate()
}

func (meta *IssueTaskMeta) validate() error {
	meta.IssueType = NormalizeIssueType(meta.IssueType)
	meta.RecurRule = NormalizeRecurRule(meta.RecurRule)
	if !ValidIssueType(meta.IssueType) {
		return util.NewInvalidArgumentErrorf("invalid issue type %q", meta.IssueType)
	}
	if !ValidRecurRule(meta.RecurRule) {
		return util.NewInvalidArgumentErrorf("invalid recurrence rule %q", meta.RecurRule)
	}
	return nil
}

func (meta *IssueTaskMeta) IsEmpty() bool {
	return meta.IssueType == "" && meta.StartUnix == 0 && meta.RecurRule == ""
}

func UpsertIssueTaskMeta(ctx context.Context, meta *IssueTaskMeta) error {
	if err := meta.validate(); err != nil {
		return err
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		e := db.GetEngine(ctx)
		if meta.IsEmpty() {
			_, err := e.ID(meta.IssueID).Delete(new(IssueTaskMeta))
			return err
		}
		has, err := e.ID(meta.IssueID).Exist(new(IssueTaskMeta))
		if err != nil {
			return fmt.Errorf("UpsertIssueTaskMeta: %w", err)
		}
		if has {
			_, err = e.ID(meta.IssueID).Cols("issue_type", "start_unix", "recur_rule", "updated_unix").Update(meta)
			return err
		}
		return db.Insert(ctx, meta)
	})
}

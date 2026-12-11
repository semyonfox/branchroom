// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

const MaxSubIssueDepth = 8

// IssueSubIssue links a child issue under a single parent issue.
type IssueSubIssue struct {
	ID          int64              `xorm:"pk autoincr"`
	ParentID    int64              `xorm:"INDEX NOT NULL"`
	ChildID     int64              `xorm:"UNIQUE NOT NULL"`
	Position    int                `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func init() {
	db.RegisterModel(new(IssueSubIssue))
}

// SubIssueSummary holds aggregate completion counts for a parent issue.
type SubIssueSummary struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
}

var (
	ErrSubIssueCycle       = util.NewInvalidArgumentErrorf("sub-issue link would create a cycle")
	ErrSubIssueDepthLimit  = util.NewInvalidArgumentErrorf("sub-issue hierarchy exceeds maximum depth of %d", MaxSubIssueDepth)
	ErrSubIssueAlreadyLink = util.NewAlreadyExistErrorf("issue already has a parent")
	ErrSubIssueNotExist    = util.NewNotExistErrorf("sub-issue link does not exist")
)

// AddSubIssue attaches child under parent, enforcing tree invariants and max depth.
func AddSubIssue(ctx context.Context, parentID, childID int64) error {
	if parentID <= 0 || childID <= 0 {
		return util.NewInvalidArgumentErrorf("invalid parent or child issue id")
	}
	if parentID == childID {
		return ErrSubIssueCycle
	}

	return db.WithTx(ctx, func(ctx context.Context) error {
		e := db.GetEngine(ctx)

		exists, err := e.Where(builder.Eq{"child_id": childID}).Exist(new(IssueSubIssue))
		if err != nil {
			return fmt.Errorf("AddSubIssue: %w", err)
		}
		if exists {
			return ErrSubIssueAlreadyLink
		}

		// walk ancestors of parentID to detect cycles and enforce depth
		depth := 1
		cur := parentID
		for depth <= MaxSubIssueDepth {
			var link IssueSubIssue
			has, err := e.Where(builder.Eq{"child_id": cur}).Get(&link)
			if err != nil {
				return fmt.Errorf("AddSubIssue: %w", err)
			}
			if !has {
				break
			}
			if link.ParentID == childID {
				return ErrSubIssueCycle
			}
			cur = link.ParentID
			depth++
		}
		if depth > MaxSubIssueDepth {
			return ErrSubIssueDepthLimit
		}

		// check child's own subtree height so total depth stays within MaxSubIssueDepth
		childHeight, err := subtreeDepth(ctx, childID, MaxSubIssueDepth-depth+1)
		if err != nil {
			return fmt.Errorf("AddSubIssue: %w", err)
		}
		if depth+childHeight > MaxSubIssueDepth {
			return ErrSubIssueDepthLimit
		}

		var maxPos struct{ MaxPos int }
		if _, err := e.Table("issue_sub_issue").Select("COALESCE(MAX(position), 0) AS max_pos").Where(builder.Eq{"parent_id": parentID}).Get(&maxPos); err != nil {
			return fmt.Errorf("AddSubIssue: %w", err)
		}

		return db.Insert(ctx, &IssueSubIssue{
			ParentID: parentID,
			ChildID:  childID,
			Position: maxPos.MaxPos + 1,
		})
	})
}

func subtreeDepth(ctx context.Context, rootID int64, limit int) (int, error) {
	frontier := []int64{rootID}
	height := 0
	for len(frontier) > 0 {
		var next []int64
		if err := db.GetEngine(ctx).Table("issue_sub_issue").Select("child_id").Where(builder.In("parent_id", frontier)).Find(&next); err != nil {
			return 0, err
		}
		if len(next) == 0 {
			break
		}
		height++
		if height > limit {
			return height, nil
		}
		frontier = next
	}
	return height, nil
}

// RemoveSubIssue detaches a child issue from its parent.
func RemoveSubIssue(ctx context.Context, parentID, childID int64) error {
	deleted, err := db.GetEngine(ctx).Where(builder.Eq{"parent_id": parentID, "child_id": childID}).Delete(new(IssueSubIssue))
	if err != nil {
		return fmt.Errorf("RemoveSubIssue: %w", err)
	}
	if deleted == 0 {
		return ErrSubIssueNotExist
	}
	return nil
}

// GetSubIssues returns ordered child issues for a parent issue.
func GetSubIssues(ctx context.Context, parentID int64) (IssueList, error) {
	var links []IssueSubIssue
	if err := db.GetEngine(ctx).Where(builder.Eq{"parent_id": parentID}).OrderBy("position ASC, id ASC").Find(&links); err != nil {
		return nil, fmt.Errorf("GetSubIssues: %w", err)
	}
	if len(links) == 0 {
		return nil, nil
	}
	ids := make([]int64, len(links))
	for i, l := range links {
		ids[i] = l.ChildID
	}
	list, err := GetIssuesByIDs(ctx, ids, true)
	if err != nil {
		return nil, fmt.Errorf("GetSubIssues: %w", err)
	}
	byID := make(map[int64]*Issue, len(list))
	for _, iss := range list {
		byID[iss.ID] = iss
	}
	ordered := make(IssueList, 0, len(links))
	for _, l := range links {
		if iss, ok := byID[l.ChildID]; ok {
			ordered = append(ordered, iss)
		}
	}
	if _, err := ordered.LoadRepositories(ctx); err != nil {
		return nil, fmt.Errorf("GetSubIssues: %w", err)
	}
	return ordered, nil
}

// GetParentIssue returns the parent issue of childID, or nil if it has none.
func GetParentIssue(ctx context.Context, childID int64) (*Issue, error) {
	var link IssueSubIssue
	has, err := db.GetEngine(ctx).Where(builder.Eq{"child_id": childID}).Get(&link)
	if err != nil {
		return nil, fmt.Errorf("GetParentIssue: %w", err)
	}
	if !has {
		return nil, nil
	}
	parent, err := GetIssueByID(ctx, link.ParentID)
	if err != nil {
		if IsErrIssueNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("GetParentIssue: %w", err)
	}
	if err := parent.LoadRepo(ctx); err != nil {
		return nil, fmt.Errorf("GetParentIssue: %w", err)
	}
	return parent, nil
}

// GetSubIssueSummaries returns total and completed child counts for the given parent issue IDs in one query.
func GetSubIssueSummaries(ctx context.Context, parentIDs []int64) (map[int64]SubIssueSummary, error) {
	res := make(map[int64]SubIssueSummary)
	if len(parentIDs) == 0 {
		return res, nil
	}
	var rows []struct {
		ParentID  int64 `xorm:"parent_id"`
		Total     int   `xorm:"total"`
		Completed int   `xorm:"completed"`
	}
	err := db.GetEngine(ctx).Table("issue_sub_issue").
		Select("issue_sub_issue.parent_id, COUNT(*) AS total, SUM(CASE WHEN issue.is_closed THEN 1 ELSE 0 END) AS completed").
		Join("INNER", "issue", "issue.id = issue_sub_issue.child_id").
		Where(builder.In("issue_sub_issue.parent_id", parentIDs)).
		GroupBy("issue_sub_issue.parent_id").
		Find(&rows)
	if err != nil {
		return nil, fmt.Errorf("GetSubIssueSummaries: %w", err)
	}
	for _, r := range rows {
		res[r.ParentID] = SubIssueSummary{Total: r.Total, Completed: r.Completed}
	}
	return res, nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// CountMergeQueueFailures looks at the newest pull requests a branch's merge queue finished with in the last 30 days
// and counts those removed for failed checks. Ones that left for another reason say nothing about how often checks fail.
func CountMergeQueueFailures(ctx context.Context, repoID int64, branch string, limit int) (failed, total int, err error) {
	type outcome struct {
		Unix   timeutil.TimeStamp
		Failed bool
	}
	since := timeutil.TimeStampNow().AddDuration(-30 * 24 * time.Hour)
	const queued = "EXISTS (SELECT 1 FROM comment added WHERE added.issue_id = pull_request.issue_id AND added.type = ?)"

	var merged []timeutil.TimeStamp
	if err := db.GetEngine(ctx).Table("pull_request").Cols("merged_unix").
		Where("base_repo_id = ? AND base_branch = ? AND has_merged = ? AND merged_unix >= ?", repoID, branch, true, since).
		And(queued, CommentTypePRAddedToMergeQueue).
		Desc("merged_unix").Limit(limit).Find(&merged); err != nil {
		return 0, 0, fmt.Errorf("CountMergeQueueFailures: %w", err)
	}
	var removed []*Comment
	if err := db.GetEngine(ctx).Table("comment").Select("comment.created_unix, comment.content").
		Join("INNER", "pull_request", "pull_request.issue_id = comment.issue_id").
		Where("pull_request.base_repo_id = ? AND pull_request.base_branch = ? AND comment.type = ? AND comment.created_unix >= ?", repoID, branch, CommentTypePRRemovedFromMergeQueue, since).
		Desc("comment.created_unix").Limit(4 * limit).Find(&removed); err != nil {
		return 0, 0, fmt.Errorf("CountMergeQueueFailures: %w", err)
	}
	outcomes := make([]outcome, 0, len(merged)+len(removed))
	for _, unix := range merged {
		outcomes = append(outcomes, outcome{Unix: unix})
	}
	for _, comment := range removed {
		if comment.Content == string(MergeQueueRemovedChecksFailed) {
			outcomes = append(outcomes, outcome{Unix: comment.CreatedUnix, Failed: true})
		}
	}
	slices.SortFunc(outcomes, func(a, b outcome) int { return cmp.Compare(b.Unix, a.Unix) })
	outcomes = outcomes[:min(len(outcomes), limit)]
	for _, o := range outcomes {
		if o.Failed {
			failed++
		}
	}
	return failed, len(outcomes), nil
}

// GetMergeQueueRemoval returns the comment that took a pull request out of the merge queue,
// or nil once it was queued again, pushed to or pointed at another branch
func GetMergeQueueRemoval(ctx context.Context, issueID int64) (*Comment, error) {
	var newest []*Comment
	if err := db.GetEngine(ctx).Where("issue_id = ?", issueID).
		In("type", CommentTypePRAddedToMergeQueue, CommentTypePRRemovedFromMergeQueue, CommentTypePullRequestPush, CommentTypeChangeTargetBranch).
		Desc("id").Limit(1).Find(&newest); err != nil {
		return nil, fmt.Errorf("GetMergeQueueRemoval: %w", err)
	}
	if len(newest) == 0 || newest[0].Type != CommentTypePRRemovedFromMergeQueue {
		return nil, nil //nolint:nilnil // most pull requests were never left out
	}
	return newest[0], nil
}

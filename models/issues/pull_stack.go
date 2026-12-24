// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"

	"gitea.dev/models/db"
)

type StackPull struct {
	*PullRequest `xorm:"extends"`
	Title        string `xorm:"name"`
	DependsOn    int64  `xorm:"-"`
}

func AdjacentOpenPulls(ctx context.Context, current *PullRequest, branch string) ([]*StackPull, error) {
	query := db.GetEngine(ctx).Table("pull_request").Select("pull_request.*, issue.name").
		Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Where("base_repo_id = ? AND head_repo_id = ? AND flow = ?", current.BaseRepoID, current.BaseRepoID, PullRequestFlowGithub).
		And("pull_request.id <> ?", current.ID).
		And("has_merged = ? AND issue.is_closed = ?", false, false).
		And("(head_branch = ? OR base_branch = ?)", branch, branch)
	// check for a parent or child before counting siblings on a shared branch
	if branch == current.BaseBranch {
		query.OrderBy("CASE WHEN head_branch = ? THEN 0 ELSE 1 END", branch)
	} else {
		query.OrderBy("CASE WHEN base_branch = ? THEN 0 ELSE 1 END", branch)
	}
	var pulls []*StackPull
	err := query.Limit(2).Find(&pulls)
	return pulls, err
}

func RetargetedStackChild(ctx context.Context, parent *PullRequest) (*PullRequest, error) {
	var pulls PullRequestList
	err := db.GetEngine(ctx).Table("pull_request").Select("pull_request.*").
		Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Join("INNER", "comment", "comment.issue_id = issue.id").
		Where("base_repo_id = ? AND head_repo_id = ? AND flow = ?", parent.BaseRepoID, parent.BaseRepoID, PullRequestFlowGithub).
		And("base_branch = ? AND has_merged = ? AND issue.is_closed = ?", parent.BaseBranch, false, false).
		And("comment.type = ? AND comment.old_ref = ? AND comment.new_ref = ?", CommentTypeChangeTargetBranch, parent.HeadBranch, parent.BaseBranch).
		And("issue.created_unix <= ? AND comment.created_unix >= ?", parent.MergedUnix, parent.MergedUnix).
		Limit(2).Find(&pulls)
	if err != nil || len(pulls) != 1 {
		return nil, err
	}
	return pulls[0], nil
}

func LastPullTargetChange(ctx context.Context, issueID int64) (*Comment, error) {
	var change Comment
	found, err := db.GetEngine(ctx).Cols("old_ref", "new_ref", "created_unix").
		Where("issue_id = ? AND type = ?", issueID, CommentTypeChangeTargetBranch).
		Desc("id").Get(&change)
	if !found || err != nil {
		return nil, err
	}
	return &change, nil
}

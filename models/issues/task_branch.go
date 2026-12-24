// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"

	"xorm.io/builder"
)

var taskBranchPrefixes = slices.Concat([]string{"issue"}, issueTypes)

func TaskBranchIndex(branch string) int64 {
	prefix, rest, ok := strings.Cut(branch, "/")
	if !ok || !slices.Contains(taskBranchPrefixes, strings.ToLower(prefix)) {
		return 0
	}
	number, _, _ := strings.Cut(rest, "-")
	index, err := strconv.ParseInt(number, 10, 64)
	if err != nil || index < 1 || strconv.FormatInt(index, 10) != number {
		return 0
	}
	return index
}

func taskBranchCond(column string, index int64) builder.Cond {
	cond := builder.NewCond()
	number := strconv.FormatInt(index, 10)
	for _, prefix := range taskBranchPrefixes {
		key := prefix + "/" + number
		cond = cond.Or(builder.Expr("LOWER("+column+") = ?", key), builder.Expr("LOWER("+column+") LIKE ?", key+"-%"))
	}
	return cond
}

func FindTaskBranches(ctx context.Context, issue *Issue) ([]string, error) {
	var branches []string
	err := db.GetEngine(ctx).Table(new(git_model.Branch)).Select("name").
		Where("repo_id = ? AND is_deleted = ?", issue.RepoID, false).
		And(taskBranchCond("name", issue.Index)).
		Desc("commit_time").Asc("name").Limit(10).Find(&branches)
	return branches, err
}

func FindTaskPulls(ctx context.Context, issue *Issue) (IssueList, error) {
	var pulls IssueList
	err := db.GetEngine(ctx).Table("issue").Select("issue.id, issue.repo_id, issue.name, issue.`index`, issue.is_pull, issue.is_closed").
		Join("INNER", "pull_request", "pull_request.issue_id = issue.id").
		Where("issue.repo_id = ? AND head_repo_id = ? AND base_repo_id = ? AND flow = ?", issue.RepoID, issue.RepoID, issue.RepoID, PullRequestFlowGithub).
		And(taskBranchCond("head_branch", issue.Index)).
		Asc("issue.is_closed", "issue.id").Limit(10).Find(&pulls)
	for _, pull := range pulls {
		pull.Repo = issue.Repo
	}
	return pulls, err
}

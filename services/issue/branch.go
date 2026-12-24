// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unit"
)

type BranchLinks struct {
	Branches []string
	Linked   issues_model.IssueList
}

func GetBranchLinks(ctx context.Context, issue *issues_model.Issue, perm *access_model.Permission) (BranchLinks, error) {
	var links BranchLinks
	if issue.IsPull {
		pr := issue.PullRequest
		if !perm.CanRead(unit.TypeIssues) || pr.HeadRepoID != issue.RepoID || pr.IsAgitFlow() {
			return links, nil
		}
		index := issues_model.TaskBranchIndex(pr.HeadBranch)
		if index == 0 {
			return links, nil
		}
		task, err := issues_model.GetIssueByIndex(ctx, issue.RepoID, index)
		if issues_model.IsErrIssueNotExist(err) {
			return links, nil
		}
		if err != nil {
			return links, err
		}
		if !task.IsPull {
			task.Repo = issue.Repo
			links.Linked = issues_model.IssueList{task}
		}
		return links, nil
	}

	var err error
	if perm.CanRead(unit.TypeCode) {
		links.Branches, err = issues_model.FindTaskBranches(ctx, issue)
		if err != nil {
			return links, err
		}
	}
	if perm.CanRead(unit.TypePullRequests) && issue.Repo.CanEnablePulls() {
		links.Linked, err = issues_model.FindTaskPulls(ctx, issue)
		if err == nil {
			err = links.Linked.LoadPullRequests(ctx)
		}
	}
	return links, err
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"fmt"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
)

func AddSubIssue(ctx context.Context, parent, child *issues_model.Issue, doer *user_model.User) error {
	if parent.IsPull || child.IsPull {
		return util.NewInvalidArgumentErrorf("pull requests cannot be linked as sub-issues")
	}
	if err := child.LoadRepo(ctx); err != nil {
		return fmt.Errorf("AddSubIssue: %w", err)
	}
	childPerm, err := access_model.GetDoerRepoPermission(ctx, child.Repo, doer)
	if err != nil {
		return fmt.Errorf("AddSubIssue: %w", err)
	}
	if !childPerm.CanReadIssuesOrPulls(false) {
		return util.ErrNotExist
	}
	if !childPerm.CanWriteIssuesOrPulls(false) {
		return util.ErrPermissionDenied
	}
	if err := parent.LoadRepo(ctx); err != nil {
		return fmt.Errorf("AddSubIssue: %w", err)
	}
	if parent.RepoID != child.RepoID && (parent.Repo.IsPrivateArea() || child.Repo.IsPrivateArea()) {
		return util.NewInvalidArgumentErrorf("a private issue can only have sub-issues of the same private area") // the public side would count it for everyone
	}
	return issues_model.AddSubIssue(ctx, parent.ID, child.ID)
}

// SubIssuesVisibleTo returns the issue's parent and sub-issues that the doer can read, links can cross repositories
func SubIssuesVisibleTo(ctx context.Context, issue *issues_model.Issue, doer *user_model.User) (*issues_model.Issue, issues_model.IssueList, error) {
	perms := make(map[int64]access_model.Permission)
	canRead := func(iss *issues_model.Issue) (bool, error) {
		if err := iss.LoadRepo(ctx); err != nil {
			return false, err
		}
		perm, ok := perms[iss.RepoID]
		if !ok {
			var err error
			if perm, err = access_model.GetDoerRepoPermission(ctx, iss.Repo, doer); err != nil {
				return false, err
			}
			perms[iss.RepoID] = perm
		}
		return perm.CanReadIssuesOrPulls(false), nil
	}

	parent, hasParent, err := issues_model.GetParentIssue(ctx, issue.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("SubIssuesVisibleTo: %w", err)
	}
	if hasParent {
		if ok, err := canRead(parent); err != nil {
			return nil, nil, fmt.Errorf("SubIssuesVisibleTo: %w", err)
		} else if !ok {
			parent = nil
		}
	}
	children, err := issues_model.GetSubIssues(ctx, issue.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("SubIssuesVisibleTo: %w", err)
	}
	visible := make(issues_model.IssueList, 0, len(children))
	for _, child := range children {
		ok, err := canRead(child)
		if err != nil {
			return nil, nil, fmt.Errorf("SubIssuesVisibleTo: %w", err)
		}
		if ok {
			visible = append(visible, child)
		}
	}
	return parent, visible, nil
}

func RemoveSubIssue(ctx context.Context, parent, child *issues_model.Issue) error {
	return issues_model.RemoveSubIssue(ctx, parent.ID, child.ID)
}

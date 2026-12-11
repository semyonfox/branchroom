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

// AddSubIssue links child under parent after checking permissions on both repositories.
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
		return util.ErrPermissionDenied
	}
	return issues_model.AddSubIssue(ctx, parent.ID, child.ID)
}

// RemoveSubIssue detaches child from parent.
func RemoveSubIssue(ctx context.Context, parent, child *issues_model.Issue) error {
	return issues_model.RemoveSubIssue(ctx, parent.ID, child.ID)
}

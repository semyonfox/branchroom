// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"fmt"

	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
)

// ChangePriority updates an issue's priority level and clears the doer's cached inbox count.
func ChangePriority(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, priority int) error {
	if !issues_model.ValidPriority(priority) {
		return fmt.Errorf("ChangePriority: invalid priority %d", priority)
	}
	if issue.Priority == priority {
		return nil
	}
	if err := issues_model.UpdateIssuePriority(ctx, issue, priority); err != nil {
		return fmt.Errorf("ChangePriority: %w", err)
	}
	if doer != nil {
		_ = cache.GetCache().Delete(fmt.Sprintf("inbox-needs-count/%d", doer.ID))
	}
	return nil
}

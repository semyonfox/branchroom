// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// HasReviewedCommit tells whether the user submitted a review of the pull request at exactly this commit
func HasReviewedCommit(ctx context.Context, issueID, userID int64, commitID string) (bool, error) {
	return db.Exist[Review](ctx, builder.Eq{"issue_id": issueID, "reviewer_id": userID, "commit_id": commitID}.
		And(builder.In("type", ReviewTypeApprove, ReviewTypeComment, ReviewTypeReject)))
}

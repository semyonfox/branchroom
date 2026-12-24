// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// HasRunsToApprove reports whether a run of this commit can't start before a maintainer allows it
func HasRunsToApprove(ctx context.Context, repoID int64, commitSHA string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "commit_sha": commitSHA, "need_approval": true}.And(builder.NotIn("status", StatusSuccess, StatusFailure, StatusCancelled, StatusSkipped))).Exist(new(ActionRun))
}

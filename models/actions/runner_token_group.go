// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// NewOneTimeRunnerGroupToken is NewOneTimeRunnerToken for a runner that joins the group
func NewOneTimeRunnerGroupToken(ctx context.Context, group *ActionRunnerGroup) (*ActionRunnerToken, error) {
	return insertOneTimeRunnerToken(ctx, &ActionRunnerToken{GroupID: group.ID})
}

// GetOneTimeRunnerGroupToken returns the one-time token with the ID if it registers a runner into one of the owner's groups, the site's if ownerID is 0
func GetOneTimeRunnerGroupToken(ctx context.Context, id, ownerID int64) (*ActionRunnerToken, error) {
	var token ActionRunnerToken
	has, err := db.GetEngine(ctx).Where(builder.Eq{"id": id}.And(builder.Gt{"expires_unix": 0}).
		And(builder.In("group_id", builder.Select("id").From("action_runner_group").Where(builder.Eq{"owner_id": ownerID})))).Get(&token)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, fmt.Errorf("one-time runner group token %d: %w", id, util.ErrNotExist)
	}
	return &token, nil
}

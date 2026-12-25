// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"
	"fmt"

	"gitea.dev/modelmigration/base"

	"xorm.io/xorm"
)

// KeepProjectsReachable links bot tokens to the account responsible for them, and keeps Git closed for the owners that were inactive already
func KeepProjectsReachable(_ context.Context, x base.EngineMigration) error {
	type BranchroomTokenIdentity struct {
		SponsorID int64 `xorm:"INDEX NOT NULL DEFAULT 0"`
	}
	if _, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreConstrains:  true,
		IgnoreDropIndices: true,
	}, new(BranchroomTokenIdentity)); err != nil {
		return err
	}
	const organization = 1
	for _, args := range [][]any{
		// a renamed account keeps its bots, -1 is a person who is gone
		{"UPDATE branchroom_token_identity SET sponsor_id = COALESCE((SELECT id FROM `user` WHERE lower_name = LOWER(sponsor)), (SELECT redirect_user_id FROM user_redirect WHERE lower_name = LOWER(sponsor)), -1) WHERE sponsor_id = 0 AND sponsor <> ''"},
		{"UPDATE branchroom_token_identity SET sponsor = (SELECT name FROM `user` WHERE id = sponsor_id) WHERE sponsor_id IN (SELECT id FROM `user`)"},
		{"INSERT INTO user_setting (user_id, setting_key, setting_value) SELECT id, 'git.blocked', 'inactive' FROM `user` WHERE is_active = ? AND type <> ? AND id IN (SELECT owner_id FROM repository) AND id NOT IN (SELECT user_id FROM user_setting WHERE setting_key = 'git.blocked')", false, organization},
	} {
		if _, err := x.Exec(args...); err != nil {
			return fmt.Errorf("KeepProjectsReachable: %w", err)
		}
	}
	return nil
}

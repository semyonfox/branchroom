// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"errors"
	"fmt"

	audit_model "gitea.dev/models/audit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
)

// recordFailedPassword keeps one entry per account and minute, so guessing can't flood the audit log
func recordFailedPassword(ctx context.Context, u *user_model.User, err error) {
	if !errors.Is(err, util.ErrInvalidArgument) && !errors.Is(err, util.ErrNotExist) {
		return // the authentication source failed, not the password
	}
	key := fmt.Sprintf("failed-password/%d", u.ID)
	if cache.GetCache().IsExist(key) {
		return
	}
	if err := cache.GetCache().Put(key, "1", 60); err != nil {
		log.Error("recordFailedPassword: %v", err)
	}
	audit.RecordAs(ctx, u, audit_model.UserSignInFailPassword, u)
}

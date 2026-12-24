// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cron

import (
	"context"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/services/privatearea"
)

func registerPrivateAreaExpiry() {
	if !setting.Branchroom.PrivateAreas {
		return
	}
	RegisterTaskFatal("private_area_expiry", &BaseConfig{
		Enabled:    true,
		RunAtStart: true,
		Schedule:   "@every 1h",
	}, func(ctx context.Context, _ *user_model.User, _ *BaseConfig) error {
		return privatearea.SyncAllPeople(ctx)
	})
}

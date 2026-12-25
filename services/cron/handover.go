// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cron

import (
	"context"

	user_model "gitea.dev/models/user"
	"gitea.dev/services/audit"
	"gitea.dev/services/handover"
)

func registerHandoverNotices() {
	RegisterTaskFatal("handover_notices", &BaseConfig{
		Enabled:    true,
		RunAtStart: true,
		Schedule:   "@every 1h",
	}, func(ctx context.Context, _ *user_model.User, _ *BaseConfig) error {
		return handover.SendDueNotices(audit.WithDoer(ctx, user_model.NewCronUser()))
	})
}

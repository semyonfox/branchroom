// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

type actionRunnerTokenOneTimeMigration struct {
	ExpiresUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	RunnerID    int64              `xorm:"NOT NULL DEFAULT 0"`
}

func (actionRunnerTokenOneTimeMigration) TableName() string { return "action_runner_token" }

func AddOneTimeRunnerTokens(_ context.Context, x base.EngineMigration) error {
	_, err := x.SyncWithOptions(xorm.SyncOptions{IgnoreDropIndices: true, IgnoreConstrains: true}, new(actionRunnerTokenOneTimeMigration))
	return err
}

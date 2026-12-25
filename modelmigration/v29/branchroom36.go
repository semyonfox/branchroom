// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

func AddAccountSuccessor(_ context.Context, x base.EngineMigration) error {
	type AccountSuccessor struct {
		ID               int64              `xorm:"pk autoincr"`
		OwnerID          int64              `xorm:"UNIQUE NOT NULL"`
		SuccessorID      int64              `xorm:"INDEX NOT NULL"`
		IncludePrivate   bool               `xorm:"NOT NULL DEFAULT false"`
		CreatedUnix      timeutil.TimeStamp `xorm:"created NOT NULL"`
		AcceptedUnix     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		BlockedUntilUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		ClaimedUnix      timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
		ClaimedByID      int64              `xorm:"NOT NULL DEFAULT 0"`
		Reason           string             `xorm:"TEXT"`
		OwnerSeenUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		Notices          int                `xorm:"NOT NULL DEFAULT 0"`
		LastNoticeUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		AdminNoticeUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		ApprovedUnix     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		ApprovedByID     int64              `xorm:"NOT NULL DEFAULT 0"`
		ObjectToken      string             `xorm:"VARCHAR(64) INDEX"`
	}
	return x.Sync(new(AccountSuccessor))
}

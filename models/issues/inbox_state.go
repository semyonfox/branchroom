// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import "gitea.dev/models/db"

type UserInboxState struct {
	UserID       int64  `xorm:"pk"`
	IssueID      int64  `xorm:"pk"`
	State        string `xorm:"VARCHAR(16) NOT NULL"`
	SnoozedUntil int64
	UpdatedUnix  int64
}

func init() { db.RegisterModel(new(UserInboxState)) }

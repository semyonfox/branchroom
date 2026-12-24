// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
)

type devLinkMigration struct {
	RepoID      int64  `xorm:"pk"`
	URLTemplate string `xorm:"TEXT NOT NULL"`
}

func (devLinkMigration) TableName() string { return "branchroom_dev_link" }

func AddRepositoryDevLinks(_ context.Context, x base.EngineMigration) error {
	return x.Sync(new(devLinkMigration))
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

type gitHubSyncExportMigration struct {
	RemoteID    int64 `xorm:"NOT NULL DEFAULT 0"`
	ExportAfter int64 `xorm:"NOT NULL DEFAULT 0"`
	Imported    bool  `xorm:"NOT NULL DEFAULT false"`
}

func (gitHubSyncExportMigration) TableName() string { return "branchroom_github_sync" }

type gitHubAccountMigration struct {
	UserID      int64              `xorm:"pk"`
	RemoteID    int64              `xorm:"UNIQUE NOT NULL"`
	Login       string             `xorm:"VARCHAR(100) NOT NULL"`
	Token       string             `xorm:"TEXT"`
	Rejected    bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (gitHubAccountMigration) TableName() string { return "branchroom_github_account" }

type gitHubPullMigration struct {
	PullID         int64  `xorm:"pk"`
	RepoID         int64  `xorm:"INDEX NOT NULL"`
	Draft          bool   `xorm:"NOT NULL DEFAULT false"`
	MergeableState string `xorm:"VARCHAR(20) NOT NULL DEFAULT ''"`
	StackNumber    int    `xorm:"NOT NULL DEFAULT 0"`
	StackPosition  int    `xorm:"NOT NULL DEFAULT 0"`
}

func (gitHubPullMigration) TableName() string { return "branchroom_github_pull" }

type gitHubMergeMigration struct {
	PullID      int64              `xorm:"pk"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	AskedPullID int64              `xorm:"INDEX NOT NULL"`
	DoerID      int64              `xorm:"NOT NULL"`
	UUID        string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	HeadSHA     string             `xorm:"VARCHAR(64) NOT NULL"`
	State       string             `xorm:"VARCHAR(16) NOT NULL"`
	Message     string             `xorm:"TEXT"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (gitHubMergeMigration) TableName() string { return "branchroom_github_merge" }

// AddGitHubWork adds what acting on GitHub from here needs: people's own accounts, GitHub's view of a pull request
// and merges GitHub was asked for
func AddGitHubWork(_ context.Context, x base.EngineMigration) error {
	if _, err := x.SyncWithOptions(xorm.SyncOptions{IgnoreDropIndices: true, IgnoreConstrains: true}, new(gitHubSyncExportMigration)); err != nil {
		return err
	}
	return x.Sync(new(gitHubAccountMigration), new(gitHubPullMigration), new(gitHubMergeMigration))
}

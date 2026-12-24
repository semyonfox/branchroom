// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

type githubSyncMigration struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"UNIQUE NOT NULL"`
	Owner         string             `xorm:"VARCHAR(100) NOT NULL"`
	Name          string             `xorm:"VARCHAR(100) NOT NULL"`
	Mode          string             `xorm:"VARCHAR(8) INDEX NOT NULL DEFAULT ''"`
	Token         string             `xorm:"TEXT"`
	WebhookSecret string             `xorm:"TEXT"`
	Marker        string             `xorm:"VARCHAR(16) NOT NULL"`
	ConnectedByID int64              `xorm:"NOT NULL DEFAULT 0"`
	Cursor        timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LocalCursor   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LastCommit    string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	LastSyncUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LastError     string             `xorm:"TEXT"`
	LastErrorUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	PausedUntil   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (githubSyncMigration) TableName() string { return "branchroom_github_sync" }

type githubSyncItemMigration struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"UNIQUE(local) INDEX(remote) NOT NULL"`
	Kind          string             `xorm:"VARCHAR(16) UNIQUE(local) INDEX(remote) NOT NULL"`
	LocalID       int64              `xorm:"UNIQUE(local) NOT NULL"`
	RemoteID      int64              `xorm:"INDEX(remote) NOT NULL"`
	Hash          string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	RemoteUpdated timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	FromGitHub    bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
}

func (githubSyncItemMigration) TableName() string { return "branchroom_github_sync_item" }

type githubSyncRefMigration struct {
	ID        int64  `xorm:"pk autoincr"`
	RepoID    int64  `xorm:"UNIQUE(ref) NOT NULL"`
	RefName   string `xorm:"VARCHAR(255) UNIQUE(ref) NOT NULL"`
	Base      string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	LocalSHA  string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	RemoteSHA string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Problem   string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
}

func (githubSyncRefMigration) TableName() string { return "branchroom_github_sync_ref" }

func AddGitHubSync(_ context.Context, x base.EngineMigration) error {
	return x.Sync(new(githubSyncMigration), new(githubSyncItemMigration), new(githubSyncRefMigration))
}

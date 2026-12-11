// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"

	"xorm.io/xorm"
)

type issueSubIssueMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	ParentID    int64              `xorm:"INDEX NOT NULL"`
	ChildID     int64              `xorm:"UNIQUE NOT NULL"`
	Position    int                `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (issueSubIssueMigration) TableName() string { return "issue_sub_issue" }

type savedViewMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	UserID      int64              `xorm:"INDEX NOT NULL"`
	Name        string             `xorm:"VARCHAR(80) NOT NULL"`
	Query       string             `xorm:"TEXT NOT NULL"`
	SortType    string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ViewType    string             `xorm:"VARCHAR(16) NOT NULL DEFAULT 'list'"`
	IsShared    bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (savedViewMigration) TableName() string { return "saved_view" }

type issueTaskMetaMigration struct {
	IssueID     int64              `xorm:"pk"`
	IssueType   string             `xorm:"VARCHAR(32) INDEX NOT NULL DEFAULT ''"`
	StartUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	RecurRule   string             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (issueTaskMetaMigration) TableName() string { return "issue_task_meta" }

type issuePriorityIndexMigration struct {
	Priority int `xorm:"INDEX"`
}

func (issuePriorityIndexMigration) TableName() string { return "issue" }

func AddTaskManagementSchema(_ context.Context, x base.EngineMigration) error {
	if err := x.Sync(new(issueSubIssueMigration), new(savedViewMigration), new(issueTaskMetaMigration)); err != nil {
		return err
	}
	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreDropIndices: true,
	}, new(issuePriorityIndexMigration))
	return err
}

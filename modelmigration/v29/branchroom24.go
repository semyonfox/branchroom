// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

type issueFieldMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(repo_name) NOT NULL"`
	Name        string             `xorm:"VARCHAR(64) NOT NULL"`
	LowerName   string             `xorm:"VARCHAR(64) UNIQUE(repo_name) NOT NULL"`
	Kind        string             `xorm:"VARCHAR(16) NOT NULL"`
	Position    int                `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (issueFieldMigration) TableName() string { return "issue_field" }

type issueFieldOptionMigration struct {
	ID        int64  `xorm:"pk autoincr"`
	FieldID   int64  `xorm:"UNIQUE(field_name) NOT NULL"`
	Name      string `xorm:"VARCHAR(64) NOT NULL"`
	LowerName string `xorm:"VARCHAR(64) UNIQUE(field_name) NOT NULL"`
	Position  int    `xorm:"NOT NULL DEFAULT 0"`
}

func (issueFieldOptionMigration) TableName() string { return "issue_field_option" }

type issueFieldValueMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	IssueID     int64              `xorm:"UNIQUE(issue_field) NOT NULL"`
	FieldID     int64              `xorm:"UNIQUE(issue_field) INDEX NOT NULL"`
	TextValue   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	NumberValue float64            `xorm:"NOT NULL DEFAULT 0"`
	DateValue   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	OptionID    int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	BoolValue   bool               `xorm:"NOT NULL DEFAULT false"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (issueFieldValueMigration) TableName() string { return "issue_field_value" }

type taskAgentMigration struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(repo_user) NOT NULL"`
	UserID      int64              `xorm:"UNIQUE(repo_user) INDEX NOT NULL"`
	WorkflowID  string             `xorm:"VARCHAR(255) NOT NULL"`
	Ref         string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedByID int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (taskAgentMigration) TableName() string { return "branchroom_task_agent" }

type agentRunMigration struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"INDEX NOT NULL"`
	IssueID       int64              `xorm:"UNIQUE(issue_agent) NOT NULL"`
	AgentID       int64              `xorm:"UNIQUE(issue_agent) INDEX NOT NULL"`
	Status        string             `xorm:"VARCHAR(16) NOT NULL"`
	Attempt       int                `xorm:"NOT NULL DEFAULT 1"`
	TriggerUserID int64              `xorm:"NOT NULL"`
	ActionRunID   int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	TokenID       int64              `xorm:"NOT NULL DEFAULT 0"`
	Message       string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (agentRunMigration) TableName() string { return "branchroom_agent_run" }

func AddIssueFieldsAndAgentRuns(_ context.Context, x base.EngineMigration) error {
	return x.Sync(new(issueFieldMigration), new(issueFieldOptionMigration), new(issueFieldValueMigration), new(taskAgentMigration), new(agentRunMigration))
}

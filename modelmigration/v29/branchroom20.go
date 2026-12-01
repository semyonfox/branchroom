// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"
	"gitea.dev/modules/timeutil"
)

func AddBranchroomEnvironments(_ context.Context, x base.EngineMigration) error {
	type BranchroomEnvironment struct {
		ID              int64
		RepoID          int64              `xorm:"UNIQUE(repo_name) NOT NULL"`
		Name            string             `xorm:"UNIQUE(repo_name) NOT NULL"`
		RequireApproval bool               `xorm:"NOT NULL DEFAULT false"`
		Branches        string             `xorm:"TEXT"`
		PullAccess      int                `xorm:"NOT NULL DEFAULT 0"`
		Revision        int64              `xorm:"NOT NULL DEFAULT 0"`
		CreatedUnix     timeutil.TimeStamp `xorm:"created NOT NULL"`
		UpdatedUnix     timeutil.TimeStamp `xorm:"updated NOT NULL"`
	}
	type BranchroomEnvironmentValue struct {
		ID            int64
		EnvironmentID int64              `xorm:"UNIQUE(env_name_revision) INDEX NOT NULL"`
		Name          string             `xorm:"UNIQUE(env_name_revision) NOT NULL"`
		Revision      int64              `xorm:"UNIQUE(env_name_revision) NOT NULL"`
		Data          string             `xorm:"LONGTEXT"`
		Removed       bool               `xorm:"NOT NULL DEFAULT false"`
		CreatedByID   int64              `xorm:"NOT NULL DEFAULT 0"`
		CreatedUnix   timeutil.TimeStamp `xorm:"created NOT NULL"`
	}
	type BranchroomEnvironmentApproval struct {
		ID            int64
		RunID         int64              `xorm:"UNIQUE(attempt_env) NOT NULL"`
		RunAttemptID  int64              `xorm:"UNIQUE(attempt_env) NOT NULL"`
		EnvironmentID int64              `xorm:"UNIQUE(attempt_env) INDEX NOT NULL"`
		State         int                `xorm:"NOT NULL"`
		DecidedByID   int64              `xorm:"NOT NULL"`
		Comment       string             `xorm:"TEXT"`
		CreatedUnix   timeutil.TimeStamp `xorm:"created NOT NULL"`
	}
	type BranchroomEnvironmentAccess struct {
		ID            int64
		EnvironmentID int64              `xorm:"INDEX NOT NULL"`
		Revision      int64              `xorm:"NOT NULL"`
		Kind          string             `xorm:"VARCHAR(16) NOT NULL"`
		DoerID        int64              `xorm:"NOT NULL DEFAULT 0"`
		TokenID       int64              `xorm:"NOT NULL DEFAULT 0"`
		TaskID        int64              `xorm:"NOT NULL DEFAULT 0"`
		CreatedUnix   timeutil.TimeStamp `xorm:"created INDEX NOT NULL"`
	}
	type BranchroomEnvironmentToken struct {
		ID             int64
		EnvironmentID  int64              `xorm:"INDEX NOT NULL"`
		Name           string             `xorm:"NOT NULL"`
		TokenHash      string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
		TokenLastEight string             `xorm:"VARCHAR(8) NOT NULL"`
		CreatedByID    int64              `xorm:"NOT NULL"`
		ExpiresUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		LastUsedUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
		CreatedUnix    timeutil.TimeStamp `xorm:"created NOT NULL"`
	}
	return x.Sync(new(BranchroomEnvironment), new(BranchroomEnvironmentValue), new(BranchroomEnvironmentApproval), new(BranchroomEnvironmentAccess), new(BranchroomEnvironmentToken))
}

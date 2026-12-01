// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// Environment is a deploy target with its own encrypted values
// swagger:model
type Environment struct {
	Name string `json:"name"`
	// jobs deploying here wait until a person approves them
	RequireApproval bool `json:"require_approval"`
	// globs of branches, or full refs like refs/tags/v*, that may deploy here. Empty allows every ref
	Branches []string `json:"branches"`
	// lowest repository access that may read values outside CI: none, read, write or admin
	PullAccess string                  `json:"pull_access"`
	Revision   int64                   `json:"revision"`
	Values     []*EnvironmentValueName `json:"values"`
	// names .branchroom/env.yaml on the default branch lists that the environment lacks
	Missing []string `json:"missing"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
	// swagger:strfmt date-time
	Updated time.Time `json:"updated_at"`
}

// EnvironmentValueName is a value's name without the value
// swagger:model
type EnvironmentValueName struct {
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	// swagger:strfmt date-time
	Updated time.Time `json:"updated_at"`
}

// CreateOrUpdateEnvironmentOption sets an environment's rules, leaving out a field keeps it
// swagger:model
type CreateOrUpdateEnvironmentOption struct {
	RequireApproval *bool     `json:"require_approval"`
	Branches        *[]string `json:"branches"`
	// none, read, write or admin
	PullAccess *string `json:"pull_access"`
}

// EnvironmentValues are the decrypted values at one revision
// swagger:model
type EnvironmentValues struct {
	Environment string            `json:"environment"`
	Revision    int64             `json:"revision"`
	Values      map[string]string `json:"values"`
}

// ChangeEnvironmentValuesOption sets and removes values in one new revision
// swagger:model
type ChangeEnvironmentValuesOption struct {
	Set    map[string]string `json:"set"`
	Remove []string          `json:"remove"`
	// when given, the change fails unless the environment is still at this revision
	Revision int64 `json:"revision"`
}

// EnvironmentRevision is what one revision changed, without values
// swagger:model
type EnvironmentRevision struct {
	Revision int64    `json:"revision"`
	Set      []string `json:"set"`
	Removed  []string `json:"removed"`
	Author   *User    `json:"author"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
}

// RollbackEnvironmentOption restores the values of an earlier revision as a new one
// swagger:model
type RollbackEnvironmentOption struct {
	// required: true
	Revision int64 `json:"revision" binding:"Required"`
}

// EnvironmentAccess is one time values left the server
// swagger:model
type EnvironmentAccess struct {
	// ci, pull or token
	Kind     string `json:"kind"`
	Revision int64  `json:"revision"`
	Doer     *User  `json:"doer"`
	TokenID  int64  `json:"token_id"`
	TaskID   int64  `json:"task_id"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
}

// EnvironmentToken lets a server or another CI read one environment
// swagger:model
type EnvironmentToken struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	LastEight string `json:"last_eight"`
	// only returned when the token is created
	Token string `json:"token,omitempty"`
	// swagger:strfmt date-time
	Expires *time.Time `json:"expires_at"`
	// swagger:strfmt date-time
	LastUsed *time.Time `json:"last_used_at"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
}

// CreateEnvironmentTokenOption names a new environment token
// swagger:model
type CreateEnvironmentTokenOption struct {
	// required: true
	Name string `json:"name" binding:"Required;MaxSize(255)"`
	// 0 never expires
	ExpiresInDays int `json:"expires_in_days"`
}

// PendingDeployment is an environment that jobs of a run wait on for approval
// swagger:model
type PendingDeployment struct {
	Environment string  `json:"environment"`
	JobIDs      []int64 `json:"job_ids"`
	// whether the requester may approve or reject it
	CanDecide bool `json:"can_decide"`
}

// ReviewPendingDeploymentsOption approves or rejects deployments of a run
// swagger:model
type ReviewPendingDeploymentsOption struct {
	// required: true
	Environments []string `json:"environments" binding:"Required"`
	// approved or rejected
	//
	// required: true
	State   string `json:"state" binding:"Required;In(approved,rejected)"`
	Comment string `json:"comment"`
}

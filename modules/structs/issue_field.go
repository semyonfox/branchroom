// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// IssueFieldKind is the type of a custom issue field
// swagger:enum IssueFieldKind
type IssueFieldKind string

const (
	IssueFieldKindText     IssueFieldKind = "text"
	IssueFieldKindNumber   IssueFieldKind = "number"
	IssueFieldKindDate     IssueFieldKind = "date"
	IssueFieldKindSelect   IssueFieldKind = "select"
	IssueFieldKindCheckbox IssueFieldKind = "checkbox"
)

// AgentRunStatus is the state of an agent run. An agent reports working, needs_input, done or failed.
// swagger:enum AgentRunStatus
type AgentRunStatus string

const (
	AgentRunStatusQueued     AgentRunStatus = "queued"
	AgentRunStatusWorking    AgentRunStatus = "working"
	AgentRunStatusNeedsInput AgentRunStatus = "needs_input"
	AgentRunStatusDone       AgentRunStatus = "done"
	AgentRunStatusFailed     AgentRunStatus = "failed"
	AgentRunStatusCancelled  AgentRunStatus = "cancelled"
)

// IssueField is a custom field defined for a repository's issues
type IssueField struct {
	ID   int64          `json:"id"`
	Name string         `json:"name"`
	Kind IssueFieldKind `json:"kind"`
	// choices of a select field, in display order
	Options []string `json:"options"`
}

// CreateIssueFieldOption options for creating an issue field
type CreateIssueFieldOption struct {
	// required: true
	Name string `json:"name" binding:"Required;MaxSize(64)"`
	// required: true
	Kind    IssueFieldKind `json:"kind" binding:"Required"`
	Options []string       `json:"options"`
}

// EditIssueFieldOption options for editing an issue field. Options replace the current list, and values of removed options are cleared.
type EditIssueFieldOption struct {
	Name    *string  `json:"name"`
	Options []string `json:"options"`
}

// IssueFieldValue is an issue's value for a field, in the text form used to set it:
// a number like 2.5, a date like 2026-01-31, the option name, or true for a ticked checkbox
type IssueFieldValue struct {
	ID    int64          `json:"id"`
	Name  string         `json:"name"`
	Kind  IssueFieldKind `json:"kind"`
	Value string         `json:"value"`
}

// SetIssueFieldValue sets one field. An empty value clears it.
type SetIssueFieldValue struct {
	// field name or ID
	// required: true
	Field string `json:"field" binding:"Required"`
	Value string `json:"value"`
	// the value the change is based on. When it no longer matches, nothing is changed and the request fails with 409
	Expected *string `json:"expected,omitempty"`
}

// SetIssueFieldsOption sets several fields of an issue at once
type SetIssueFieldsOption struct {
	// required: true
	Fields []SetIssueFieldValue `json:"fields" binding:"Required"`
}

// AgentRun is the state of an agent working on an issue
type AgentRun struct {
	ID int64 `json:"id"`
	// the agent's account
	Agent       *User          `json:"agent"`
	Status      AgentRunStatus `json:"status"`
	Attempt     int            `json:"attempt"`
	Message     string         `json:"message"`
	ActionRunID int64          `json:"action_run_id"`
	Updated     time.Time      `json:"updated_at"`
}

// ReportAgentRunOption is sent by the agent with its run token
type ReportAgentRunOption struct {
	// required: true
	Status  AgentRunStatus `json:"status" binding:"Required"`
	Message string         `json:"message" binding:"MaxSize(255)"`
}

// AgentRunToken is the agent's own token, given once to the workflow run it was started with
type AgentRunToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

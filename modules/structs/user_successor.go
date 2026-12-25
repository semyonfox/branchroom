// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// Successor is an account that carries on with someone's repositories when they are gone
type Successor struct {
	Owner     string `json:"owner"`
	Successor string `json:"successor"`
	// Whether the successor also gets private repositories
	IncludePrivate bool `json:"include_private"`
	// null until the successor accepts
	AcceptedAt *time.Time `json:"accepted_at"`
	// null without an open claim
	ClaimedAt *time.Time `json:"claimed_at"`
	// The earliest time an administrator can decide about the open claim
	DecidableAt *time.Time `json:"decidable_at"`
}

// SuccessorOverview is what an account named, and who named it
type SuccessorOverview struct {
	// null when nobody is named
	Successor *Successor   `json:"successor"`
	NamedBy   []*Successor `json:"named_by"`
}

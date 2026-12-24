// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

const (
	// CreationRestrictionPeople lets anyone with read access open pull requests, but not their agents
	CreationRestrictionPeople = "people"
	// CreationRestrictionKnown is CreationRestrictionMember plus anyone with a merged pull request here
	CreationRestrictionKnown = "known"
)

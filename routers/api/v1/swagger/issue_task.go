// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import (
	api "gitea.dev/modules/structs"
)

// IssueRef
// swagger:response IssueRef
type swaggerResponseIssueRef struct {
	// in:body
	Body api.IssueRef `json:"body"`
}

// IssueRefList
// swagger:response IssueRefList
type swaggerResponseIssueRefList struct {
	// in:body
	Body []api.IssueRef `json:"body"`
}

// SavedView
// swagger:response SavedView
type swaggerResponseSavedView struct {
	// in:body
	Body api.SavedView `json:"body"`
}

// SavedViewList
// swagger:response SavedViewList
type swaggerResponseSavedViewList struct {
	// in:body
	Body []api.SavedView `json:"body"`
}

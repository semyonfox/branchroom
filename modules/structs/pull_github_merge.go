// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

// PullRequestMergeRequested says that GitHub was asked to merge. The pull request is merged once GitHub has done it
type PullRequestMergeRequested struct {
	// enum: ["sending","pending","enqueued"]
	State   string `json:"state"`
	Message string `json:"message"`
}

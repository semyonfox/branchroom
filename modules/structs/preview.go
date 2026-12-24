// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// PullPreview is the before and after deployment of a pull request
// swagger:model
type PullPreview struct {
	ID int64 `json:"id"`
	// starting, ready, failed, stopping, stop_failed or stopped
	State string `json:"state"`
	// why it was stopped or not started: manual, closed, outdated, expired, limit, fork or error
	Reason    string `json:"reason"`
	BaseSHA   string `json:"base_sha"`
	HeadSHA   string `json:"head_sha"`
	BeforeURL string `json:"before_url"`
	AfterURL  string `json:"after_url"`
	// swagger:strfmt date-time
	Expires time.Time `json:"expires_at"`
}

// ReportPreviewOption are the addresses a preview start job found
type ReportPreviewOption struct {
	// required: true
	BeforeURL string `json:"before_url" binding:"Required"`
	// required: true
	AfterURL string `json:"after_url" binding:"Required"`
	// signs in as the preview's test user, shown to signed-in people only
	LoginURL string `json:"login_url"`
}

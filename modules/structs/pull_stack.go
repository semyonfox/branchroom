// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

// swagger:enum PullRequestStackAction
type PullRequestStackAction string

const (
	StackReview   PullRequestStackAction = "review"
	StackRetarget PullRequestStackAction = "retarget"
	StackRebase   PullRequestStackAction = "rebase"
	StackWait     PullRequestStackAction = "wait"
)

type PullRequestStack struct {
	Layers  []PullRequestStackLayer `json:"layers"`
	Total   int                     `json:"total"`
	Partial bool                    `json:"partial"`
	// First action in the full stack, omitted when the order is ambiguous.
	Next *PullRequestStackNext `json:"next,omitempty"`
}

type PullRequestStackNext struct {
	Action PullRequestStackAction `json:"action"`
	Index  int64                  `json:"index"`
	Base   string                 `json:"base"`
	// The merged pull request that preceded this layer.
	MergedIndex int64 `json:"merged_index,omitzero"`
}

type PullRequestStackLayer struct {
	Index          int64  `json:"index"`
	Title          string `json:"title"`
	HTMLURL        string `json:"html_url"`
	Base           string `json:"base"`
	Head           string `json:"head"`
	HeadSHA        string `json:"head_sha"`
	DependsOn      int64  `json:"depends_on,omitzero"`
	ChecksState    string `json:"checks_state"`
	ReviewDecision string `json:"review_decision"`
	// Readiness is evaluated against this layer's current target only.
	Ready    bool     `json:"ready"`
	Blockers []string `json:"blockers"`
}

// RebasePullRequestStackOption names the layer heads the rebase was reviewed at, base first, as returned by the stack endpoint.
type RebasePullRequestStackOption struct {
	// required: true
	HeadCommitIDs []string `json:"head_commit_ids" binding:"Required"`
}

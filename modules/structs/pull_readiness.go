// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

// PullRequestReadiness reports whether a pull request can merge and every reason it can't yet
type PullRequestReadiness struct {
	HeadSHA   string `json:"head_sha"`
	Base      string `json:"base"`
	Draft     bool   `json:"draft"`
	Mergeable bool   `json:"mergeable"`
	// empty when no review is required or given
	// enum: ["","approved","changes_requested","review_required"]
	ReviewDecision string `json:"review_decision"`
	// combined state of the required checks, or of all checks when none are required. empty when there are none
	// enum: ["","success","failure","pending"]
	ChecksState string `json:"checks_state"`
	// status context patterns branch protection requires
	RequiredChecks []string        `json:"required_checks"`
	Checks         []*CommitStatus `json:"checks"`
	// any of closed, draft, mergeability_checking, conflict, checks_failing, checks_pending, changes_requested,
	// approvals_missing, review_requests_pending, code_owner_reviews_missing, branch_outdated, path_reviews_missing, protected_files_changed, dependencies_open,
	// github_in_charge, github_merge_pending, github_missing, github_not_ready and private_publish
	Blockers []string `json:"blockers"`
	// a few people and teams who can give the missing review. empty for a viewer who can't choose reviewers
	Approvers []*PullRequestApprover `json:"approvers"`
	// one sentence saying where the pull request stands, the same one the web page, inbox and client show
	StatusLine string `json:"status_line"`
	// true when nothing blocks the merge. merge permission is checked separately when merging
	Ready bool `json:"ready"`
	// number of the open pull request whose branch this one targets. that one goes in first. 0 when there is none
	After int64 `json:"after"`
	// changes whenever the head, target branch, a check, a review or the conversation does. also sent as the ETag
	Fingerprint string `json:"fingerprint"`
}

// PullRequestApprover can give a review a pull request still needs
type PullRequestApprover struct {
	Name string `json:"name"`
	Team bool   `json:"team"`
	// already asked for a review
	Requested bool `json:"requested"`
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// PrivateArea is a private space of a repository that the caller may see.
type PrivateArea struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// "branch" keeps branches whose names start with private/, "folder" keeps one folder
	// enum: ["branch","folder"]
	Kind string `json:"kind"`
	// where a private folder belongs inside the repository
	FolderPath string `json:"folder_path,omitempty"`
	// what the caller may do, each role includes the one before it
	// enum: ["read","write","publish"]
	Role string `json:"role"`
	// full name of the hidden repository that holds its pull requests, issues and runs. Use it with the other repository endpoints.
	Repository    string `json:"repository"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
	CloneURL      string `json:"clone_url"`
	SSHURL        string `json:"ssh_url"`
}

// PrivatePublication is the public commit prepared from a private pull request.
type PrivatePublication struct {
	// full name of the public repository
	Repository string `json:"repository"`
	// the public branch the commit goes to
	Branch string `json:"branch"`
	// the commit everyone will see, empty until one was prepared
	CommitID string `json:"commit_id"`
	// what the commit was made from: the private branch and the public branch at that time
	HeadCommitID string `json:"head_commit_id"`
	BaseCommitID string `json:"base_commit_id"`
	// the commit message, or a suggestion for it until a commit was prepared
	Message string          `json:"message"`
	Checks  []*CommitStatus `json:"checks"`
	// required checks that haven't reported yet
	MissingChecks []string `json:"missing_checks"`
	// why the commit can't be published now, empty when it can or when there is none yet
	// enum: ["","closed","archived","target_moved","head_moved","no_tests","tests_failed","tests_running"]
	Blocker string `json:"blocker"`
	// what the rule of the public branch still asks of the caller, as for a merge. Known before a commit was prepared.
	// Any of github, draft, dependencies, latest_push, merge_permission, protected_files, approvals, changes_requested, review_requests, code_owners and path_reviews
	Needs []string `json:"needs"`
	// whether the caller has the publish role
	CanPublish bool `json:"can_publish"`
	// swagger:strfmt date-time
	Published *time.Time `json:"published_at"`
}

// PreparePrivatePublicationOption options for preparing the public commit of a private pull request
type PreparePrivatePublicationOption struct {
	// the message everyone will see, defaults to the title of the pull request
	Message string `json:"message"`
}

// PublishPrivatePublicationOption options for publishing the public commit of a private pull request
type PublishPrivatePublicationOption struct {
	// the full ID of the prepared commit. Anything else is refused.
	// required: true
	CommitID string `json:"commit_id" binding:"Required"`
}

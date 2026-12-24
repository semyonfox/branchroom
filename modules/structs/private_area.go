// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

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

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"strings"

	"golang.org/x/mod/semver"
)

// SharesCacheBetweenBranches reports whether the runner is known to be older than 6.0.0,
// the first release whose cache keeps the entries of a pull request away from other branches
func (r *ActionRunner) SharesCacheBetweenBranches() bool {
	version := "v" + strings.TrimPrefix(r.Version, "v")
	return semver.IsValid(version) && semver.Compare(version, "v6.0.0") < 0
}

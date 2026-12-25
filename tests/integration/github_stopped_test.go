// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGitHubSyncStopped(t *testing.T) {
	repo, f, _ := newGitHubSyncRepo(t, "gh-stopped", repo_model.GitHubSyncFollow)
	head := f.commit("main", "", "a.txt", "a")
	here := f.commit("other", head, "here.txt", "here")
	require.Empty(t, runGitHubSync(t, repo).LastError)
	there := f.commit("split", head, "there.txt", "there")
	require.NoError(t, git.UpdateRef(t.Context(), repo, "refs/heads/split", here))
	assert.Contains(t, runGitHubSync(t, repo).LastError, "split: diverged")

	drop := func(commit string) string {
		loginUser(t, "user2").MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/gh-stopped/settings/github_sync", map[string]string{
			"action": "drop_local", "ref": "refs/heads/split", "commit": commit,
		}), http.StatusSeeOther)
		runGitHubSync(t, repo)
		return runGitHubSync(t, repo).LastError
	}
	assert.Contains(t, drop(head), "split: diverged")
	assert.Equal(t, here, localHead(t, repo, "split"), "only the commit that was shown is given up")
	assert.Empty(t, drop(here))
	assert.Equal(t, there, localHead(t, repo, "split"))
	assert.Zero(t, f.writes, "nothing is written to GitHub while following it")
}

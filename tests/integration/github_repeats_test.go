// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"
	"time"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/services/githubsync"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGitHubRepeatedChecks(t *testing.T) {
	repo, f, _ := newGitHubSyncRepo(t, "gh-repeats", repo_model.GitHubSyncFollow)
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	run := func(id int64, workflow int, event, tree, conclusion string, minutes int) {
		start := began.Add(time.Duration(id) * time.Hour)
		f.runs = append([]map[string]any{{
			"id": id, "workflow_id": workflow, "name": "tests", "event": event, "conclusion": conclusion, "head_branch": "main", "html_url": "https://github.example/run",
			"run_started_at": start, "updated_at": start.AddDate(0, 4, 0), "head_commit": map[string]any{"tree_id": tree},
			"jobs": []any{map[string]any{"started_at": start, "completed_at": start.Add(time.Duration(minutes) * time.Minute)}, map[string]any{"started_at": nil, "completed_at": nil}},
		}}, f.runs...)
	}
	f.edit(func(f *fakeGitHub) {
		run(1, 7, "push", "a", "success", 10)
		run(2, 7, "pull_request", "a", "success", 20) // the same files again
		run(3, 8, "push", "a", "success", 30)         // another workflow
		run(4, 7, "push", "b", "failure", 10)
		run(5, 7, "pull_request", "b", "success", 10) // tried again after a failure
		run(6, 7, "schedule", "a", "success", 600)
	})
	found, err := githubsync.FindRepeatedChecks(t.Context(), repo)
	require.NoError(t, err)
	assert.Equal(t, 5, found.Runs)
	assert.Equal(t, 80*time.Minute, found.Took)
	assert.Equal(t, 20*time.Minute, found.Repeated)
	require.Len(t, found.Matching, 1)
	assert.Equal(t, "push", found.Matching[0].Matches.Event)

	link := "/user2/gh-repeats/settings/github_sync/checks"
	owner := loginUser(t, "user2")
	owner.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK)
	body := owner.MakeRequest(t, NewRequest(t, "POST", link), http.StatusOK).Body.String()
	assert.Contains(t, body, "25% of the runner time")
	assert.Contains(t, body, "20m0s of 1h20m0s")
	loginUser(t, "user4").MakeRequest(t, NewRequest(t, "POST", link), http.StatusNotFound)
	f.edit(func(f *fakeGitHub) { f.noRuns = true })
	body = owner.MakeRequest(t, NewRequest(t, "POST", link), http.StatusOK).Body.String()
	assert.Contains(t, body, "Actions")
}

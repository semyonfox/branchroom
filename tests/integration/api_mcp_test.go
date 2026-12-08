// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/routers"
	commitstatus_service "gitea.dev/services/repository/commitstatus"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPRepositoryToken(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	createToken := func(name, repository string) string {
		req := NewRequestWithJSON(t, "POST", "/api/v1/users/user2/tokens", api.CreateAccessTokenOption{Name: name, Scopes: []string{"all"}, Repositories: []string{repository}}).AddBasicAuth("user2")
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.AccessToken{}).Token
	}
	allowedToken := createToken("mcp-allowed", "user2/repo1")
	otherToken := createToken("mcp-other", "user2/repo2")
	call := func(token string) string {
		req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "read_pr", "arguments": map[string]any{"owner": "user2", "repo": "repo1", "index": 3}},
		}).AddTokenAuth(token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		return MakeRequest(t, req, http.StatusOK).Body.String()
	}
	allowed := call(allowedToken)
	assert.NotContains(t, allowed, `"isError":true`)
	assert.Contains(t, allowed, "fingerprint")
	assert.Contains(t, allowed, "threads")
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/pulls/3").AddTokenAuth(otherToken), http.StatusNotFound)
	blocked := call(otherToken)
	assert.Contains(t, blocked, `"isError":true`)
	assert.Contains(t, blocked, "REST returned 404")
	assert.NotContains(t, blocked, "fingerprint")
	req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	MakeRequest(t, req, http.StatusForbidden)
}

func TestAPIRateLimit(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.API.RateLimitPerHour, 2)()
	defer test.MockVariableValue(&testWebRoutes, routers.NormalRoutes())()
	token := getUserToken(t, "user2", "all")

	// read_pr makes several REST calls but the tool call counts once
	req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "read_pr", "arguments": map[string]any{"owner": "user2", "repo": "repo1", "index": 3}},
	}).AddTokenAuth(token)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	resp := MakeRequest(t, req, http.StatusOK)
	assert.NotContains(t, resp.Body.String(), `"isError":true`)
	assert.Equal(t, "1", resp.Header().Get("X-RateLimit-Remaining"))

	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusOK)
	resp = MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusTooManyRequests)
	assert.NotEmpty(t, resp.Header().Get("Retry-After"))
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(getUserToken(t, "user2", "all")), http.StatusOK)
}

func TestMCPGetChecks(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	ctx := t.Context()
	run := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: 795})
	job := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: 199})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: run.RepoID})
	run.Repo = repo
	const sha = "1032bbf17fbc0d9c95bb5418dabe8f8c99278700"

	createStatus := func(creator *user_model.User, name, target string, state commitstatus.CommitStatusState) {
		t.Helper()
		require.NoError(t, commitstatus_service.CreateCommitStatus(ctx, repo, creator, sha, &git_model.CommitStatus{
			Context: name, TargetURL: target, State: state,
		}))
	}
	createStatus(user_model.NewActionsUser(), "CI / test", fmt.Sprintf("%s/jobs/%d", run.Link(), job.ID), commitstatus.CommitStatusFailure)
	createStatus(user_model.NewActionsUser(), "CI / build", run.Link()+"/jobs/198", commitstatus.CommitStatusSuccess)
	createStatus(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: repo.OwnerID}), "External CI", "https://ci.example.com/123", commitstatus.CommitStatusFailure)

	lines := make([]string, 60)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d %s", i+1, strings.Repeat("x", 105))
	}
	seedTaskLogs(t, job.TaskID, lines...)

	token := getUserToken(t, repo.OwnerName, "all")
	type diagnostics struct {
		api.CombinedStatus
		FailedJobs []struct {
			JobID    int64  `json:"job_id"`
			LogTail  string `json:"log_tail"`
			LogError string `json:"log_error"`
		} `json:"failed_jobs"`
	}
	call := func(token string) diagnostics {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "get_checks", "arguments": map[string]string{
				"owner": repo.OwnerName, "repo": repo.Name, "sha": sha,
			}},
		}).AddTokenAuth(token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		got := DecodeJSON(t, MakeRequest(t, req, http.StatusOK), new(struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}))
		require.False(t, got.Result.IsError, "%+v", got.Result.Content)
		require.Len(t, got.Result.Content, 1)
		var checks diagnostics
		require.NoError(t, json.Unmarshal([]byte(got.Result.Content[0].Text), &checks))
		return checks
	}
	checks := call(token)
	assert.Equal(t, commitstatus.CommitStatusFailure, checks.State)
	assert.True(t, slices.ContainsFunc(checks.Statuses, func(status *api.CommitStatus) bool {
		return status.Context == "External CI" && status.TargetURL == "https://ci.example.com/123"
	}))
	require.Len(t, checks.FailedJobs, 1)
	failure := checks.FailedJobs[0]
	assert.Equal(t, job.ID, failure.JobID)
	assert.Empty(t, failure.LogError)
	assert.Len(t, strings.Split(strings.TrimSuffix(failure.LogTail, "\n"), "\n"), 50)
	assert.LessOrEqual(t, len(failure.LogTail), 8*1024)
	assert.NotContains(t, failure.LogTail, "line 10")
	assert.Contains(t, failure.LogTail, "line 11")
	assert.Contains(t, failure.LogTail, "line 60")

	readChecksOnly := getUserToken(t, repo.OwnerName, auth_model.AccessTokenScopeReadCommitStatus)
	checks = call(readChecksOnly)
	assert.Equal(t, commitstatus.CommitStatusFailure, checks.State)
	assert.Empty(t, checks.FailedJobs)

	task := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: job.TaskID})
	task.LogExpired = true
	require.NoError(t, actions_model.UpdateTask(ctx, task, "log_expired"))
	checks = call(token)
	require.Len(t, checks.FailedJobs, 1)
	assert.Equal(t, job.ID, checks.FailedJobs[0].JobID)
	assert.Empty(t, checks.FailedJobs[0].LogTail)
	assert.Equal(t, "log expired or unreadable", checks.FailedJobs[0].LogError)
}

func TestMCPReadAndCommitWithoutClone(t *testing.T) {
	onGiteaRun(t, testMCPReadAndCommitWithoutClone)
}

func testMCPReadAndCommitWithoutClone(t *testing.T, _ *url.URL) {
	token := getUserToken(t, "user2", "all")
	call := func(tool string, args map[string]any) string {
		req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args},
		}).AddTokenAuth(token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		body := MakeRequest(t, req, http.StatusOK).Body.String()
		assert.NotContains(t, body, `"isError":true`, tool)
		return body
	}
	with := func(extra map[string]any) map[string]any {
		args := map[string]any{"owner": "user2", "repo": "repo1"}
		maps.Copy(args, extra)
		return args
	}

	assert.Contains(t, call("read_path", with(map[string]any{"path": "README.md"})), "Description for repo1")
	assert.Contains(t, call("read_path", with(nil)), `\"name\":\"README.md\"`)
	call("commit_files", with(map[string]any{"new_branch": "agent/notes", "message": "add notes", "files": []map[string]any{{"operation": "create", "path": "docs/notes.md", "content": "written by an agent"}}}))
	assert.Contains(t, call("read_path", with(map[string]any{"path": "docs/notes.md", "ref": "agent/notes"})), "written by an agent")
	assert.Contains(t, call("compare", with(map[string]any{"base": "master", "head": "agent/notes"})), "+written by an agent")
}

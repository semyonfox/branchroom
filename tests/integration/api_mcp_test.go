// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"maps"
	"net/http"
	"net/url"
	"testing"

	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/routers"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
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

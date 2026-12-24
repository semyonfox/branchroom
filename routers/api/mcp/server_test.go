// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolBudget(t *testing.T) {
	server := newServer(&client{})
	st, ct := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer session.Close()
	peer, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	require.NoError(t, err)
	defer peer.Close()
	list, err := peer.ListTools(t.Context(), nil)
	require.NoError(t, err)
	data, err := json.Marshal(list)
	require.NoError(t, err)
	t.Logf("serialised tool list: %d bytes", len(data))
	// about 2k tokens, leaving room for the PR conversation in small contexts
	assert.LessOrEqual(t, len(data), 8704)
}

func TestSubmitReview(t *testing.T) {
	var sent string
	server := newServer(&client{rest: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		_, _ = w.Write([]byte(`{"id":1}`))
	})})
	st, ct := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer session.Close()
	peer, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	require.NoError(t, err)
	defer peer.Close()
	submit := func(event string) bool {
		sent = ""
		res, err := peer.CallTool(t.Context(), &mcp.CallToolParams{Name: "submit_review", Arguments: map[string]any{
			"owner": "o", "repo": "r", "index": 1, "event": event, "body": "",
			"comments": []map[string]any{{"path": "a.go", "body": "why?", "new_position": 3}},
		}})
		require.NoError(t, err)
		return !res.IsError
	}
	assert.True(t, submit("COMMENT"))
	assert.Contains(t, sent, `"new_position":3`)
	assert.False(t, submit("APPROVE"), "an unknown event must not become a pending draft")
	assert.Empty(t, sent)
}

func TestWait(t *testing.T) {
	calls := 0
	c := &client{rest: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, "token example", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"fingerprint":"current"}`))
	}), authorization: "token example"}
	text, err := c.wait(t.Context(), "/api/v1/repos/owner/repo/pulls/1/readiness", "old", time.Second)
	require.NoError(t, err)
	assert.Contains(t, text, "current")
	assert.Equal(t, 1, calls)
	_, err = c.wait(t.Context(), "/api/v1/repos/owner/repo/pulls/1/readiness", "current", time.Millisecond)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.wait(ctx, "/api/v1/repos/owner/repo/pulls/1/readiness", "current", time.Second)
	require.ErrorIs(t, err, context.Canceled)
	c.rest = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	_, err = c.wait(t.Context(), "/api/v1/repos/owner/repo/pulls/1/readiness", "current", time.Second)
	require.ErrorContains(t, err, "401")
}

func TestRepositoryPath(t *testing.T) {
	for _, name := range []string{"..", "repo/other", "repo%2fother", "repo?sudo=admin", ""} {
		_, err := (repository{Owner: "owner", Repo: name}).path()
		require.Error(t, err)
	}
}

func TestInbox(t *testing.T) {
	server := newServer(&client{rest: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Equal(t, "/api/v1/user/inbox", r.URL.Path)
		assert.Equal(t, "token example", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"groups":[]}`))
	}), authorization: "token example"})
	st, ct := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer session.Close()
	peer, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	require.NoError(t, err)
	defer peer.Close()
	list, err := peer.ListTools(t.Context(), nil)
	require.NoError(t, err)
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "inbox" {
			found = true
			assert.True(t, tool.Annotations.ReadOnlyHint)
		}
	}
	require.True(t, found)
	result, err := peer.CallTool(t.Context(), &mcp.CallToolParams{Name: "inbox", Arguments: map[string]string{}})
	require.NoError(t, err)
	assert.False(t, result.IsError)
	require.Len(t, result.Content, 1)
	content, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.JSONEq(t, `{"groups":[]}`, content.Text)
}

func TestReadPRWithoutFindingsAccess(t *testing.T) {
	server := newServer(&client{rest: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/o/r/pulls/1/findings":
			w.WriteHeader(http.StatusForbidden)
		case "/api/v1/repos/o/r/pulls/1/reviews":
			w.Header().Set("X-Total-Count", "0")
			_, _ = io.WriteString(w, "[]")
		default:
			_, _ = io.WriteString(w, "{}")
		}
	})})
	st, ct := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer session.Close()
	peer, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	require.NoError(t, err)
	defer peer.Close()
	res, err := peer.CallTool(t.Context(), &mcp.CallToolParams{Name: "read_pr", Arguments: map[string]any{"owner": "o", "repo": "r", "index": 1}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Len(t, res.Content, 1)
	content, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.Contains(t, content.Text, `"findings_error":"REST returned 403`)
}

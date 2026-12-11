// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPITaskManagementPrioritySubIssuesAndSavedViews(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	session := loginUser(t, user2.Name)
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)

	// 1. Create parent issue with priority Urgent (4)
	urgent := 4
	req := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{
		Title:    "Parent Epic Issue",
		Body:     "Track all sub-tasks",
		Priority: &urgent,
	}).AddTokenAuth(token)
	resp := MakeRequest(t, req, http.StatusCreated)
	var parent api.Issue
	DecodeJSON(t, resp, &parent)
	assert.Equal(t, 4, parent.Priority)
	assert.Equal(t, "urgent", parent.PriorityLabel)

	// 2. Create child issue directly linked via parent_index
	high := 3
	req = NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{
		Title:       "Child Task One",
		Priority:    &high,
		ParentIndex: &parent.Index,
	}).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusCreated)
	var child api.Issue
	DecodeJSON(t, resp, &child)
	assert.Equal(t, 3, child.Priority)

	// 3. List sub-issues on parent
	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues", parent.Index)).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusOK)
	var subIssues []api.IssueRef
	DecodeJSON(t, resp, &subIssues)
	require.Len(t, subIssues, 1)
	assert.Equal(t, child.Index, subIssues[0].Index)

	// 4. Verify parent summary and child parent_issue reference on GET
	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", parent.Index)).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusOK)
	var fetchedParent api.Issue
	DecodeJSON(t, resp, &fetchedParent)
	require.NotNil(t, fetchedParent.SubIssuesSummary)
	assert.Equal(t, 1, fetchedParent.SubIssuesSummary.Total)
	assert.Equal(t, 0, fetchedParent.SubIssuesSummary.Completed)

	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", child.Index)).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusOK)
	var fetchedChild api.Issue
	DecodeJSON(t, resp, &fetchedChild)
	require.NotNil(t, fetchedChild.ParentIssue)
	assert.Equal(t, parent.Index, fetchedChild.ParentIssue.Index)

	// 5. Update child priority via PATCH
	low := 1
	req = NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", child.Index), &api.EditIssueOption{
		Priority: &low,
	}).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusCreated)
	var updatedChild api.Issue
	DecodeJSON(t, resp, &updatedChild)
	assert.Equal(t, 1, updatedChild.Priority)
	assert.Equal(t, "low", updatedChild.PriorityLabel)

	// 6. Detach sub-issue
	req = NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues/%d", parent.Index, child.Index)).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNoContent)

	// 7. Saved views CRUD
	req = NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues/saved_views", &api.CreateSavedViewOption{
		Name:     "Urgent Open",
		Query:    "priority=urgent&state=open",
		SortType: "priority",
		ViewType: "list",
		IsShared: true,
	}).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusCreated)
	var view api.SavedView
	DecodeJSON(t, resp, &view)
	assert.Equal(t, "Urgent Open", view.Name)

	req = NewRequest(t, "GET", "/api/v1/repos/user2/repo1/issues/saved_views").AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusOK)
	var views []api.SavedView
	DecodeJSON(t, resp, &views)
	require.Len(t, views, 1)

	req = NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/saved_views/%d", view.ID)).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNoContent)

	// 8. MCP task tool: create, read, update
	text, isErr := callMCPTool(t, token, "task", map[string]any{
		"action": "create",
		"fields": map[string]any{"owner": "user2", "repo": "repo1", "title": "MCP Created Sub", "priority": "high", "parent_index": parent.Index},
	})
	require.False(t, isErr, text)
	assert.Contains(t, text, "MCP Created Sub")

	text, isErr = callMCPTool(t, token, "task", map[string]any{
		"action": "read",
		"fields": map[string]any{"owner": "user2", "repo": "repo1", "index": parent.Index},
	})
	require.False(t, isErr, text)
	assert.Contains(t, text, "MCP Created Sub")

	text, isErr = callMCPTool(t, token, "task", map[string]any{
		"action": "update",
		"fields": map[string]any{"owner": "user2", "repo": "repo1", "index": parent.Index, "priority": "medium"},
	})
	require.False(t, isErr, text)
	assert.Contains(t, text, `"priority":2`)
}

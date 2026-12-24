// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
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
	require.NotNil(t, child.ParentIssue)
	assert.Equal(t, parent.Index, child.ParentIssue.Index)

	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues", parent.Index)).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusOK)
	var subIssues []api.IssueRef
	DecodeJSON(t, resp, &subIssues)
	require.Len(t, subIssues, 1)
	assert.Equal(t, child.Index, subIssues[0].Index)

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

	low := 1
	req = NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", child.Index), &api.EditIssueOption{
		Priority: &low,
	}).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusCreated)
	var updatedChild api.Issue
	DecodeJSON(t, resp, &updatedChild)
	assert.Equal(t, 1, updatedChild.Priority)
	assert.Equal(t, "low", updatedChild.PriorityLabel)

	t.Run("RejectInvalidTaskBeforeWriting", func(t *testing.T) {
		const path = "/api/v1/repos/user2/repo1/issues"
		for _, tc := range []struct {
			issue  api.CreateIssueOption
			status int
		}{
			{api.CreateIssueOption{Title: "Unknown type", IssueType: "unknown"}, http.StatusBadRequest},
			{api.CreateIssueOption{Title: "Invalid date", StartDate: "2026-02-31"}, http.StatusBadRequest},
			{api.CreateIssueOption{Title: "Missing parent", ParentIndex: new(int64(99999))}, http.StatusNotFound},
			{api.CreateIssueOption{Title: "Pull request as parent", ParentIndex: new(int64(3))}, http.StatusBadRequest},
		} {
			MakeRequest(t, NewRequestWithJSON(t, "POST", path, &tc.issue).AddTokenAuth(token), tc.status)
			unittest.AssertNotExistsBean(t, &issues_model.Issue{RepoID: 1, Title: tc.issue.Title})
		}

		childPath := fmt.Sprintf("%s/%d", path, child.Index)
		req := NewRequestWithJSON(t, "PATCH", childPath, &api.EditIssueOption{Title: "Renamed", RecurRule: new("every minute")}).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusBadRequest)
		var saved api.Issue
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", childPath).AddTokenAuth(token), http.StatusOK), &saved)
		assert.Equal(t, child.Title, saved.Title)
	})

	t.Run("CrossRepoLinksStayPrivate", func(t *testing.T) {
		subIssuesURL := fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues", parent.Index)
		req := NewRequestWithJSON(t, "POST", subIssuesURL, &api.AddSubIssueOption{Owner: "user2", Repo: "repo2", SubIssueIndex: 2}).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusCreated)

		var refs []api.IssueRef
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", subIssuesURL).AddTokenAuth(token), http.StatusOK), &refs)
		assert.Len(t, refs, 2)
		user4Token := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", subIssuesURL).AddTokenAuth(user4Token), http.StatusOK), &refs)
		require.Len(t, refs, 1, "user4 can't read user2/repo2")
		assert.Equal(t, child.Index, refs[0].Index)
		var visible api.Issue
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", parent.Index)).AddTokenAuth(user4Token), http.StatusOK), &visible)
		require.NotNil(t, visible.SubIssuesSummary)
		assert.Equal(t, len(refs), visible.SubIssuesSummary.Total)
		doc := fmt.Sprintf("/user2/repo1/issues/%d.md", parent.Index)
		public := MakeRequest(t, NewRequest(t, "GET", doc), http.StatusOK).Body.String()
		assert.Contains(t, public, "Child Task One")
		assert.NotContains(t, public, "repo2")
		private := session.MakeRequest(t, NewRequest(t, "GET", doc), http.StatusOK).Body.String()
		assert.Contains(t, private, "/user2/repo2/issues/2.md")
		restricted := NewRequestWithJSON(t, "POST", "/api/v1/users/user2/tokens", api.CreateAccessTokenOption{
			Name: "task-reader", Scopes: []string{"read:issue", "read:repository"}, Repositories: []string{"user2/repo1"},
		}).AddBasicAuth("user2")
		scoped := DecodeJSON(t, MakeRequest(t, restricted, http.StatusCreated), api.AccessToken{})
		limited := MakeRequest(t, NewRequest(t, "GET", doc).AddTokenAuth(scoped.Token), http.StatusOK).Body.String()
		assert.Contains(t, limited, "Child Task One")
		assert.NotContains(t, limited, "repo2")

		var own api.Issue
		req = NewRequestWithJSON(t, "POST", "/api/v1/repos/user5/repo4/issues", &api.CreateIssueOption{Title: "user4's epic"}).AddTokenAuth(user4Token)
		DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &own)
		req = NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user5/repo4/issues/%d/sub_issues", own.Index), &api.AddSubIssueOption{Owner: "user2", Repo: "repo1", SubIssueIndex: child.Index}).AddTokenAuth(user4Token)
		MakeRequest(t, req, http.StatusForbidden)
		req = NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user5/repo4/issues/%d/sub_issues", own.Index), &api.AddSubIssueOption{Owner: "user2", Repo: "repo2", SubIssueIndex: 2}).AddTokenAuth(user4Token)
		MakeRequest(t, req, http.StatusNotFound)
	})

	req = NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues/%d", parent.Index, child.Index)).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNoContent)

	t.Run("DeletedParentReleasesChildren", func(t *testing.T) {
		createIssue := func(opts *api.CreateIssueOption) api.Issue {
			var created api.Issue
			DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", opts).AddTokenAuth(token), http.StatusCreated), &created)
			return created
		}
		epic := createIssue(&api.CreateIssueOption{Title: "Old epic"})
		task := createIssue(&api.CreateIssueOption{Title: "Moved task", ParentIndex: &epic.Index, IssueType: "task"})
		MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", epic.Index)).AddTokenAuth(token), http.StatusNoContent)

		newEpic := createIssue(&api.CreateIssueOption{Title: "New epic"})
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues", newEpic.Index), &api.AddSubIssueOption{SubIssueIndex: task.Index}).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusCreated)

		MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", task.Index)).AddTokenAuth(token), http.StatusNoContent)
		var refs []api.IssueRef
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/sub_issues", newEpic.Index)).AddTokenAuth(token), http.StatusOK), &refs)
		assert.Empty(t, refs)
	})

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

	text, isErr = callMCPTool(t, token, "task", map[string]any{
		"action": "update",
		"fields": map[string]any{"owner": "user2", "repo": "repo1", "index": parent.Index, "labels": []int64{1}},
	})
	require.False(t, isErr, text)
	var labels []api.Label
	text, isErr = callMCPTool(t, token, "task", map[string]any{
		"action": "update",
		"fields": map[string]any{"owner": "user2", "repo": "repo1", "index": parent.Index, "labels": []int64{}, "recur_rule": "bad"},
	})
	require.True(t, isErr, text)
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/labels", parent.Index)).AddTokenAuth(token), http.StatusOK), &labels)
	require.Len(t, labels, 1)
	assert.EqualValues(t, 1, labels[0].ID)
	for _, fields := range []map[string]any{{"prioirty": "low"}, {"parent_index": child.Index}} {
		fields["owner"], fields["repo"], fields["index"] = "user2", "repo1", parent.Index
		text, isErr = callMCPTool(t, token, "task", map[string]any{"action": "update", "fields": fields})
		assert.True(t, isErr, text)
	}

	text, isErr = callMCPTool(t, token, "find_work", map[string]any{
		"query": "type=issues&state=open&priority=medium",
	})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Parent Epic Issue")

	req = NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{
		Title:     "Weekly Cert Check",
		IssueType: "chore",
		RecurRule: "weekly",
		StartDate: "2026-11-11",
		Priority:  &high,
	}).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusCreated)
	var recurring api.Issue
	DecodeJSON(t, resp, &recurring)
	assert.Equal(t, "chore", recurring.IssueType)
	assert.Equal(t, "weekly", recurring.RecurRule)
	require.NotNil(t, recurring.StartDate)
	assert.Equal(t, "2026-11-11", recurring.StartDate.UTC().Format(time.DateOnly))
	closedState := "closed"
	req = NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", recurring.Index), &api.EditIssueOption{
		State: &closedState,
	}).AddTokenAuth(token)
	var closed api.Issue
	DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &closed)
	assert.Equal(t, recurring.IssueType, closed.IssueType)
	assert.Equal(t, recurring.StartDate, closed.StartDate)
	assert.Empty(t, closed.RecurRule)

	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", recurring.Index+1)).AddTokenAuth(token)
	resp = MakeRequest(t, req, http.StatusOK)
	var nextOccurrence api.Issue
	DecodeJSON(t, resp, &nextOccurrence)
	assert.Equal(t, "Weekly Cert Check", nextOccurrence.Title)
	assert.Equal(t, "open", string(nextOccurrence.State))
	assert.Equal(t, "chore", nextOccurrence.IssueType)
	assert.Equal(t, "weekly", nextOccurrence.RecurRule)

	openState := "open"
	for _, state := range []*string{&openState, &closedState} {
		req = NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", recurring.Index), &api.EditIssueOption{State: state}).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusCreated)
	}
	req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d", recurring.Index+2)).AddTokenAuth(token)
	MakeRequest(t, req, http.StatusNotFound)
}

func TestAPIMilestoneRollover(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)

	var sprint api.Milestone
	DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/milestones", &api.CreateMilestoneOption{Title: "Sprint 7"}).AddTokenAuth(token), http.StatusCreated), &sprint)
	var task api.Issue
	DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{Title: "Unfinished", Milestone: sprint.ID}).AddTokenAuth(token), http.StatusCreated), &task)
	rolloverURL := fmt.Sprintf("/api/v1/repos/user2/repo1/milestones/%d/rollover", sprint.ID)

	MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s?target_milestone_id=%d", rolloverURL, sprint.ID)).AddTokenAuth(token), http.StatusBadRequest)
	MakeRequest(t, NewRequest(t, "POST", rolloverURL+"?target_milestone_id=invalid").AddTokenAuth(token), http.StatusBadRequest)
	assert.False(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Milestone{ID: sprint.ID}).IsClosed)

	var result struct {
		Target api.Milestone `json:"target_milestone"`
		Moved  int           `json:"moved_issues"`
	}
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", rolloverURL).AddTokenAuth(token), http.StatusOK), &result)
	assert.Equal(t, "Sprint 8", result.Target.Title)
	assert.Equal(t, 1, result.Moved)
	assert.Equal(t, 1, result.Target.OpenIssues)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: task.ID, MilestoneID: result.Target.ID})
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Milestone{ID: sprint.ID}).IsClosed)
	MakeRequest(t, NewRequest(t, "POST", rolloverURL).AddTokenAuth(token), http.StatusConflict)
}

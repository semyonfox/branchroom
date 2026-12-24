// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssueFieldsEverywhere(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	owner := loginUser(t, "user2")
	token := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	reader := loginUser(t, "user5")
	readerToken := getTokenForLoggedInUser(t, reader, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	const api1 = "/api/v1/repos/user2/repo1"

	createField := func(name, kind string, options ...string) api.IssueField {
		req := NewRequestWithJSON(t, "POST", api1+"/issue_fields", &api.CreateIssueFieldOption{Name: name, Kind: api.IssueFieldKind(kind), Options: options}).AddTokenAuth(token)
		return *DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.IssueField{})
	}
	text := createField("Customer", "text")
	number := createField("Estimate", "number")
	date := createField("Review", "date")
	stage := createField("Stage", "select", "todo", "doing")
	blocked := createField("Blocked", "checkbox")

	MakeRequest(t, NewRequestWithJSON(t, "POST", api1+"/issue_fields", &api.CreateIssueFieldOption{Name: "X", Kind: "text"}).AddTokenAuth(readerToken), http.StatusForbidden)
	MakeRequest(t, NewRequestWithJSON(t, "POST", api1+"/issue_fields", &api.CreateIssueFieldOption{Name: "X", Kind: "text"}), http.StatusUnauthorized)
	// a writer sets values but does not manage fields, deleting one wipes its values everywhere
	writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), writer, perm.AccessModeWrite))
	writerToken := getUserToken(t, writer.Name, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/issue_fields/%d", api1, text.ID)).AddTokenAuth(writerToken), http.StatusForbidden)
	loginUser(t, writer.Name).MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user2/repo1/issues/fields/%d/delete", text.ID)), http.StatusForbidden)
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", api1+"/issues/1/fields", &api.SetIssueFieldsOption{Fields: []api.SetIssueFieldValue{{Field: "Customer", Value: "by a writer"}}}).AddTokenAuth(writerToken), http.StatusOK)
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", api1+"/issues/1/fields", &api.SetIssueFieldsOption{Fields: []api.SetIssueFieldValue{{Field: "Customer", Value: ""}}}).AddTokenAuth(writerToken), http.StatusOK)
	MakeRequest(t, NewRequest(t, "GET", api1+"/issue_fields"), http.StatusOK)
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", api1+"/issues/1/fields", &api.SetIssueFieldsOption{Fields: []api.SetIssueFieldValue{{Field: "Customer", Value: "x"}}}).AddTokenAuth(readerToken), http.StatusForbidden)
	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/issue_fields/%d", api1, text.ID)).AddTokenAuth(readerToken), http.StatusForbidden)

	set := func(tok string, status int, fields ...api.SetIssueFieldValue) *httptest.ResponseRecorder {
		return MakeRequest(t, NewRequestWithJSON(t, "PATCH", api1+"/issues/1/fields", &api.SetIssueFieldsOption{Fields: fields}).AddTokenAuth(tok), status)
	}
	values := []api.SetIssueFieldValue{
		{Field: "Customer", Value: `"; $(touch /tmp/x) #`},
		{Field: "Estimate", Value: "2.50"},
		{Field: "review", Value: "2026-03-01"},
		{Field: strconv.FormatInt(stage.ID, 10), Value: "doing"},
		{Field: "Blocked", Value: "true"},
	}
	got := DecodeJSON(t, set(token, http.StatusOK, values...), &[]api.IssueFieldValue{})
	byName := map[string]string{}
	for _, v := range *got {
		byName[v.Name] = v.Value
	}
	assert.Equal(t, map[string]string{"Customer": `"; $(touch /tmp/x) #`, "Estimate": "2.5", "Review": "2026-03-01", "Stage": "doing", "Blocked": "true"}, byName)
	issue := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", api1+"/issues/1").AddTokenAuth(token), http.StatusOK), &api.Issue{})
	assert.Len(t, issue.Fields, 5)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: 1, Type: issues_model.CommentTypeIssueField}, 7) // two from the writer above

	set(token, http.StatusUnprocessableEntity, api.SetIssueFieldValue{Field: "Nope", Value: "1"})
	set(token, http.StatusBadRequest, api.SetIssueFieldValue{Field: "Estimate", Value: "lots"})
	// a stale expected value changes nothing
	set(token, http.StatusConflict, api.SetIssueFieldValue{Field: "Estimate", Value: "8", Expected: new("1")}, api.SetIssueFieldValue{Field: "Customer", Value: "y"})
	set(token, http.StatusOK, api.SetIssueFieldValue{Field: "Estimate", Value: "3", Expected: new("2.5")})

	sidebar := func(sess *TestSession, field int64, value, expected string, status int) *httptest.ResponseRecorder {
		return sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/issues/1/fields", map[string]string{"field": strconv.FormatInt(field, 10), "value": value, "expected": expected}), status)
	}
	sidebar(owner, date.ID, "2026-04-01", "2026-03-01", http.StatusOK)
	resp := sidebar(owner, date.ID, "2026-05-01", "2026-03-01", http.StatusConflict)
	assert.Contains(t, resp.Body.String(), `"current":"2026-04-01"`)
	sidebar(reader, date.ID, "2026-05-01", "2026-04-01", http.StatusForbidden)
	sidebar(owner, blocked.ID, "", "true", http.StatusOK)

	// table edits, one fresh row and one stale
	type tableResult struct {
		Index    int64             `json:"index"`
		Conflict bool              `json:"conflict"`
		Error    string            `json:"error"`
		Cells    map[string]string `json:"cells"`
	}
	table := func(sess *TestSession, column, value string, status int, rows ...map[string]any) []tableResult {
		resp := sess.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1/issues/table", map[string]any{"column": column, "value": value, "rows": rows}), status)
		if status != http.StatusOK {
			return nil
		}
		return DecodeJSON(t, resp, &struct {
			Results []tableResult `json:"results"`
		}{}).Results
	}
	col := fmt.Sprintf("field.%d", number.ID)
	results := table(owner, col, "5", http.StatusOK, map[string]any{"index": 1, "expected": "3"}, map[string]any{"index": 4, "expected": "9"})
	require.Len(t, results, 2)
	assert.False(t, results[0].Conflict)
	assert.Equal(t, "5", results[0].Cells[col])
	assert.True(t, results[1].Conflict)
	assert.Empty(t, results[1].Cells[col])
	results = table(owner, "title", "Renamed in table", http.StatusOK, map[string]any{"index": 1, "expected": "wrong title"})
	assert.True(t, results[0].Conflict)
	// several people save the same cell at once, one wins and the others hear about it
	const editors = 4
	saved := make(chan bool, editors)
	var wg sync.WaitGroup
	for i := range editors {
		wg.Go(func() {
			res := table(loginUser(t, "user2"), "priority", strconv.Itoa(i+1), http.StatusOK, map[string]any{"index": 4, "expected": "0"})
			saved <- len(res) == 1 && !res[0].Conflict && res[0].Error == ""
		})
	}
	wg.Wait()
	close(saved)
	winners := 0
	for ok := range saved {
		winners += util.Iif(ok, 1, 0)
	}
	assert.Equal(t, 1, winners)
	table(reader, col, "1", http.StatusForbidden, map[string]any{"index": 1, "expected": "5"})

	page := owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/issues?layout=table&columns=title,%s&field.%d=doing", col, stage.ID)), http.StatusOK).Body.String()
	assert.Contains(t, page, `id="issue-table"`)
	assert.Contains(t, page, "issue1")
	assert.NotContains(t, page, "issue5", "the field filter applies to the table")
	owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/issues/views", map[string]string{"name": "Closed table", "query": "state=closed&layout=table"}), http.StatusSeeOther)
	link, _ := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues"), http.StatusOK).Body).doc.Find(".task-saved-view-pill a").Attr("href")
	assert.Equal(t, "/user2/repo1/issues?state=closed&layout=table", link)
	sorted := owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/issues?sort=field-%d-desc", number.ID)), http.StatusOK).Body.String()
	assert.Contains(t, sorted, "issue1")

	out, failed := callMCPTool(t, token, "task", map[string]any{"action": "create", "fields": map[string]any{"owner": "user2", "repo": "repo1", "title": "from MCP", "custom_fields": map[string]any{"Stage": "todo", "Estimate": "1"}}})
	require.False(t, failed, out)
	var created api.Issue
	require.NoError(t, json.Unmarshal([]byte(out), &created))
	assert.Len(t, created.Fields, 2)
	out, failed = callMCPTool(t, token, "task", map[string]any{"action": "update", "fields": map[string]any{"owner": "user2", "repo": "repo1", "index": created.Index, "custom_fields": map[string]any{"Stage": "nope"}}})
	assert.True(t, failed, out)
	out, failed = callMCPTool(t, token, "task", map[string]any{"action": "update", "fields": map[string]any{
		"owner": "user2", "repo": "repo1", "index": created.Index, "start_date": "2026-02-31", "custom_fields": map[string]string{"Estimate": "9"},
	}})
	assert.True(t, failed, out)
	reloaded := DecodeJSON(t, MakeRequest(t, NewRequestf(t, "GET", api1+"/issues/%d", created.Index).AddTokenAuth(token), http.StatusOK), &api.Issue{})
	assert.Equal(t, created.Fields, reloaded.Fields)
	out, failed = callMCPTool(t, token, "task", map[string]any{"action": "update", "fields": map[string]any{
		"owner": "user2", "repo": "repo1", "index": created.Index, "labels": []int{99999}, "custom_fields": map[string]string{"Estimate": "9"},
	}})
	assert.True(t, failed, out)
	assert.Contains(t, out, "updated custom fields")
	out, failed = callMCPTool(t, token, "task", map[string]any{"action": "fields", "fields": map[string]any{"owner": "user2", "repo": "repo1"}})
	require.False(t, failed, out)
	assert.Contains(t, out, `"Blocked"`)

	owner.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user2/repo1/issues/fields/%d/delete", stage.ID)), http.StatusOK)
	unittest.AssertNotExistsBean(t, &issues_model.IssueFieldValue{FieldID: stage.ID})
	reader.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user2/repo1/issues/fields/%d/delete", text.ID)), http.StatusForbidden)
}

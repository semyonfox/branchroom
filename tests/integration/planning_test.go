// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanning(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	// user4 keeps the code of the private org3/repo3 and loses its issues
	_, err := db.Exec(t.Context(), "UPDATE team SET authorize = ? WHERE id = ?", perm.AccessModeNone, 2)
	require.NoError(t, err)
	_, err = db.GetEngine(t.Context()).In("type", unit.TypeIssues, unit.TypePullRequests).Delete(&organization.TeamUnit{TeamID: 2})
	require.NoError(t, err)
	require.NoError(t, issues_model.NewMilestone(t.Context(), &issues_model.Milestone{RepoID: 3, Name: "Spring gala"}))
	require.NoError(t, issues_model.NewMilestone(t.Context(), &issues_model.Milestone{RepoID: 1, Name: "spring Gala"}))

	owner, outsider := loginUser(t, "user2"), loginUser(t, "user4")
	outsider.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3"), http.StatusOK)
	MakeRequest(t, NewRequest(t, "GET", "/planning"), http.StatusSeeOther)

	type row struct {
		ID      int64             `json:"id"`
		Index   int64             `json:"index"`
		EditURL string            `json:"editUrl"`
		Cells   map[string]string `json:"cells"`
	}
	rows := func(sess *TestSession, query string) (list []row) {
		doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/planning"+query), http.StatusOK).Body)
		if props, ok := doc.doc.Find("#issue-table").Attr("data-props"); ok {
			var data struct {
				Rows []row `json:"rows"`
			}
			require.NoError(t, json.Unmarshal([]byte(props), &data))
			list = data.Rows
		}
		return list
	}
	repos := func(list []row) map[string]bool {
		out := map[string]bool{}
		for _, r := range list {
			out[r.Cells["repo"]] = true
		}
		return out
	}

	question := &issues_model.Issue{RepoID: 1, Index: 901, PosterID: 2, Title: "How deep is the pool?"}
	require.NoError(t, db.Insert(t.Context(), question))
	require.NoError(t, db.Insert(t.Context(), &issues_model.Question{IssueID: question.ID, RepoID: 1}))
	before := rows(owner, "?state=all")
	for _, r := range before {
		assert.NotEqual(t, question.ID, r.ID, "a question is not planned work")
	}
	assert.True(t, repos(before)["org3/repo3"])
	assert.True(t, repos(before)["user2/repo1"])
	for _, query := range []string{"?state=all", "?state=all&scope=all", "?state=all&scope=all&repo=org3/repo3"} {
		assert.False(t, repos(rows(outsider, query))["org3/repo3"], query)
	}
	for _, r := range rows(outsider, "?scope=all&repo=user2/repo1") {
		assert.Empty(t, r.EditURL, "reading is not editing")
	}

	owned := owner.MakeRequest(t, NewRequest(t, "GET", "/planning?view=milestones&q=gala"), http.StatusOK).Body
	groups := NewHTMLParser(t, owned).doc.Find(".forge-planning-milestones > li")
	assert.Equal(t, 1, groups.Length(), "the same name is one milestone")
	assert.Equal(t, 2, groups.Find("ul > li").Length())
	hidden := outsider.MakeRequest(t, NewRequest(t, "GET", "/planning?view=milestones&scope=all"), http.StatusOK).Body.String()
	assert.Contains(t, hidden, "spring Gala")
	assert.NotContains(t, hidden, "org3/repo3")

	// an edit goes to the row's own repository, and leaves the order alone
	edited := before[len(before)-1]
	require.NotEmpty(t, edited.EditURL)
	owner.MakeRequest(t, NewRequestWithJSON(t, "POST", edited.EditURL, map[string]any{
		"column": "title", "value": "Moved to the big pool",
		"rows": []map[string]any{{"index": edited.Index, "expected": edited.Cells["title"]}},
	}), http.StatusOK)
	after := rows(owner, "?state=all")
	require.Len(t, after, len(before))
	for i := range before {
		assert.Equal(t, before[i].ID, after[i].ID)
	}
	assert.Equal(t, "Moved to the big pool", after[len(after)-1].Cells["title"])
	owner.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3/issues/table"), http.StatusOK)
	outsider.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3/issues/table"), http.StatusNotFound)

	owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/planning/views", map[string]string{"name": "Gala work", "query": "milestone=spring+gala"}), http.StatusSeeOther)
	view := unittest.AssertExistsAndLoadBean(t, &issues_model.SavedView{Name: "Gala work", UserID: 2})
	link, _ := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/planning"), http.StatusOK).Body).doc.Find(".task-saved-view-pill a").Attr("href")
	assert.Equal(t, "/planning?milestone=spring+gala", link)
	assert.NotContains(t, outsider.MakeRequest(t, NewRequest(t, "GET", "/planning"), http.StatusOK).Body.String(), "Gala work")
	deleteURL := fmt.Sprintf("/planning/views/%d/delete", view.ID)
	outsider.MakeRequest(t, NewRequest(t, "POST", deleteURL), http.StatusNotFound)
	owner.MakeRequest(t, NewRequest(t, "POST", deleteURL), http.StatusSeeOther)
	unittest.AssertNotExistsBean(t, &issues_model.SavedView{ID: view.ID})
}

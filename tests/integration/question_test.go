// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuestions(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	const (
		web   = "/user2/repo1"
		api1  = "/api/v1/repos/user2/repo1"
		title = "How do I rotate the zebra key"
	)
	owner, asker, other := loginUser(t, "user2"), loginUser(t, "user5"), loginUser(t, "user4")
	token := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	askerToken := getTokenForLoggedInUser(t, asker, auth_model.AccessTokenScopeWriteIssue)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	setEnabled := func(enabled bool) {
		issuesUnit := repo.MustGetUnit(t.Context(), unit.TypeIssues)
		issuesUnit.IssuesConfig().EnableQuestions = enabled
		require.NoError(t, repo_model.UpdateRepoUnitConfig(t.Context(), issuesUnit))
	}
	page := func(session *TestSession, link string) string {
		return session.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body.String()
	}
	openIssues := func() int {
		return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", api1).AddTokenAuth(token), http.StatusOK), &api.Repository{}).OpenIssues
	}
	numbers := func(query string) (ret []int64) {
		for _, issue := range DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", api1+"/issues?"+query).AddTokenAuth(token), http.StatusOK), []*api.Issue{}) {
			ret = append(ret, issue.Index)
		}
		return ret
	}

	// off by default, so there is no page and nothing can be asked
	asker.MakeRequest(t, NewRequest(t, "GET", web+"/questions"), http.StatusNotFound)
	asker.MakeRequest(t, NewRequestWithValues(t, "POST", web+"/questions/new", map[string]string{"title": title}), http.StatusNotFound)
	MakeRequest(t, NewRequestWithJSON(t, "POST", api1+"/issues", &api.CreateIssueOption{Title: title, IsQuestion: true}).AddTokenAuth(askerToken), http.StatusUnprocessableEntity)
	unittest.AssertNotExistsBean(t, &issues_model.Issue{RepoID: 1, Title: title})
	setEnabled(true)

	openBefore := openIssues()
	assert.Contains(t, page(asker, web+"/questions/new"), "Ask a question")
	asker.MakeRequest(t, NewRequestWithValues(t, "POST", web+"/questions/new", map[string]string{"title": title, "content": "It expired."}), http.StatusOK)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: 1, Title: title})
	link := fmt.Sprintf("%s/issues/%d", web, issue.Index)
	apiLink := fmt.Sprintf("%s/issues/%d", api1, issue.Index)

	// it has its own list and is in no issue list or count
	assert.Contains(t, page(asker, web+"/questions"), title)
	assert.NotContains(t, page(asker, web+"/issues"), title)
	assert.NotContains(t, page(asker, web+"/issues?q=zebra&state=all"), title)
	assert.NotContains(t, page(asker, web+"/issues.md"), title)
	assert.NotContains(t, page(owner, "/issues?type=your_repositories&q=zebra"), title)
	assert.Contains(t, page(asker, "/issues?type=created_by"), title)
	assert.Equal(t, openBefore, openIssues())
	assert.Equal(t, []int64{issue.Index}, numbers("type=questions"))
	assert.NotContains(t, numbers("type=issues"), issue.Index)
	assert.Contains(t, numbers(""), issue.Index)

	comment := func(session *TestSession, content string) int64 {
		return testIssueAddComment(t, session, link, content, "")
	}
	first, second := comment(owner, "Try the giraffe command."), comment(other, "Same here.")
	mark := func(session *TestSession, commentID int64, status int) {
		session.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/answer?comment_id=%d", link, commentID)), status)
	}
	answer := func() int64 {
		question := &issues_model.Question{}
		_, err := db.GetEngine(t.Context()).ID(issue.ID).Get(question)
		require.NoError(t, err)
		return question.AnswerCommentID
	}

	// only the asker and writers choose, and only a comment on this question
	mark(other, first, http.StatusNotFound)
	mark(asker, 2, http.StatusUnprocessableEntity) // a comment on issue 1
	assert.Zero(t, answer())
	assert.NotContains(t, page(other, link), "Mark as answer")
	assert.Contains(t, page(asker, link), "Mark as answer")
	mark(asker, second, http.StatusOK)
	mark(asker, first, http.StatusOK)
	assert.Equal(t, first, answer())
	body := page(other, link)
	assert.Contains(t, body, "Answered by")
	assert.Less(t, strings.Index(body, "Answered by"), strings.Index(body, fmt.Sprintf(`id="issuecomment-%d"`, first)))
	assert.Contains(t, body, fmt.Sprintf(`href="#issuecomment-%d"`, first))

	// an answered question is found by the words of its answer
	assert.Contains(t, page(other, web+"/questions?q=giraffe"), title)
	assert.Contains(t, page(other, web+"/questions?state=answered"), title)
	assert.NotContains(t, page(other, web+"/questions?state=unanswered"), title)

	// making it an issue and turning it back keeps everything, the answer too
	convert := func(session *TestSession, isQuestion bool, status int) {
		session.MakeRequest(t, NewRequestWithValues(t, "POST", link+"/question", map[string]string{"is_question": strconv.FormatBool(isQuestion)}), status)
	}
	convert(asker, false, http.StatusNotFound)
	convert(owner, false, http.StatusOK)
	assert.Contains(t, page(asker, web+"/issues"), title)
	assert.NotContains(t, page(asker, web+"/questions"), title)
	assert.NotContains(t, page(asker, link), "Answered by")
	assert.Equal(t, openBefore+1, openIssues())
	mark(owner, second, http.StatusNotFound)
	convert(owner, true, http.StatusOK)
	assert.Equal(t, first, answer())
	assert.Contains(t, page(asker, link), "Answered by")

	// a deleted answer is no answer
	owner.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/comments/%d/delete", web, first)), http.StatusOK)
	assert.Zero(t, answer())
	assert.Contains(t, page(other, web+"/questions?state=unanswered"), title)

	// REST does the same with the same rights
	edit := func(tok string, opts *api.EditIssueOption, status int) *api.Issue {
		resp := MakeRequest(t, NewRequestWithJSON(t, "PATCH", apiLink, opts).AddTokenAuth(tok), status)
		if status != http.StatusCreated {
			return nil
		}
		return DecodeJSON(t, resp, &api.Issue{})
	}
	edit(askerToken, &api.EditIssueOption{IsQuestion: new(false)}, http.StatusForbidden)
	edit(askerToken, &api.EditIssueOption{AnswerCommentID: new(int64(2))}, http.StatusUnprocessableEntity)
	assert.Equal(t, second, edit(askerToken, &api.EditIssueOption{AnswerCommentID: &second}, http.StatusCreated).Question.AnswerCommentID)
	assert.Zero(t, edit(askerToken, &api.EditIssueOption{AnswerCommentID: new(int64(0))}, http.StatusCreated).Question.AnswerCommentID)
	assert.Nil(t, edit(token, &api.EditIssueOption{IsQuestion: new(false)}, http.StatusCreated).Question)
	edit(token, &api.EditIssueOption{AnswerCommentID: &second}, http.StatusUnprocessableEntity)
	assert.NotNil(t, edit(token, &api.EditIssueOption{IsQuestion: new(true)}, http.StatusCreated).Question)

	// turned off, the questions already asked stay
	setEnabled(false)
	assert.Contains(t, page(other, web+"/questions"), title)
	assert.NotContains(t, page(asker, web+"/questions"), "Ask a question")

	MakeRequest(t, NewRequest(t, "DELETE", apiLink).AddTokenAuth(token), http.StatusNoContent)
	unittest.AssertCount(t, &issues_model.Question{}, 0)
}

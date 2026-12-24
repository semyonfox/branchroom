// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/preview"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPullPreview(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Actions.PreviewLimit, 1)()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		session := loginUser(t, user2.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteIssue)
		apiRepo := createActionsTestRepo(t, token, "pull-previews", false)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: apiRepo.ID})
		runner := newMockRunner()
		runner.registerAsRepoRunner(t, repo.OwnerName, repo.Name, "preview-runner", []string{"ubuntu-latest"}, false)
		for _, name := range []string{"preview-start", "preview-stop"} {
			createWorkflowFile(t, token, repo.OwnerName, repo.Name, ".gitea/workflows/"+name+".yml", getWorkflowCreateFileOptions(user2, "main", "add "+name, `on:
  workflow_dispatch:
    inputs:
      preview_id: {required: true}
      head_sha: {required: true}
jobs:
  preview:
    runs-on: ubuntu-latest
    steps: [{run: echo}]
`))
		}

		openPull := func(branch string) *issues_model.PullRequest {
			opts := getWorkflowCreateFileOptions(user2, "main", "change", branch)
			opts.NewBranchName = branch
			createWorkflowFile(t, token, repo.OwnerName, repo.Name, branch+".txt", opts)
			req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls", repo.FullName()), &api.CreatePullRequestOption{Head: branch, Base: "main", Title: branch}).AddTokenAuth(token)
			created := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.PullRequest{})
			return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, Index: created.Index})
		}
		pullLink := func(pr *issues_model.PullRequest) string {
			return fmt.Sprintf("/%s/pulls/%d", repo.FullName(), pr.Index)
		}
		getPreview := func(pr *issues_model.PullRequest) *actions_model.Preview {
			return unittest.AssertExistsAndLoadBean(t, &actions_model.Preview{PullID: pr.ID})
		}
		finish := func(task *runnerv1.Task, result runnerv1.Result) {
			runner.execTask(t, task, &mockTaskOutcome{result: result})
			require.NoError(t, preview.RefreshAll(t.Context()))
		}
		report := func(taskToken string, id int64, afterURL string, status int) {
			MakeRequest(t, NewRequestWithJSON(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/previews/%d", repo.FullName(), id), api.ReportPreviewOption{
				BeforeURL: "https://before.example.com", AfterURL: afterURL, LoginURL: "https://after.example.com/login?secret",
			}).AddTokenAuth(taskToken), status)
		}

		first, second := openPull("first"), openPull("second")
		head := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pullLink(first)), http.StatusOK).Body).Find("#pull-preview button").AttrOr("data-url", "")
		require.Contains(t, head, "/preview/start?head=")
		loginUser(t, "user5").MakeRequest(t, NewRequest(t, "POST", head), http.StatusNotFound)
		session.MakeRequest(t, NewRequest(t, "POST", pullLink(first)+"/preview/start?head=0123"), http.StatusBadRequest) // not the commit that was looked at
		session.MakeRequest(t, NewRequest(t, "POST", head), http.StatusOK)

		start := runner.fetchTask(t)
		p := getPreview(first)
		inputs := start.Context.GetFields()["event"].GetStructValue().GetFields()["inputs"].GetStructValue().GetFields()
		assert.Equal(t, strconv.FormatInt(p.ID, 10), inputs["preview_id"].GetStringValue())
		assert.Equal(t, p.HeadSHA, inputs["head_sha"].GetStringValue())
		report(token, p.ID, "https://after.example.com", http.StatusNotFound) // only the start job may
		report(start.Secrets["GITEA_TOKEN"], p.ID, "javascript:alert(1)", http.StatusBadRequest)
		report(start.Secrets["GITEA_TOKEN"], p.ID, "https://after.example.com", http.StatusNoContent)
		finish(start, runnerv1.Result_RESULT_SUCCESS)

		anonymous := MakeRequest(t, NewRequest(t, "GET", pullLink(first)), http.StatusOK).Body.String()
		assert.Contains(t, anonymous, `href="https://after.example.com"`)
		assert.NotContains(t, anonymous, "login?secret")
		assert.Contains(t, session.MakeRequest(t, NewRequest(t, "GET", pullLink(first)), http.StatusOK).Body.String(), "login?secret")
		shown := MakeRequest(t, NewRequestf(t, "GET", "/api/v1/repos/%s/pulls/%d/preview", repo.FullName(), first.Index), http.StatusOK).Body.String()
		assert.Contains(t, shown, `"state":"ready"`)
		assert.NotContains(t, shown, "login")

		// the label works like the button and says why nothing started
		label := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/labels", repo.FullName()), &api.CreateLabelOption{Name: preview.Label, Color: "#00aabb"}).AddTokenAuth(token), http.StatusCreated), &api.Label{})
		addLabel := func() {
			MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/issues/%d/labels", repo.FullName(), second.Index), &api.IssueLabelsOption{Labels: []any{label.ID}}).AddTokenAuth(token), http.StatusOK)
		}
		addLabel()
		refused := getPreview(second)
		assert.Equal(t, actions_model.PreviewStopped, refused.State)
		assert.Equal(t, preview.ReasonLimit, refused.Reason)
		runner.fetchNoTask(t)

		// closing removes the pair, and a failed removal is tried again and not hidden
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/%s/pulls/%d", repo.FullName(), first.Index), &api.EditPullRequestOption{State: new("closed")}).AddTokenAuth(token), http.StatusCreated)
		for try := 1; try <= 5; try++ {
			p = getPreview(first)
			assert.Equal(t, actions_model.PreviewStopping, p.State)
			assert.Equal(t, preview.ReasonClosed, p.Reason)
			assert.Empty(t, p.AfterURL)
			stop := runner.fetchTask(t)
			report(stop.Secrets["GITEA_TOKEN"], p.ID, "https://after.example.com", http.StatusNotFound)
			_, err := db.GetEngine(t.Context()).ID(p.ID).Cols("next_stop_unix").Update(&actions_model.Preview{NextStopUnix: 1})
			require.NoError(t, err)
			finish(stop, runnerv1.Result_RESULT_FAILURE)
		}
		assert.Equal(t, actions_model.PreviewStopFailed, getPreview(first).State)
		assert.Contains(t, MakeRequest(t, NewRequest(t, "GET", pullLink(first)), http.StatusOK).Body.String(), `id="pull-preview"`)
		session.MakeRequest(t, NewRequest(t, "POST", pullLink(first)+"/preview/stop"), http.StatusOK)
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_SUCCESS)
		assert.Equal(t, actions_model.PreviewStopped, getPreview(first).State)

		// there is room again, a push while it builds cancels the start and removes what is there
		MakeRequest(t, NewRequestf(t, "DELETE", "/api/v1/repos/%s/issues/%d/labels/%d", repo.FullName(), second.Index, label.ID).AddTokenAuth(token), http.StatusNoContent)
		addLabel()
		p = getPreview(second)
		assert.Equal(t, actions_model.PreviewStarting, p.State)
		createWorkflowFile(t, token, repo.OwnerName, repo.Name, "more.txt", getWorkflowCreateFileOptions(user2, "second", "more", "more"))
		require.Eventually(t, func() bool { return getPreview(second).State == actions_model.PreviewStopping }, 10*time.Second, 50*time.Millisecond)
		assert.Equal(t, preview.ReasonOutdated, getPreview(second).Reason)
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: p.StartRunID}).Status.IsCancelled())
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_SUCCESS)

		// clearing all labels removes it too
		MakeRequest(t, NewRequestf(t, "DELETE", "/api/v1/repos/%s/issues/%d/labels/%d", repo.FullName(), second.Index, label.ID).AddTokenAuth(token), http.StatusNoContent)
		addLabel()
		oldStart := getPreview(second).StartRunID
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_FAILURE)
		settings := session.MakeRequest(t, NewRequest(t, "GET", "/"+repo.FullName()+"/settings"), http.StatusOK)
		assert.Equal(t, 1, NewHTMLParser(t, settings.Body).Find("#delete-repo-modal .previews-left").Length())
		MakeRequest(t, NewRequestf(t, "DELETE", "/api/v1/repos/%s/issues/%d/labels", repo.FullName(), second.Index).AddTokenAuth(token), http.StatusNoContent)
		require.Equal(t, actions_model.PreviewStopping, getPreview(second).State)
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_SUCCESS)
		// a second attempt would bring the pair back without anything that ends it
		session.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/actions/runs/%d/rerun", repo.FullName(), oldStart)), http.StatusBadRequest)
		runner.fetchNoTask(t)

		// anyone who can read the repository can push to an agit pull request
		_, err := db.GetEngine(t.Context()).ID(second.ID).Cols("flow").Update(&issues_model.PullRequest{Flow: issues_model.PullRequestFlowAGit})
		require.NoError(t, err)
		addLabel()
		assert.Equal(t, preview.ReasonFork, getPreview(second).Reason)
		runner.fetchNoTask(t)
		assert.Contains(t, NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pullLink(second)), http.StatusOK).Body).Find("#pull-preview button").AttrOr("data-modal-confirm-content", ""), getPreview(second).HeadSHA[:10])
		_, err = db.GetEngine(t.Context()).ID(second.ID).Cols("flow").Update(&issues_model.PullRequest{Flow: issues_model.PullRequestFlowGithub})
		require.NoError(t, err)

		// expiry
		MakeRequest(t, NewRequestf(t, "DELETE", "/api/v1/repos/%s/issues/%d/labels/%d", repo.FullName(), second.Index, label.ID).AddTokenAuth(token), http.StatusNoContent)
		addLabel()
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_FAILURE)
		p = getPreview(second)
		assert.Equal(t, actions_model.PreviewFailed, p.State)
		_, err = db.GetEngine(t.Context()).ID(p.ID).Cols("expires_unix").Update(&actions_model.Preview{ExpiresUnix: 1})
		require.NoError(t, err)
		require.NoError(t, preview.RefreshAll(t.Context()))
		assert.Equal(t, preview.ReasonExpired, getPreview(second).Reason)
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_SUCCESS)
		assert.Equal(t, actions_model.PreviewStopped, getPreview(second).State)

		// a deleted pull request keeps its preview until the host is clean
		MakeRequest(t, NewRequestf(t, "DELETE", "/api/v1/repos/%s/issues/%d/labels/%d", repo.FullName(), second.Index, label.ID).AddTokenAuth(token), http.StatusNoContent)
		addLabel()
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_SUCCESS)
		MakeRequest(t, NewRequestf(t, "DELETE", "/api/v1/repos/%s/issues/%d", repo.FullName(), second.Index).AddTokenAuth(token), http.StatusNoContent)
		require.NoError(t, preview.RefreshAll(t.Context()))
		assert.Equal(t, actions_model.PreviewStopping, getPreview(second).State)
		finish(runner.fetchTask(t), runnerv1.Result_RESULT_SUCCESS)
		unittest.AssertNotExistsBean(t, &actions_model.Preview{PullID: second.ID})
	})
}

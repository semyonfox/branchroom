// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/taskagent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTaskAgentRun(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		session := loginUser(t, user2.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteIssue)
		reader := loginUser(t, "user5")
		readerToken := getTokenForLoggedInUser(t, reader, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: createActionsTestRepo(t, token, "task-agent", false).ID})
		apiRepo := "/api/v1/repos/user2/task-agent"

		bot := &user_model.User{Name: "fake-agent", Email: "fake-agent@example.com", Type: user_model.UserTypeBot}
		require.NoError(t, user_model.CreateUser(t.Context(), bot, &user_model.Meta{}, &user_model.CreateUserOverwriteOptions{IsActive: optional.Some(true)}))
		MakeRequest(t, NewRequestWithJSON(t, "PUT", apiRepo+"/collaborators/fake-agent", &api.AddCollaboratorOption{Permission: new(api.RepoWritePermissionWrite)}).AddTokenAuth(token), http.StatusNoContent)

		wf := "on:\n  workflow_dispatch:\n    inputs:\n      issue:\n        required: true\n      agent_run:\n        required: true\njobs:\n  work:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo working\n"
		createWorkflowFile(t, token, "user2", repo.Name, ".gitea/workflows/agent.yml", getWorkflowCreateFileOptions(user2, "main", "add agent", wf))
		runner := newMockRunner()
		runner.registerAsRepoRunner(t, "user2", repo.Name, "agent-runner", []string{"ubuntu-latest"}, false)

		connect := map[string]string{"username": "fake-agent", "workflow": "agent.yml"}
		reader.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/task-agent/settings/agents", connect), http.StatusNotFound)
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/task-agent/settings/agents", connect), http.StatusSeeOther)
		agent := unittest.AssertExistsAndLoadBean(t, &branchroom_model.TaskAgent{RepoID: repo.ID, UserID: bot.ID})

		hostile := "$(touch /tmp/pwned) `id`; rm -rf ~ && echo \"x\" | sh #{{ secrets.GITEA_TOKEN }}"
		created := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", apiRepo+"/issues", &api.CreateIssueOption{Title: hostile, Body: hostile}).AddTokenAuth(token), http.StatusCreated), &api.Issue{})
		other := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", apiRepo+"/issues", &api.CreateIssueOption{Title: "other"}).AddTokenAuth(token), http.StatusCreated), &api.Issue{})
		issuePath := fmt.Sprintf("%s/issues/%d", apiRepo, created.Index)
		assign := func(tok string, index int64, names ...string) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s/issues/%d", apiRepo, index), &api.EditIssueOption{Assignees: names}).AddTokenAuth(tok), http.StatusCreated)
		}
		loadRun := func() *branchroom_model.AgentRun {
			return unittest.AssertExistsAndLoadBean(t, &branchroom_model.AgentRun{IssueID: created.ID, AgentID: agent.ID})
		}
		runPath := func(suffix string) string { return fmt.Sprintf("%s/agent_runs/%d%s", issuePath, loadRun().ID, suffix) }
		claim := func(tok string, status int) string {
			resp := MakeRequest(t, NewRequest(t, "POST", runPath("/token")).AddTokenAuth(tok), status)
			if status != http.StatusCreated {
				return ""
			}
			return DecodeJSON(t, resp, &api.AgentRunToken{}).Token
		}
		report := func(tok, status string, code int) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", runPath(""), &api.ReportAgentRunOption{Status: api.AgentRunStatus(status)}).AddTokenAuth(tok), code)
		}

		// assigning twice queues one run and dispatches one workflow
		assign(token, created.Index, "fake-agent")
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: created.ID})
		require.NoError(t, taskagent.Start(t.Context(), user2, issue, agent))
		assign(token, created.Index, "fake-agent", "user2")
		run := loadRun()
		assert.Equal(t, branchroom_model.AgentRunQueued, run.Status)
		assert.Equal(t, 1, run.Attempt)
		task := runner.fetchTask(t)
		runner.fetchNoTask(t)
		_, _, actionRun := getTaskAndJobAndRunByTaskID(t, task.Id)
		assert.Equal(t, run.ActionRunID, actionRun.ID)
		var payload api.WorkflowDispatchPayload
		require.NoError(t, json.Unmarshal([]byte(actionRun.EventPayload), &payload))
		assert.Equal(t, map[string]any{"issue": strconv.FormatInt(created.Index, 10), "agent_run": strconv.FormatInt(run.ID, 10)}, payload.Inputs)
		assert.NotContains(t, actionRun.EventPayload, "pwned", "issue text never reaches the workflow")

		// only the job started for the run can claim, once
		jobToken := task.Secrets["GITEA_TOKEN"]
		claim(token, http.StatusForbidden)
		agentToken := claim(jobToken, http.StatusCreated)
		claim(jobToken, http.StatusConflict)
		assert.Equal(t, branchroom_model.AgentRunWorking, loadRun().Status)

		// the agent token works in its repository and nowhere else
		MakeRequest(t, NewRequestWithJSON(t, "POST", issuePath+"/comments", &api.CreateIssueCommentOption{Body: "on it"}).AddTokenAuth(agentToken), http.StatusCreated)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/issues/1").AddTokenAuth(agentToken), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues/1/comments", &api.CreateIssueCommentOption{Body: "x"}).AddTokenAuth(agentToken), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/repos", &api.CreateRepoOption{Name: "agent-repo"}).AddTokenAuth(agentToken), http.StatusForbidden)
		// an agent assigning itself starts nothing
		assign(agentToken, other.Index, "fake-agent")
		unittest.AssertNotExistsBean(t, &branchroom_model.AgentRun{IssueID: other.ID})
		runner.fetchNoTask(t)

		report(token, "done", http.StatusForbidden)
		report(agentToken, "needs_input", http.StatusOK)
		report(agentToken, "done", http.StatusOK)
		MakeRequest(t, NewRequest(t, "GET", issuePath).AddTokenAuth(agentToken), http.StatusUnauthorized)

		// retry needs write access and starts a new attempt with a new token
		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(readerToken), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusNoContent)
		assert.Equal(t, 2, loadRun().Attempt)
		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusBadRequest)
		task2 := runner.fetchTask(t)
		claim(jobToken, http.StatusForbidden)
		agentToken2 := claim(task2.Secrets["GITEA_TOKEN"], http.StatusCreated)

		// unassigning while it works revokes the token and cancels the workflow run
		assign(token, created.Index, "user2")
		run = loadRun()
		assert.Equal(t, branchroom_model.AgentRunCancelled, run.Status)
		assert.Zero(t, run.TokenID)
		MakeRequest(t, NewRequest(t, "GET", issuePath).AddTokenAuth(agentToken2), http.StatusUnauthorized)
		assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ActionRunID}).Status)
		runner.execTask(t, task, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
		assert.Equal(t, branchroom_model.AgentRunCancelled, loadRun().Status, "an older workflow ending does not settle a newer attempt")

		MakeRequest(t, NewRequest(t, "GET", issuePath+"/agent_runs").AddTokenAuth(readerToken), http.StatusOK)
		page := session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/task-agent/issues/%d", created.Index)), http.StatusOK).Body.String()
		assert.Contains(t, page, `data-testid="agent-run-status"`)
	})
}

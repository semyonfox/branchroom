// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	notify_service "gitea.dev/services/notify"
	"gitea.dev/services/taskagent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cancelWhileStarting makes the next workflow run find its agent run cancelled before its ID is stored
var cancelWhileStarting atomic.Bool

type cancelWhileStartingNotifier struct{ notify_service.NullNotifier }

func (*cancelWhileStartingNotifier) WorkflowRunStatusUpdate(ctx context.Context, repo *repo_model.Repository, _ *user_model.User, _ *actions_model.ActionRun) {
	if !cancelWhileStarting.CompareAndSwap(true, false) {
		return
	}
	run := new(branchroom_model.AgentRun)
	if has, err := db.GetEngine(ctx).Where("repo_id = ? AND status = ?", repo.ID, branchroom_model.AgentRunQueued).Get(run); err != nil || !has {
		return
	}
	_ = taskagent.Cancel(ctx, run, user_model.NewGhostUser())
}

func TestTaskAgentRun(t *testing.T) {
	notify_service.RegisterNotifier(&cancelWhileStartingNotifier{})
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

		workflowRun := func(id int64) *actions_model.ActionRun {
			return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: id})
		}
		// a cancel that lands while the workflow starts still stops the workflow
		cancelWhileStarting.Store(true)
		assign(token, created.Index, "user2", "fake-agent")
		assert.False(t, cancelWhileStarting.Load())
		run = loadRun()
		assert.Equal(t, branchroom_model.AgentRunCancelled, run.Status)
		assert.Zero(t, run.ActionRunID)
		started := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID}, unittest.OrderBy("id DESC"))
		assert.Equal(t, actions_model.StatusCancelled, started.Status)

		// a token that can't be revoked doesn't keep the workflow alive
		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusNoContent)
		claim(runner.fetchTask(t).Secrets["GITEA_TOKEN"], http.StatusCreated)
		func() {
			_, err := db.GetEngine(t.Context()).Exec("ALTER TABLE branchroom_token_identity RENAME TO branchroom_token_identity_away")
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(t.Context()).Exec("ALTER TABLE branchroom_token_identity_away RENAME TO branchroom_token_identity")
				require.NoError(t, err)
			}()
			require.Error(t, taskagent.Cancel(t.Context(), loadRun(), user2))
		}()
		assert.Equal(t, actions_model.StatusCancelled, workflowRun(loadRun().ActionRunID).Status)

		// closing the issue stops the agent
		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusNoContent)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", issuePath, &api.EditIssueOption{State: new("closed")}).AddTokenAuth(token), http.StatusCreated)
		assert.Equal(t, branchroom_model.AgentRunCancelled, loadRun().Status)
		assert.Equal(t, actions_model.StatusCancelled, workflowRun(loadRun().ActionRunID).Status)

		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusBadRequest)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", issuePath, &api.EditIssueOption{State: new("open")}).AddTokenAuth(token), http.StatusCreated)

		// a workflow that skips itself is over before its number is stored
		skipped := strings.Replace(wf, "    runs-on", "    if: false\n    runs-on", 1)
		createWorkflowFile(t, token, "user2", repo.Name, ".gitea/workflows/skip.yml", getWorkflowCreateFileOptions(user2, "main", "add skipped agent", skipped))
		setWorkflow := func(name string) {
			_, err := db.GetEngine(t.Context()).ID(agent.ID).Cols("workflow_id").Update(&branchroom_model.TaskAgent{WorkflowID: name})
			require.NoError(t, err)
		}
		setWorkflow("skip.yml")
		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusNoContent)
		assert.Equal(t, branchroom_model.AgentRunFailed, loadRun().Status)
		setWorkflow("agent.yml")

		MakeRequest(t, NewRequest(t, "GET", issuePath+"/agent_runs").AddTokenAuth(readerToken), http.StatusOK)
		page := session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/task-agent/issues/%d", created.Index)), http.StatusOK).Body.String()
		assert.Contains(t, page, `data-testid="agent-run-status"`)

		MakeRequest(t, NewRequest(t, "POST", runPath("/retry")).AddTokenAuth(token), http.StatusNoContent)
		run = loadRun()
		require.NoError(t, taskagent.Disconnect(t.Context(), repo, user2, agent))
		unittest.AssertNotExistsBean(t, &branchroom_model.AgentRun{ID: run.ID})
		assert.Equal(t, actions_model.StatusCancelled, workflowRun(run.ActionRunID).Status)
	})
}

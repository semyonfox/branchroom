// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	"gitea.dev/actionslib/runner/v1/runnerv1connect"
	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/test"
	actions_service "gitea.dev/services/actions"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlainErrorReachesRunnerAsUnknownWithMessage(t *testing.T) {
	_, handler := NewRunnerServiceHandler()
	server := httptest.NewServer(handler)
	defer server.Close()

	client := runnerv1connect.NewRunnerServiceClient(connect.NewClient(connecthttp.NewTransport(server.Client(), server.URL)))
	_, err := client.Register(t.Context(), &runnerv1.RegisterRequest{})
	connectErr, ok := errors.AsType[*connect.Error](err)
	require.True(t, ok)
	assert.Equal(t, connect.CodeUnknown, connectErr.Code())
	assert.Equal(t, "missing runner token, name", connectErr.Message())
}

func TestApplyDeclareRequestToRunnerAdvertisedCapabilityEnablesCancelling(t *testing.T) {
	runner := &actions_model.ActionRunner{}
	req := &runnerv1.DeclareRequest{
		Version:      "1.2.3",
		Labels:       []string{"linux"},
		Capabilities: []string{runnerCapabilityCancelling, "other"},
	}

	cols := applyDeclareRequestToRunner(runner, req)
	assert.Equal(t, []string{"agent_labels", "version", "has_cancelling_support"}, cols)
	assert.True(t, runner.HasCancellingSupport)
	assert.Equal(t, "1.2.3", runner.Version)
	assert.Equal(t, []string{"linux"}, runner.AgentLabels)
}

func TestApplyDeclareRequestToRunnerMissingCapabilityDisablesCancelling(t *testing.T) {
	runner := &actions_model.ActionRunner{
		HasCancellingSupport: true,
	}
	req := &runnerv1.DeclareRequest{
		Version: "1.2.3",
		Labels:  []string{"linux"},
	}

	cols := applyDeclareRequestToRunner(runner, req)
	assert.Equal(t, []string{"agent_labels", "version", "has_cancelling_support"}, cols)
	assert.False(t, runner.HasCancellingSupport)
}

func TestApplyDeclareRequestToRunnerUnchangedCapabilityOmitsColumn(t *testing.T) {
	runner := &actions_model.ActionRunner{
		HasCancellingSupport: true,
	}
	req := &runnerv1.DeclareRequest{
		Version:      "1.2.3",
		Labels:       []string{"linux"},
		Capabilities: []string{runnerCapabilityCancelling},
	}

	cols := applyDeclareRequestToRunner(runner, req)
	assert.Equal(t, []string{"agent_labels", "version"}, cols)
	assert.True(t, runner.HasCancellingSupport)
}

func TestMain(m *testing.M) {
	unittest.MainTest(m)
}

func TestSharedRunnerFetchTask(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&actions_service.EmitJobsIfReadyByRun, func(int64) error { return nil })()
	runner := &actions_model.ActionRunner{UUID: "shared", Name: "shared", AgentLabels: []string{"probe"}}
	ctx := context.WithValue(t.Context(), runnerCtxKey{}, runner)
	require.NoError(t, db.Insert(ctx, runner))
	service := &Service{}
	const workflow = "on: workflow_dispatch\njobs: {check: {runs-on: probe, steps: [{run: echo done}]}}"
	for _, repoID := range []int64{1, 1, 1, 3} {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
		run := &actions_model.ActionRun{RepoID: repoID, OwnerID: repo.OwnerID, WorkflowRepoID: repoID, TriggerUserID: 2, WorkflowID: "ci.yml", Ref: "refs/heads/main", EventPayload: "{}", TriggerEvent: "workflow_dispatch", CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0"}
		require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(workflow), run, nil))
	}
	var version int64
	var order []int64
	for range 4 {
		resp, err := service.FetchTask(ctx, &runnerv1.FetchTaskRequest{TasksVersion: version})
		require.NoError(t, err)
		if resp.Task == nil {
			break
		}
		require.NotZero(t, resp.TasksVersion)
		version = resp.TasksVersion
		task := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: resp.Task.Id})
		order = append(order, task.RepoID)
		_, err = service.UpdateTask(ctx, &runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.ID, Result: runnerv1.Result_RESULT_SUCCESS}})
		require.NoError(t, err)
	}
	assert.Equal(t, []int64{1, 3, 1, 1}, order)
	idle, err := service.FetchTask(ctx, &runnerv1.FetchTaskRequest{TasksVersion: version})
	require.NoError(t, err)
	assert.Nil(t, idle.Task)
	latest, err := actions_model.GetTasksVersionByScope(ctx, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, latest, idle.TasksVersion)
}

func TestLateTaskReport(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&actions_service.EmitJobsIfReadyByRun, func(int64) error { return nil })()
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	sha, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch)
	require.NoError(t, err)
	run := &actions_model.ActionRun{
		RepoID: repo.ID, OwnerID: repo.OwnerID, WorkflowRepoID: repo.ID, TriggerUserID: repo.OwnerID,
		WorkflowID: "ci.yml", Ref: "refs/heads/main", EventPayload: "{}", Event: "workflow_dispatch",
		TriggerEvent: "workflow_dispatch", CommitSHA: sha,
	}
	const workflow = "on: workflow_dispatch\njobs: {check: {runs-on: probe, steps: [{run: echo done}]}}"
	require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(workflow), run, nil))
	service := &Service{}
	fetch := func(name string) (context.Context, int64) {
		t.Helper()
		runner := &actions_model.ActionRunner{UUID: name, Name: name, TokenHash: name, RepoID: repo.ID, AgentLabels: []string{"probe"}}
		require.NoError(t, db.Insert(ctx, runner))
		c := context.WithValue(ctx, runnerCtxKey{}, runner)
		resp, err := service.FetchTask(c, &runnerv1.FetchTaskRequest{})
		require.NoError(t, err)
		require.NotNil(t, resp.Task)
		return c, resp.Task.Id
	}
	old, first := fetch("first")
	require.NoError(t, actions_model.StopTask(ctx, first, actions_model.StatusFailure))
	run = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID})
	_, err = actions_service.RerunWorkflowRunJobs(ctx, repo, run, repo.MustOwner(ctx), nil)
	require.NoError(t, err)
	fresh, second := fetch("second")
	report := func(c context.Context, id int64) runnerv1.Result {
		resp, err := service.UpdateTask(c, &runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: id, Result: runnerv1.Result_RESULT_SUCCESS}})
		require.NoError(t, err)
		return resp.State.Result
	}
	require.Equal(t, runnerv1.Result_RESULT_SUCCESS, report(fresh, second))
	assert.Equal(t, runnerv1.Result_RESULT_FAILURE, report(old, first))
	statuses, err := git_model.GetLatestCommitStatus(ctx, repo.ID, run.CommitSHA, db.ListOptionsAll)
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.Equal(t, commitstatus.CommitStatusSuccess, statuses[0].State)
}

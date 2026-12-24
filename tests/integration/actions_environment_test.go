// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	"gitea.dev/cmd"
	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func environmentURL(repo *api.Repository, env string, rest ...string) string {
	u := fmt.Sprintf("/api/v1/repos/%s/environments/%s", repo.FullName, env)
	for _, r := range rest {
		u += "/" + r
	}
	return u
}

func putEnvironment(t *testing.T, token string, repo *api.Repository, env string, opts api.CreateOrUpdateEnvironmentOption) {
	MakeRequest(t, NewRequestWithJSON(t, "PUT", environmentURL(repo, env), opts).AddTokenAuth(token), http.StatusCreated)
}

func setEnvironmentValues(t *testing.T, token string, repo *api.Repository, env string, set map[string]string, remove ...string) *api.Environment {
	req := NewRequestWithJSON(t, "PATCH", environmentURL(repo, env, "values"), api.ChangeEnvironmentValuesOption{Set: set, Remove: remove}).AddTokenAuth(token)
	return DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.Environment{})
}

func TestActionsEnvironmentDeploys(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		token := getTokenForLoggedInUser(t, loginUser(t, user2.Name), auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
		apiRepo := createActionsTestRepo(t, token, "environment-deploys", false)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: apiRepo.ID})
		runner := newMockRunner()
		runner.registerAsRepoRunner(t, repo.OwnerName, repo.Name, "mock-runner", []string{"ubuntu-latest"}, false)

		putEnvironment(t, token, apiRepo, "staging", api.CreateOrUpdateEnvironmentOption{Branches: &[]string{}})
		setEnvironmentValues(t, token, apiRepo, "staging", map[string]string{"DB_URL": "staging-db", "Shared": "from-environment"})
		putEnvironment(t, token, apiRepo, "Production", api.CreateOrUpdateEnvironmentOption{RequireApproval: new(true), Branches: &[]string{"main"}})
		setEnvironmentValues(t, token, apiRepo, "production", map[string]string{"DB_URL": "production-db"})
		MakeRequest(t, NewRequestWithJSON(t, "PUT", fmt.Sprintf("/api/v1/repos/%s/actions/secrets/SHARED", apiRepo.FullName), api.CreateOrUpdateSecretOption{Data: "from-repo"}).AddTokenAuth(token), http.StatusCreated)

		const workflow = `on: [push, workflow_dispatch]
jobs:
  stage:
    runs-on: ubuntu-latest
    environment: staging
    steps: [{run: echo}]
  prod:
    needs: stage
    runs-on: ubuntu-latest
    environment:
      name: PRODUCTION
      url: https://example.com
    steps: [{run: echo}]
  hotfix:
    runs-on: ubuntu-latest
    environment: production
    steps: [{run: echo}]
`
		createWorkflowFile(t, token, repo.OwnerName, repo.Name, ".gitea/workflows/deploy.yml", getWorkflowCreateFileOptions(user2, "main", "add deploy", workflow))

		run := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "deploy.yml"})
		jobStatus := func(jobID string) actions_model.Status {
			run = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID})
			return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RunID: run.ID, JobID: jobID, RunAttemptID: run.LatestAttemptID}).Status
		}
		// held jobs show as waiting for approval before any runner asks for work, so the run page tells the truth
		assert.Equal(t, actions_model.StatusBlocked, jobStatus("hotfix"))

		stage := runner.fetchTask(t)
		assert.Equal(t, "staging-db", stage.Secrets["DB_URL"])
		assert.Equal(t, "from-environment", stage.Secrets["SHARED"], "an environment value overrides a same-named repository secret")
		runner.execTask(t, stage, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})

		assert.Equal(t, actions_model.StatusBlocked, jobStatus("prod"))
		runner.fetchNoTask(t) // both production jobs wait for a person, hotfix from the start and prod once stage is done
		pendingURL := fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/pending_deployments", apiRepo.FullName, run.ID)
		var pending []*api.PendingDeployment
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pendingURL).AddTokenAuth(token), http.StatusOK), &pending)
		require.Len(t, pending, 1)
		assert.Equal(t, "production", pending[0].Environment)
		assert.Len(t, pending[0].JobIDs, 2, "one approval covers every job of the run that deploys there")
		assert.True(t, pending[0].CanDecide)

		agentToken := &auth_model.AccessToken{UID: user2.ID, Name: "deploy-agent", Scope: auth_model.AccessTokenScopeAll, AgentIdentity: &api.AgentIdentity{Agent: "deployer"}}
		require.NoError(t, auth_model.NewAccessToken(t.Context(), agentToken))
		review := func(token, state string, status int) {
			MakeRequest(t, NewRequestWithJSON(t, "POST", pendingURL, api.ReviewPendingDeploymentsOption{Environments: []string{"production"}, State: state}).AddTokenAuth(token), status)
		}
		MakeRequest(t, NewRequest(t, "DELETE", environmentURL(apiRepo, "production")).AddTokenAuth(token), http.StatusBadRequest) // the held jobs would lose their gate
		review(agentToken.Token, "approved", http.StatusForbidden)                                                                // a person stays responsible for every deploy
		MakeRequest(t, NewRequestWithJSON(t, "PUT", environmentURL(apiRepo, "production"), api.CreateOrUpdateEnvironmentOption{RequireApproval: new(false)}).AddTokenAuth(agentToken.Token), http.StatusForbidden)
		MakeRequest(t, NewRequestWithJSON(t, "POST", environmentURL(apiRepo, "production", "tokens"), api.CreateEnvironmentTokenOption{Name: "agent"}).AddTokenAuth(agentToken.Token), http.StatusForbidden)
		review(token, "approved", http.StatusNoContent)
		review(token, "rejected", http.StatusNotFound)

		for range 2 {
			prod := runner.fetchTask(t)
			assert.Equal(t, "production-db", prod.Secrets["DB_URL"])
			assert.Equal(t, "from-repo", prod.Secrets["SHARED"])
			runner.execTask(t, prod, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
		}

		t.Run("RerunNeedsApprovalAgain", func(t *testing.T) {
			// a job without needs is queued for runners straight away on a rerun, so only the runner gate can hold it
			hotfix := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RunID: run.ID, JobID: "hotfix", RunAttemptID: run.LatestAttemptID})
			MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/jobs/%d/rerun", apiRepo.FullName, run.ID, hotfix.ID)).AddTokenAuth(token), http.StatusCreated)
			runner.fetchNoTask(t)
			run = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID})
			DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pendingURL).AddTokenAuth(token), http.StatusOK), &pending)
			require.Len(t, pending, 1)

			// the run page shows the waiting deployment and decides it through the web route
			runLink := fmt.Sprintf("/%s/actions/runs/%d", apiRepo.FullName, run.ID)
			var view struct {
				State struct {
					Run struct {
						PendingDeployments []struct {
							Environment string `json:"environment"`
							CanDecide   bool   `json:"canDecide"`
						} `json:"pendingDeployments"`
					} `json:"run"`
				} `json:"state"`
			}
			session := loginUser(t, user2.Name)
			DecodeJSON(t, session.MakeRequest(t, NewRequestWithJSON(t, "POST", runLink, map[string]any{}), http.StatusOK), &view)
			require.Len(t, view.State.Run.PendingDeployments, 1)
			assert.True(t, view.State.Run.PendingDeployments[0].CanDecide)
			session.MakeRequest(t, NewRequest(t, "POST", runLink+"/deployments/production/reject"), http.StatusOK)
			runner.fetchNoTask(t)
			rerun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RunID: run.ID, JobID: "hotfix", RunAttemptID: run.LatestAttemptID})
			assert.Equal(t, actions_model.StatusFailure, rerun.Status)
		})

		t.Run("OtherBranchCannotDeploy", func(t *testing.T) {
			doAPICreateFile(NewAPITestContext(t, user2.Name, repo.Name, auth_model.AccessTokenScopeWriteRepository), "feature.txt", &api.CreateFileOptions{
				FileOptions:   api.FileOptions{BranchName: "main", NewBranchName: "feature", Message: "feature"},
				ContentBase64: base64.StdEncoding.EncodeToString([]byte("feature")),
			})(t)
			featureRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, Ref: "refs/heads/feature"})
			stage := runner.fetchTask(t)
			runner.execTask(t, stage, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
			runner.fetchNoTask(t)
			for _, id := range []string{"prod", "hotfix"} {
				job := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RunID: featureRun.ID, JobID: id})
				assert.Equal(t, actions_model.StatusFailure, job.Status, "only main may deploy to production")
				summary := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJobSummary{JobID: job.ID})
				assert.Contains(t, summary.Content, "feature is not allowed to deploy to the production environment")
			}
		})

		var accesses []*api.EnvironmentAccess
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "production", "access")).AddTokenAuth(token), http.StatusOK), &accesses)
		require.Len(t, accesses, 2, "only the two approved jobs read production")
		assert.Equal(t, actions_model.EnvironmentAccessCI, accesses[0].Kind)

		t.Run("AgentWorksWithoutSeeingValues", func(t *testing.T) {
			call := func(tool string, args map[string]any) string {
				req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
					"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args},
				}).AddTokenAuth(agentToken.Token)
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("MCP-Protocol-Version", "2025-06-18")
				body := MakeRequest(t, req, http.StatusOK).Body.String()
				assert.NotContains(t, body, `"isError":true`, tool)
				return body
			}
			repoArgs := map[string]any{"owner": repo.OwnerName, "repo": repo.Name}
			listed := call("environments", repoArgs)
			assert.Contains(t, listed, "DB_URL")
			assert.NotContains(t, listed, "production-db")
			MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "staging", "values")).AddTokenAuth(agentToken.Token), http.StatusForbidden)

			dispatched := call("run_workflow", map[string]any{"owner": repo.OwnerName, "repo": repo.Name, "workflow": "deploy.yml", "ref": "main"})
			assert.Contains(t, dispatched, `\"name\":\"stage\"`)
			stage := runner.fetchTask(t)
			assert.Equal(t, "staging-db", stage.Secrets["DB_URL"], "the agent's run uses the values it can't read")
			runner.execTask(t, stage, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
			runner.fetchNoTask(t) // production still waits for the agent's person
		})

		t.Run("UndecryptableValuesFailTheJob", func(t *testing.T) {
			defer test.MockVariableValue(&setting.SecretKey, "a different key")()
			doAPICreateFile(NewAPITestContext(t, user2.Name, repo.Name, auth_model.AccessTokenScopeWriteRepository), "again.txt", &api.CreateFileOptions{
				FileOptions:   api.FileOptions{BranchName: "main", Message: "again"},
				ContentBase64: base64.StdEncoding.EncodeToString([]byte("again")),
			})(t)
			runner.fetchNoTask(t)
			latest := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, Title: "again"})
			job := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RunID: latest.ID, JobID: "stage"})
			assert.Equal(t, actions_model.StatusFailure, job.Status)
			summary := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJobSummary{JobID: job.ID})
			assert.Contains(t, summary.Content, "can't be decrypted")
		})
	})
}

func TestAPIEnvironmentValues(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	ownerToken := getUserToken(t, owner.Name, auth_model.AccessTokenScopeWriteRepository)
	apiRepo := &api.Repository{FullName: "user2/repo1"}
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "user2", Name: "repo1"})

	putEnvironment(t, ownerToken, apiRepo, "dev", api.CreateOrUpdateEnvironmentOption{PullAccess: new("write")})
	created := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev")).AddTokenAuth(ownerToken), http.StatusOK), &api.Environment{})
	assert.Equal(t, []string{"master"}, created.Branches, "only the default branch deploys until someone widens it")
	setEnvironmentValues(t, ownerToken, apiRepo, "dev", map[string]string{"API_KEY": "one"})
	env := setEnvironmentValues(t, ownerToken, apiRepo, "dev", map[string]string{"API_KEY": "two", "QUOTED": "it's \"x\"\nline"})
	assert.EqualValues(t, 2, env.Revision)

	pull := func(token, query string, status int) *api.EnvironmentValues {
		resp := MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev", "values")+query).AddTokenAuth(token), status)
		if status != http.StatusOK {
			return nil
		}
		return DecodeJSON(t, resp, &api.EnvironmentValues{})
	}

	t.Run("Revisions", func(t *testing.T) {
		assert.Equal(t, map[string]string{"API_KEY": "two", "QUOTED": "it's \"x\"\nline"}, pull(ownerToken, "", http.StatusOK).Values)
		assert.Equal(t, map[string]string{"API_KEY": "one"}, pull(ownerToken, "?revision=1", http.StatusOK).Values)
		pull(ownerToken, "?revision=9", http.StatusNotFound)

		resp := MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev", "values")+"?format=dotenv").AddTokenAuth(ownerToken), http.StatusOK)
		assert.Equal(t, "API_KEY='two'\nQUOTED=\"it's \\\"x\\\"\\nline\"\n", resp.Body.String())
		assert.Equal(t, "no-store", resp.Header().Get("Cache-Control"))

		setEnvironmentValues(t, ownerToken, apiRepo, "dev", nil, "QUOTED")
		MakeRequest(t, NewRequestWithJSON(t, "POST", environmentURL(apiRepo, "dev", "rollback"), api.RollbackEnvironmentOption{Revision: 1}).AddTokenAuth(ownerToken), http.StatusOK)
		assert.Equal(t, map[string]string{"API_KEY": "one"}, pull(ownerToken, "", http.StatusOK).Values)
		var revisions []*api.EnvironmentRevision
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev", "revisions")).AddTokenAuth(ownerToken), http.StatusOK), &revisions)
		require.Len(t, revisions, 4)
		assert.Equal(t, []string{"API_KEY"}, revisions[0].Set, "the rollback restored API_KEY")
		assert.Equal(t, []string{"QUOTED"}, revisions[1].Removed)
	})

	t.Run("BadChanges", func(t *testing.T) {
		change := func(opts api.ChangeEnvironmentValuesOption, status int) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", environmentURL(apiRepo, "dev", "values"), opts).AddTokenAuth(ownerToken), status)
		}
		change(api.ChangeEnvironmentValuesOption{Set: map[string]string{"GITHUB_TOKEN": "x"}}, http.StatusBadRequest)
		change(api.ChangeEnvironmentValuesOption{Set: map[string]string{"1BAD": "x"}}, http.StatusBadRequest)
		change(api.ChangeEnvironmentValuesOption{Set: map[string]string{"A": "x"}, Remove: []string{"A"}}, http.StatusBadRequest)
		change(api.ChangeEnvironmentValuesOption{Remove: []string{"NEVER_SET"}}, http.StatusNotFound)
		change(api.ChangeEnvironmentValuesOption{}, http.StatusBadRequest)
		change(api.ChangeEnvironmentValuesOption{Set: map[string]string{"A": "x"}, Revision: 1}, http.StatusConflict)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", environmentURL(apiRepo, "../dev"), api.CreateOrUpdateEnvironmentOption{}).AddTokenAuth(ownerToken), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", environmentURL(apiRepo, "bad!"), api.CreateOrUpdateEnvironmentOption{}).AddTokenAuth(ownerToken), http.StatusBadRequest)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", environmentURL(apiRepo, "dev"), api.CreateOrUpdateEnvironmentOption{Branches: &[]string{"[unclosed"}}).AddTokenAuth(ownerToken), http.StatusBadRequest)
	})

	t.Run("WhoCanPull", func(t *testing.T) {
		writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, writer, perm.AccessModeWrite))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, reader, perm.AccessModeRead))
		writerToken := getUserToken(t, writer.Name, auth_model.AccessTokenScopeWriteRepository)
		readerToken := getUserToken(t, reader.Name, auth_model.AccessTokenScopeWriteRepository)
		agent := &auth_model.AccessToken{UID: owner.ID, Name: "env-agent", Scope: auth_model.AccessTokenScopeAll, AgentIdentity: &api.AgentIdentity{Agent: "helper"}}
		require.NoError(t, auth_model.NewAccessToken(t.Context(), agent))

		pull(writerToken, "", http.StatusOK)
		pull(readerToken, "", http.StatusForbidden)
		pull(agent.Token, "", http.StatusForbidden)
		pull(getUserToken(t, owner.Name, auth_model.AccessTokenScopeReadRepository), "", http.StatusForbidden) // a read-only token
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", environmentURL(apiRepo, "dev", "values"), api.ChangeEnvironmentValuesOption{Set: map[string]string{"A": "x"}}).AddTokenAuth(agent.Token), http.StatusForbidden)
		MakeRequest(t, NewRequestWithJSON(t, "POST", environmentURL(apiRepo, "dev", "rollback"), api.RollbackEnvironmentOption{Revision: 1}).AddTokenAuth(agent.Token), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev", "values")), http.StatusUnauthorized)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", environmentURL(apiRepo, "dev", "values"), api.ChangeEnvironmentValuesOption{Set: map[string]string{"A": "x"}}).AddTokenAuth(writerToken), http.StatusForbidden)

		putEnvironment := func(opts api.CreateOrUpdateEnvironmentOption) {
			MakeRequest(t, NewRequestWithJSON(t, "PUT", environmentURL(apiRepo, "dev"), opts).AddTokenAuth(ownerToken), http.StatusOK)
		}
		putEnvironment(api.CreateOrUpdateEnvironmentOption{PullAccess: new("none")})
		pull(ownerToken, "", http.StatusForbidden) // only CI and environment tokens read it now
	})

	t.Run("EnvironmentToken", func(t *testing.T) {
		req := NewRequestWithJSON(t, "POST", environmentURL(apiRepo, "dev", "tokens"), api.CreateEnvironmentTokenOption{Name: "web server"}).AddTokenAuth(ownerToken)
		created := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.EnvironmentToken{})
		require.NotEmpty(t, created.Token)
		readWith := func(token, query string, status int) string {
			req := NewRequest(t, "GET", "/api/env/values"+query)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			return MakeRequest(t, req, status).Body.String()
		}
		assert.Equal(t, "export API_KEY='one'\n", readWith(created.Token, "?format=shell", http.StatusOK))
		readWith("", "", http.StatusUnauthorized)
		readWith(ownerToken, "", http.StatusUnauthorized) // an account token is not an environment token
		readWith(created.Token+"x", "", http.StatusUnauthorized)

		var tokens []*api.EnvironmentToken
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev", "tokens")).AddTokenAuth(ownerToken), http.StatusOK), &tokens)
		require.Len(t, tokens, 1)
		assert.Empty(t, tokens[0].Token, "the token is only shown once")
		assert.NotNil(t, tokens[0].LastUsed)

		_, err := db.GetEngine(t.Context()).ID(created.ID).Cols("expires_unix").Update(&actions_model.ActionEnvironmentToken{ExpiresUnix: timeutil.TimeStamp(time.Now().Add(-time.Minute).Unix())})
		require.NoError(t, err)
		readWith(created.Token, "", http.StatusUnauthorized)

		req = NewRequestWithJSON(t, "POST", environmentURL(apiRepo, "dev", "tokens"), api.CreateEnvironmentTokenOption{Name: "revoked"}).AddTokenAuth(ownerToken)
		revoked := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.EnvironmentToken{})
		readWith(revoked.Token, "", http.StatusOK)
		MakeRequest(t, NewRequestf(t, "DELETE", "%s/%d", environmentURL(apiRepo, "dev", "tokens"), revoked.ID).AddTokenAuth(ownerToken), http.StatusNoContent)
		readWith(revoked.Token, "", http.StatusUnauthorized)

		var accesses []*api.EnvironmentAccess
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", environmentURL(apiRepo, "dev", "access")).AddTokenAuth(ownerToken), http.StatusOK), &accesses)
		assert.Equal(t, actions_model.EnvironmentAccessToken, accesses[0].Kind)
		assert.Equal(t, revoked.ID, accesses[0].TokenID)
	})

	t.Run("Delete", func(t *testing.T) {
		MakeRequest(t, NewRequest(t, "DELETE", environmentURL(apiRepo, "dev")).AddTokenAuth(ownerToken), http.StatusNoContent)
		pull(ownerToken, "", http.StatusNotFound)
		unittest.AssertNotExistsBean(t, &actions_model.ActionEnvironmentValue{})
		unittest.AssertNotExistsBean(t, &actions_model.ActionEnvironmentToken{})
	})
}

func TestEnvironmentSettingsPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	session := loginUser(t, "user2")
	base := "/user2/repo1/settings/actions/environments"

	session.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK)
	resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/new", map[string]string{"name": "Staging"}), http.StatusSeeOther)
	assert.Equal(t, base+"/staging", resp.Header().Get("Location"))
	session.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/new", map[string]string{"name": "staging"}), http.StatusSeeOther)
	assert.Contains(t, session.GetCookieFlashMessage().ErrorMsg, "already exists")

	session.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/staging/values", map[string]string{"name": "DB_URL", "value": "postgres://db"}), http.StatusSeeOther)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/staging/values", map[string]string{"name": "GITHUB_X", "value": "x"}), http.StatusSeeOther)
	assert.NotEmpty(t, session.GetCookieFlashMessage().ErrorMsg)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/staging/rules", map[string]string{"require_approval": "on", "branches": "main", "pull_access": "write"}), http.StatusSeeOther)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/staging/tokens", map[string]string{"name": "server", "expires_in_days": "30"}), http.StatusSeeOther)
	assert.Contains(t, session.GetCookieFlashMessage().InfoMsg, actions_model.EnvironmentTokenPrefix)

	page := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", base+"/staging"), http.StatusOK).Body)
	assert.Equal(t, "DB_URL", page.Find(".item-title.tw-font-mono").Text())
	assert.NotContains(t, page.doc.Text(), "postgres://db", "the page never shows a value")
	assert.Equal(t, 1, page.Find(`input[name="require_approval"][checked]`).Length())

	t.Run("MissingEncryptionKey", func(t *testing.T) {
		defer test.MockVariableValue(&setting.SecretKey, "")()
		view := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", base+"/staging"), http.StatusOK).Body)
		assert.Contains(t, view.Find(".warning.message").Text(), "encryption key")
		assert.Empty(t, view.Find(`button[data-modal="#environment-value-modal"]`).Nodes)
		assert.Equal(t, "DB_URL", view.Find(".item-title.tw-font-mono").Text())
	})

	env := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionEnvironment{Name: "staging"})
	assert.True(t, env.RequireApproval)
	assert.Equal(t, perm.AccessModeWrite, env.PullAccess)

	session.MakeRequest(t, NewRequest(t, "POST", base+"/staging/values/remove?name=DB_URL"), http.StatusOK)
	session.MakeRequest(t, NewRequest(t, "POST", base+"/staging/rollback?revision=1"), http.StatusOK)
	values, err := actions_model.EnvironmentValues(t.Context(), unittest.AssertExistsAndLoadBean(t, &actions_model.ActionEnvironment{ID: env.ID}), 0)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"DB_URL": "postgres://db"}, values)

	other := loginUser(t, "user4")
	other.MakeRequest(t, NewRequest(t, "GET", base+"/staging"), http.StatusNotFound)
	other.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/staging/values", map[string]string{"name": "A", "value": "x"}), http.StatusNotFound)

	session.MakeRequest(t, NewRequest(t, "POST", base+"/staging/delete"), http.StatusOK)
	session.MakeRequest(t, NewRequest(t, "GET", base+"/staging"), http.StatusNotFound)
}

func TestEnvironmentCLI(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
		apiRepo := &api.Repository{FullName: "user2/repo1"}
		putEnvironment(t, token, apiRepo, "dev", api.CreateOrUpdateEnvironmentOption{PullAccess: new("write")})
		setEnvironmentValues(t, token, apiRepo, "dev", map[string]string{"API_KEY": "it's secret", "MULTI": "a\nb"})

		// a checkout that ignores .env and whose manifest asks for one more name than the environment has
		dir := t.TempDir()
		t.Chdir(dir)
		require.NoError(t, exec.Command("git", "init", "-q").Run())
		require.NoError(t, os.WriteFile(".gitignore", []byte(".env\n"), 0o644))
		require.NoError(t, os.MkdirAll(".branchroom", 0o755))
		require.NoError(t, os.WriteFile(".branchroom/env.yaml", []byte("dev: [API_KEY, MULTI, MISSING]\n"), 0o644))

		envCmd := func(args ...string) error {
			c := cmd.NewEnvCommand()
			c.HideHelp = true
			app := &cli.Command{Writer: io.Discard, ErrWriter: io.Discard, Commands: []*cli.Command{c}}
			return app.Run(t.Context(), append([]string{"prog", "env"}, args...))
		}
		account := []string{"--url", u.String(), "--token", token, "--repo", "user2/repo1", "--env", "dev"}

		err := envCmd(append([]string{"pull"}, account...)...)
		require.ErrorContains(t, err, "dev lacks MISSING")
		require.NoError(t, envCmd(append([]string{"pull", "--allow-missing"}, account...)...))
		content, err := os.ReadFile(".env")
		require.NoError(t, err)
		assert.Equal(t, "API_KEY=\"it's secret\"\nMULTI=\"a\\nb\"\n", string(content))
		info, err := os.Stat(".env")
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		require.NoError(t, os.WriteFile(".branchroom/env.yaml", []byte("dev: [API_KEY]\n"), 0o644))
		require.NoError(t, envCmd(append([]string{"check"}, account...)...))
		require.NoError(t, envCmd(append(append([]string{"run"}, account...), "--", "sh", "-c", `printf %s "$API_KEY" > out`)...))
		out, err := os.ReadFile("out")
		require.NoError(t, err)
		assert.Equal(t, "it's secret", string(out))
		exitCode := 0
		defer test.MockVariableValue(&cli.OsExiter, func(code int) { exitCode = code })()
		assert.Error(t, envCmd(append(append([]string{"run"}, account...), "--", "sh", "-c", "exit 3")...))
		assert.Equal(t, 3, exitCode, "the command's exit code is the CLI's exit code")

		req := NewRequestWithJSON(t, "POST", environmentURL(apiRepo, "dev", "tokens"), api.CreateEnvironmentTokenOption{Name: "cli"}).AddTokenAuth(token)
		envToken := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.EnvironmentToken{}).Token
		require.NoError(t, envCmd("pull", "--url", u.String(), "--token", envToken, "--out", "-", "--format", "json"))
		require.ErrorContains(t, envCmd("pull", "--url", u.String(), "--token", envToken+"x"), "401")
	})
}

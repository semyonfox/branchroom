// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	packages_model "gitea.dev/models/packages"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/automerge"
	"gitea.dev/services/automergequeue"
	packages_service "gitea.dev/services/packages"
	"gitea.dev/services/privatearea"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// every action on the fixed list leaves exactly one entry, whichever way it is done, and no entry carries a secret
func TestAuditLogFixedActions(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		const secret = "audit-must-not-see-this"
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		session := loginUser(t, user2.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeAll)
		created := createActionsTestRepo(t, token, "audited", false)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: created.ID})
		bot := &user_model.User{Name: "audited-agent", Email: "audited-agent@example.com", Type: user_model.UserTypeBot}
		require.NoError(t, user_model.CreateUser(t.Context(), bot, &user_model.Meta{}, &user_model.CreateUserOverwriteOptions{IsActive: optional.Some(true)}))
		MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/audited/collaborators/audited-agent", &api.AddCollaboratorOption{Permission: new(api.RepoWritePermissionWrite)}).AddTokenAuth(token), http.StatusNoContent)
		defer test.MockVariableValue(&automergequeue.AddToQueue, func(automergequeue.AutoMergeItem) {})()
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()

		apiCall := func(method, path string, body any, status int) func(*testing.T) {
			return func(t *testing.T) {
				MakeRequest(t, NewRequestWithJSON(t, method, "/api/v1/repos/"+path, body).AddTokenAuth(token), status)
			}
		}
		webPost := func(path string, form map[string]string, status int) func(*testing.T) {
			return func(t *testing.T) {
				session.MakeRequest(t, NewRequestWithValues(t, "POST", path, form), status)
			}
		}
		env := "user2/audited/environments/"
		web := "/user2/audited/settings/actions/environments"
		var run *actions_model.ActionRun
		decide := func(name, state string) func(*testing.T) {
			return func(t *testing.T) {
				path := fmt.Sprintf("user2/audited/actions/runs/%d/pending_deployments", run.ID)
				apiCall("POST", path, api.ReviewPendingDeploymentsOption{Environments: []string{name}, State: state}, http.StatusNoContent)(t)
			}
		}
		var issue *api.Issue
		assign := func(names ...string) func(*testing.T) {
			return func(t *testing.T) {
				apiCall("PATCH", fmt.Sprintf("user2/audited/issues/%d", issue.Index), &api.EditIssueOption{Assignees: names}, http.StatusCreated)(t)
			}
		}
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: 1, Index: 3})
		var remembered *http.Cookie

		headSHA, err := git.GetFullCommitID(t.Context(), repo, "refs/heads/main")
		require.NoError(t, err)
		scan := &branchroom_model.Scan{RepoID: repo.ID, ReporterID: 2, Ref: "refs/heads/main", Source: "scanner", HeadSHA: headSHA}
		require.NoError(t, db.Insert(t.Context(), scan))
		finding := &branchroom_model.Finding{ScanID: scan.ID, Fingerprint: strings.Repeat("a", 64), State: branchroom_model.FindingOpen, Severity: branchroom_model.FindingError}
		require.NoError(t, db.Insert(t.Context(), finding))
		setFinding := func(state string) func(*testing.T) {
			return apiCall("PATCH", fmt.Sprintf("user2/audited/findings/%d", finding.ID), map[string]string{"state": state}, http.StatusOK)
		}
		var areaParent *repo_model.Repository
		var area *branchroom_model.Area

		for _, tc := range []struct {
			action audit_model.Action
			do     func(*testing.T)
		}{
			{audit_model.UserSignIn, func(t *testing.T) {
				s := emptyTestSession(t)
				s.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/login", map[string]string{"user_name": "user4", "password": userPassword, "remember": "on"}), http.StatusSeeOther)
				remembered = s.GetRawCookie(setting.CookieRememberName)
			}},
			{audit_model.UserSignInRemembered, func(t *testing.T) {
				s := emptyTestSession(t)
				u, _ := url.Parse(setting.AppURL)
				s.jar.SetCookies(u, []*http.Cookie{remembered})
				s.MakeRequest(t, NewRequest(t, "GET", "/user/login"), http.StatusSeeOther)
			}},
			{audit_model.UserSignInFailPassword, func(t *testing.T) {
				for range 3 {
					MakeRequest(t, NewRequestWithValues(t, "POST", "/user/login", map[string]string{"user_name": "user5", "password": secret}), http.StatusOK)
				}
				MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddBasicAuth("user5", secret), http.StatusUnauthorized)
			}},
			{audit_model.RepositoryPublicAccess, func(t *testing.T) {
				form := map[string]string{fmt.Sprintf("repo-unit-access-%d", unit.TypeIssues): "everyone-read"}
				webPost("/user2/audited/settings/public_access", form, http.StatusSeeOther)(t)
				webPost("/user2/audited/settings/public_access", form, http.StatusSeeOther)(t) // nothing changed
			}},
			{audit_model.EnvironmentCreate, apiCall("PUT", env+"live", api.CreateOrUpdateEnvironmentOption{RequireApproval: new(true)}, http.StatusCreated)},
			{audit_model.EnvironmentCreate, webPost(web+"/new", map[string]string{"name": "test"}, http.StatusSeeOther)},
			{audit_model.EnvironmentRules, webPost(web+"/test/rules", map[string]string{"require_approval": "on", "branches": "main", "pull_access": "write"}, http.StatusSeeOther)},
			{audit_model.EnvironmentRules, apiCall("PUT", env+"test", api.CreateOrUpdateEnvironmentOption{PullAccess: new("admin")}, http.StatusOK)},
			{audit_model.EnvironmentValues, webPost(web+"/test/values", map[string]string{"name": "DB_URL", "value": secret}, http.StatusSeeOther)},
			{audit_model.EnvironmentValues, apiCall("PATCH", env+"test/values", api.ChangeEnvironmentValuesOption{Set: map[string]string{"DB_URL": secret + "-2"}}, http.StatusOK)},
			{audit_model.EnvironmentRollback, webPost(web+"/test/rollback?revision=1", nil, http.StatusOK)},
			{audit_model.EnvironmentRollback, apiCall("POST", env+"test/rollback", api.RollbackEnvironmentOption{Revision: 2}, http.StatusOK)},
			{audit_model.EnvironmentTokenAdd, apiCall("POST", env+"test/tokens", api.CreateEnvironmentTokenOption{Name: "server"}, http.StatusCreated)},
			{audit_model.EnvironmentTokenRemove, func(t *testing.T) {
				var tokens []*api.EnvironmentToken
				DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/"+env+"test/tokens").AddTokenAuth(token), http.StatusOK), &tokens)
				require.Len(t, tokens, 1)
				apiCall("DELETE", fmt.Sprintf("%stest/tokens/%d", env, tokens[0].ID), nil, http.StatusNoContent)(t)
			}},
			{audit_model.ActionsWorkflowDispatch, func(t *testing.T) {
				workflow := "on: workflow_dispatch\njobs:\n  a:\n    runs-on: ubuntu-latest\n    environment: live\n    steps: [{run: echo}]\n  b:\n    runs-on: ubuntu-latest\n    environment: test\n    steps: [{run: echo}]\n"
				createWorkflowFile(t, token, "user2", repo.Name, ".gitea/workflows/deploy.yml", getWorkflowCreateFileOptions(user2, "main", "deploy", workflow))
				apiCall("POST", "user2/audited/actions/workflows/deploy.yml/dispatches", api.CreateActionWorkflowDispatch{Ref: "main"}, http.StatusNoContent)(t)
				run = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "deploy.yml"})
			}},
			{audit_model.EnvironmentApprove, decide("live", "approved")},
			{audit_model.EnvironmentReject, decide("test", "rejected")},
			{audit_model.EnvironmentDelete, apiCall("DELETE", env+"test", nil, http.StatusNoContent)},
			{audit_model.EnvironmentDelete, func(t *testing.T) {
				apiCall("POST", fmt.Sprintf("user2/audited/actions/runs/%d/cancel", run.ID), nil, http.StatusOK)(t) // the approved job still needs it
				webPost(web+"/live/delete", nil, http.StatusOK)(t)
			}},
			{audit_model.TaskAgentConnect, func(t *testing.T) {
				workflow := "on:\n  workflow_dispatch:\n    inputs:\n      issue:\n        required: true\n      agent_run:\n        required: true\njobs:\n  work:\n    runs-on: ubuntu-latest\n    steps: [{run: echo}]\n"
				createWorkflowFile(t, token, "user2", repo.Name, ".gitea/workflows/agent.yml", getWorkflowCreateFileOptions(user2, "main", "agent", workflow))
				issue = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/audited/issues", &api.CreateIssueOption{Title: "work"}).AddTokenAuth(token), http.StatusCreated), &api.Issue{})
				webPost("/user2/audited/settings/agents", map[string]string{"username": bot.Name, "workflow": "agent.yml"}, http.StatusSeeOther)(t)
			}},
			{audit_model.TaskAgentStart, assign(bot.Name)},
			{audit_model.TaskAgentStop, func(t *testing.T) {
				agentRun := unittest.AssertExistsAndLoadBean(t, &branchroom_model.AgentRun{IssueID: issue.ID})
				apiCall("POST", fmt.Sprintf("user2/audited/issues/%d/agent_runs/%d/cancel", issue.Index, agentRun.ID), nil, http.StatusNoContent)(t)
			}},
			{audit_model.TaskAgentStart, func(t *testing.T) {
				agentRun := unittest.AssertExistsAndLoadBean(t, &branchroom_model.AgentRun{IssueID: issue.ID})
				apiCall("POST", fmt.Sprintf("user2/audited/issues/%d/agent_runs/%d/retry", issue.Index, agentRun.ID), nil, http.StatusNoContent)(t)
			}},
			{audit_model.TaskAgentStop, assign(user2.Name)},
			{audit_model.TaskAgentDisconnect, func(t *testing.T) {
				agent := unittest.AssertExistsAndLoadBean(t, &branchroom_model.TaskAgent{RepoID: repo.ID, UserID: bot.ID})
				webPost(fmt.Sprintf("/user2/audited/settings/agents/%d/delete", agent.ID), nil, http.StatusOK)(t)
			}},
			{audit_model.RepositoryFindingDismiss, setFinding("dismissed")},
			{audit_model.RepositoryFindingReopen, setFinding("open")},
			{audit_model.UserPackageVisibility, func(t *testing.T) {
				pkg := &packages_model.Package{OwnerID: 2, RepoID: 2, Type: packages_model.TypeGeneric, Name: "audited", LowerName: "audited"} // closed like its private repository
				require.NoError(t, db.Insert(t.Context(), pkg))
				for range 2 {
					require.NoError(t, packages_service.SetPackageClosed(t.Context(), pkg, false, user2))
				}
			}},
			{audit_model.PrivateAreaCreate, func(t *testing.T) {
				areaParent, area = newPrivateArea(t, privatearea.CreateOptions{Name: "audited", Role: branchroom_model.AreaRoleRead})
			}},
			{audit_model.PrivateAreaPersonSet, func(t *testing.T) {
				require.NoError(t, privatearea.SetPerson(t.Context(), areaParent, area, user2, user2, branchroom_model.AreaRolePublish, 0))
			}},
			{audit_model.PrivateAreaPersonRemove, func(t *testing.T) {
				require.NoError(t, privatearea.RemovePerson(t.Context(), area, user2, user2.ID))
			}},
			{audit_model.PrivateAreaDelete, func(t *testing.T) { require.NoError(t, privatearea.Delete(t.Context(), area, user2)) }},
			{audit_model.PullRequestAutoMergeSchedule, func(t *testing.T) {
				require.NoError(t, automerge.ScheduleAutoMerge(t.Context(), user2, pr, repo_model.MergeStyleMerge, "", "", false))
			}},
			{audit_model.PullRequestAutoMergeCancel, func(t *testing.T) {
				require.NoError(t, pr.LoadBaseRepo(t.Context()))
				perm, err := access_model.GetDoerRepoPermission(t.Context(), pr.BaseRepo, user2)
				require.NoError(t, err)
				require.NoError(t, automerge.CancelScheduledAutoMerge(t.Context(), user2, pr, perm))
			}},
			{audit_model.RepositoryBranchProtectionAdd, func(t *testing.T) { // carries the merge queue settings
				protectMergeQueue(t)
				headSHA, err := git.GetFullCommitID(t.Context(), pr.BaseRepo, pr.GetGitHeadRefName())
				require.NoError(t, err)
				setMergeQueueStatus(t, headSHA, commitstatus.CommitStatusSuccess)
			}},
			{audit_model.PullRequestEnqueue, func(t *testing.T) {
				mergeQueueAPI(t, "POST", "/pulls/3/merge-queue", api.AddToMergeQueueOption{}, http.StatusCreated)
			}},
			{audit_model.PullRequestDequeue, func(t *testing.T) {
				mergeQueueAPI(t, "DELETE", "/pulls/3/merge-queue", nil, http.StatusNoContent)
			}},
		} {
			t.Run(string(tc.action), func(t *testing.T) {
				var last audit_model.Event
				_, err := db.GetEngine(t.Context()).Desc("id").Get(&last)
				require.NoError(t, err)
				tc.do(t)
				var events []*audit_model.Event
				require.NoError(t, db.GetEngine(t.Context()).Where("id > ? AND action = ?", last.ID, tc.action).Find(&events))
				require.Len(t, events, 1)
				assert.NotContains(t, events[0].Message, "{")
				assert.NotZero(t, events[0].ActorID)
			})
		}

		var events []*audit_model.Event
		require.NoError(t, db.GetEngine(t.Context()).Find(&events))
		for _, event := range events {
			assert.NotContains(t, event.Message+event.Metadata, secret, event.Action)
			assert.NotContains(t, event.Message+event.Metadata, actions_model.EnvironmentTokenPrefix, event.Action)
		}
	})
}

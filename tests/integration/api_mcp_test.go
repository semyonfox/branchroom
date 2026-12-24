// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/routers"
	repo_service "gitea.dev/services/repository"
	commitstatus_service "gitea.dev/services/repository/commitstatus"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func callMCPTool(t *testing.T, token, tool string, args map[string]any) (text string, isError bool) {
	t.Helper()
	req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	}).AddTokenAuth(token)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	resp := DecodeJSON(t, MakeRequest(t, req, http.StatusOK), struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}{})
	require.Len(t, resp.Result.Content, 1)
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func TestMCPRepositoryToken(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	createToken := func(name, repository string) string {
		req := NewRequestWithJSON(t, "POST", "/api/v1/users/user2/tokens", api.CreateAccessTokenOption{Name: name, Scopes: []string{"all"}, Repositories: []string{repository}}).AddBasicAuth("user2")
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.AccessToken{}).Token
	}
	allowedToken := createToken("mcp-allowed", "user2/repo1")
	otherToken := createToken("mcp-other", "user2/repo2")
	call := func(token string) string {
		req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "read_pr", "arguments": map[string]any{"owner": "user2", "repo": "repo1", "index": 3}},
		}).AddTokenAuth(token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		return MakeRequest(t, req, http.StatusOK).Body.String()
	}
	allowed := call(allowedToken)
	assert.NotContains(t, allowed, `"isError":true`)
	assert.Contains(t, allowed, "fingerprint")
	assert.Contains(t, allowed, "threads")
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/pulls/3").AddTokenAuth(otherToken), http.StatusNotFound)
	blocked := call(otherToken)
	assert.Contains(t, blocked, `"isError":true`)
	assert.Contains(t, blocked, "REST returned 404")
	assert.NotContains(t, blocked, "fingerprint")
	args := map[string]any{"owner": "user2", "repo": "repo1", "index": 5, "stack_only": true}
	text, failed := callMCPTool(t, allowedToken, "read_pr", args)
	require.False(t, failed, text)
	var stack api.PullRequestStack
	require.NoError(t, json.Unmarshal([]byte(text), &stack))
	require.Len(t, stack.Layers, 2)
	assert.EqualValues(t, 3, stack.Layers[0].Index)
	assert.EqualValues(t, 5, stack.Layers[1].Index)
	assert.Equal(t, &api.PullRequestStackNext{Action: "review", Index: 3, Base: "master"}, stack.Next)
	assert.EqualValues(t, 3, stack.Layers[1].DependsOn)
	assert.NotEmpty(t, stack.Layers[0].HeadSHA)
	text, failed = callMCPTool(t, otherToken, "read_pr", args)
	assert.True(t, failed)
	assert.Contains(t, text, "REST returned 404")
	MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/3.md").AddTokenAuth(allowedToken), http.StatusOK)
	MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/3.md").AddTokenAuth(otherToken), http.StatusNotFound)
	req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	MakeRequest(t, req, http.StatusForbidden)
}

func TestAPIRateLimit(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.API.RateLimitPerHour, 2)()
	defer test.MockVariableValue(&testWebRoutes, routers.NormalRoutes())()
	token := getUserToken(t, "user2", "all")

	// read_pr makes several REST calls but the tool call counts once
	req := NewRequestWithJSON(t, "POST", "/api/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "read_pr", "arguments": map[string]any{"owner": "user2", "repo": "repo1", "index": 3}},
	}).AddTokenAuth(token)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	resp := MakeRequest(t, req, http.StatusOK)
	assert.NotContains(t, resp.Body.String(), `"isError":true`)
	assert.Equal(t, "1", resp.Header().Get("X-RateLimit-Remaining"))

	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusOK)
	resp = MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusTooManyRequests)
	assert.NotEmpty(t, resp.Header().Get("Retry-After"))
	resp = MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/3/diff.md").AddTokenAuth(token), http.StatusTooManyRequests)
	assert.NotEmpty(t, resp.Header().Get("Retry-After"))
	reader := getUserToken(t, "user2", "all")
	resp = MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/llms.txt").AddTokenAuth(reader), http.StatusOK)
	assert.Equal(t, "1", resp.Header().Get("X-RateLimit-Remaining"))
	resp = MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/3.md").AddTokenAuth(reader), http.StatusOK)
	assert.Equal(t, "0", resp.Header().Get("X-RateLimit-Remaining"))
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(reader), http.StatusTooManyRequests)
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(getUserToken(t, "user2", "all")), http.StatusOK)
}

func TestMCPGetChecks(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	ctx := t.Context()
	run := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: 795})
	job := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: 199})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: run.RepoID})
	run.Repo = repo
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: repo.OwnerID})
	gitRepo, err := git.OpenRepository(ctx, repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	require.NoError(t, repo_service.SyncBranchesToDB(ctx, repo, owner.ID, gitRepo, []string{repo.DefaultBranch}))

	apiCtx := NewAPITestContext(t, owner.Name, repo.Name)
	doAPIEditRepository(apiCtx, &api.EditRepoOption{HasPullRequests: new(true), HasActions: new(true)})(t)
	testCreateFileInBranch(t, owner, repo, createFileInBranchOptions{NewBranch: "mcp-checks"}, map[string]string{"checks.txt": "MCP checks"})
	pr, err := doAPICreatePullRequest(apiCtx, owner.Name, repo.Name, repo.DefaultBranch, "mcp-checks")(t)
	require.NoError(t, err)
	require.NotNil(t, pr.Head)
	sha := pr.Head.Sha

	createStatus := func(creator *user_model.User, name, target string, state commitstatus.CommitStatusState) {
		t.Helper()
		require.NoError(t, commitstatus_service.CreateCommitStatus(ctx, repo, creator, sha, &git_model.CommitStatus{
			Context: name, TargetURL: target, State: state,
		}))
	}
	createStatus(user_model.NewActionsUser(), "CI / test", fmt.Sprintf("%s/jobs/%d", run.Link(), job.ID), commitstatus.CommitStatusFailure)
	createStatus(user_model.NewActionsUser(), "CI / build", run.Link()+"/jobs/198", commitstatus.CommitStatusSuccess)
	createStatus(owner, "External CI", "https://ci.example.com/123", commitstatus.CommitStatusFailure)

	lines := make([]string, 60)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d %s", i+1, strings.Repeat("x", 105))
	}
	seedTaskLogs(t, job.TaskID, lines...)

	type failedJob struct {
		JobID     int64  `json:"job_id"`
		Name      string `json:"name"`
		Truncated bool   `json:"log_truncated"`
		LogTail   string `json:"log_tail"`
		LogError  string `json:"log_error"`
	}
	type diagnostics struct {
		api.CombinedStatus
		FailedJobs []failedJob `json:"failed_jobs"`
	}
	call := func(token string) diagnostics {
		t.Helper()
		text, isError := callMCPTool(t, token, "get_checks", map[string]any{
			"owner": repo.OwnerName, "repo": repo.Name, "sha": sha,
		})
		require.False(t, isError, text)
		var checks diagnostics
		require.NoError(t, json.Unmarshal([]byte(text), &checks))
		return checks
	}
	defer test.MockVariableValue(&setting.API.DefaultPagingNum, 1)()
	checks := call(apiCtx.Token)
	assert.Equal(t, commitstatus.CommitStatusFailure, checks.State)
	assert.True(t, slices.ContainsFunc(checks.Statuses, func(status *api.CommitStatus) bool {
		return status.Context == "External CI" && status.TargetURL == "https://ci.example.com/123"
	}))
	require.Len(t, checks.FailedJobs, 1)
	failure := checks.FailedJobs[0]
	assert.Equal(t, job.ID, failure.JobID)
	assert.Empty(t, failure.LogError)
	assert.True(t, failure.Truncated)
	assert.Len(t, strings.Split(strings.TrimSuffix(failure.LogTail, "\n"), "\n"), 50)
	assert.LessOrEqual(t, len(failure.LogTail), 8*1024)
	assert.NotContains(t, failure.LogTail, "line 10")
	assert.Contains(t, failure.LogTail, "line 11")
	assert.Contains(t, failure.LogTail, "line 60")

	text, isError := callMCPTool(t, apiCtx.Token, "read_pr", map[string]any{
		"owner": repo.OwnerName, "repo": repo.Name, "index": pr.Index,
	})
	require.False(t, isError, text)
	var readPR struct {
		Readiness struct {
			api.PullRequestReadiness
			FailedJobs []failedJob `json:"failed_jobs"`
		} `json:"readiness"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &readPR))
	assert.Equal(t, sha, readPR.Readiness.HeadSHA)
	assert.Equal(t, []failedJob{{JobID: job.ID, Name: job.Name}}, readPR.Readiness.FailedJobs)

	readChecksOnly := getUserToken(t, repo.OwnerName, auth_model.AccessTokenScopeReadCommitStatus)
	checks = call(readChecksOnly)
	assert.Equal(t, commitstatus.CommitStatusFailure, checks.State)
	assert.Empty(t, checks.FailedJobs)

	task := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: job.TaskID})
	task.LogExpired = true
	require.NoError(t, actions_model.UpdateTask(ctx, task, "log_expired"))
	checks = call(apiCtx.Token)
	require.Len(t, checks.FailedJobs, 1)
	assert.Equal(t, job.ID, checks.FailedJobs[0].JobID)
	assert.Empty(t, checks.FailedJobs[0].LogTail)
	assert.Equal(t, "log expired or unreadable", checks.FailedJobs[0].LogError)
}

func TestMCPReadAndCommitWithoutClone(t *testing.T) {
	onGiteaRun(t, testMCPReadAndCommitWithoutClone)
}

func testMCPReadAndCommitWithoutClone(t *testing.T, _ *url.URL) {
	token := getUserToken(t, "user2", "all")
	call := func(tool string, args map[string]any) string {
		t.Helper()
		text, isError := callMCPTool(t, token, tool, args)
		require.False(t, isError, text)
		return text
	}
	with := func(extra map[string]any) map[string]any {
		args := map[string]any{"owner": "user2", "repo": "repo1"}
		maps.Copy(args, extra)
		return args
	}

	assert.Contains(t, call("read_path", with(map[string]any{"path": "README.md"})), "Description for repo1")
	assert.Contains(t, call("read_path", with(nil)), `"name":"README.md"`)
	call("commit_files", with(map[string]any{"new_branch": "agent/notes", "message": "add notes", "files": []map[string]any{{"operation": "create", "path": "docs/notes.md", "content": "written by an agent"}}}))
	assert.Contains(t, call("read_path", with(map[string]any{"path": "docs/notes.md", "ref": "agent/notes"})), "written by an agent")
	assert.Contains(t, call("compare", with(map[string]any{"base": "master", "head": "agent/notes"})), "+written by an agent")

	var entries []api.ContentsResponse
	require.NoError(t, json.Unmarshal([]byte(call("read_path", with(map[string]any{"path": "docs", "ref": "agent/notes"}))), &entries))
	require.Len(t, entries, 1)
	textMissing, missing := callMCPTool(t, token, "commit_files", with(map[string]any{"branch": "agent/notes", "message": "update notes", "files": []map[string]any{{"operation": "update", "path": "docs/notes.md", "sha": entries[0].SHA}}}))
	assert.True(t, missing)
	if missing {
		assert.Contains(t, textMissing, "content")
	}
	assert.Contains(t, call("read_path", with(map[string]any{"path": "docs/notes.md", "ref": "agent/notes"})), "written by an agent")

	args := with(map[string]any{"head": "agent/notes", "base": "master", "title": "Add notes", "body": "Describe the workflow"})
	reader := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
	text, failed := callMCPTool(t, reader, "create_pr", args)
	require.True(t, failed)
	assert.Contains(t, text, "REST returned 403")
	var parent, child api.PullRequest
	require.NoError(t, json.Unmarshal([]byte(call("create_pr", args)), &parent))
	assert.Equal(t, "Describe the workflow", parent.Body)
	call("commit_files", with(map[string]any{
		"branch": "agent/notes", "new_branch": "agent/example", "message": "add example",
		"files": []map[string]any{{"operation": "create", "path": "docs/example.md", "content": "an example"}},
	}))
	require.NoError(t, json.Unmarshal([]byte(call("create_pr", with(map[string]any{
		"head": "agent/example", "base": "agent/notes", "title": "Add example",
	}))), &child))
	var stack api.PullRequestStack
	require.NoError(t, json.Unmarshal([]byte(call("read_pr", with(map[string]any{"index": child.Index, "stack_only": true}))), &stack))
	require.Len(t, stack.Layers, 2)
	assert.Equal(t, parent.Index, stack.Layers[1].DependsOn)
	assert.Equal(t, "agent/notes", stack.Layers[1].Base)
	assert.Equal(t, &api.PullRequestStackNext{Action: "review", Index: parent.Index, Base: "master"}, stack.Next)
}

func TestPullStatusLineIsShared(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pr.LoadIssue(ctx))
	require.NoError(t, pr.Issue.LoadRepo(ctx))
	_, err := db.GetEngine(ctx).Where("issue_id = ?", pr.IssueID).Delete(new(issues_model.Review))
	require.NoError(t, err)
	session := loginUser(t, "user2")
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeReadIssue)
	readiness := func() *api.PullRequestReadiness {
		t.Helper()
		return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/pulls/3/readiness").AddTokenAuth(token), http.StatusOK), &api.PullRequestReadiness{})
	}
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/statuses/"+readiness().HeadSHA, api.CreateStatusOption{
		State: "failure", Context: "lint",
	}).AddTokenAuth(token), http.StatusCreated)

	const line = "lint failed. This does not block merging."
	assert.Equal(t, line, readiness().StatusLine)
	page := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK)
	assert.Contains(t, page.Body.String(), line)
	text, isError := callMCPTool(t, token, "read_pr", map[string]any{"owner": "user2", "repo": "repo1", "index": 3})
	require.False(t, isError, text)
	assert.Contains(t, text, line)
}

func TestMCPMerge(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: repo.OwnerID})
		apiCtx := NewAPITestContext(t, owner.Name, repo.Name, auth_model.AccessTokenScopeWriteRepository)
		identity := &api.AgentIdentity{Agent: "Merge helper", Model: "Test model", Harness: "Test harness"}
		req := NewRequestWithJSON(t, "POST", "/api/v1/users/user2/tokens", api.CreateAccessTokenOption{
			Name: "mcp-merge", Scopes: []string{"write:repository"}, AgentIdentity: identity,
		}).AddBasicAuth("user2")
		token := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), api.AccessToken{})
		call := func(pr api.PullRequest, headSHA string, whenChecksSucceed bool) (string, bool) {
			t.Helper()
			return callMCPTool(t, token.Token, "merge", map[string]any{
				"owner": owner.Name, "repo": repo.Name, "index": pr.Index, "head_sha": headSHA,
				"expected_base":       pr.Base.Ref,
				"when_checks_succeed": whenChecksSucceed, "delete_branch": false,
			})
		}
		createPR := func(branch string) api.PullRequest {
			t.Helper()
			testCreateFileInBranch(t, owner, repo, createFileInBranchOptions{NewBranch: branch}, map[string]string{branch + ".txt": "MCP merge"})
			pr, err := doAPICreatePullRequest(apiCtx, owner.Name, repo.Name, repo.DefaultBranch, branch)(t)
			require.NoError(t, err)
			return pr
		}
		type mergeResult struct {
			State          string                   `json:"state"`
			MergeCommitSHA string                   `json:"merge_commit_sha"`
			Readiness      api.PullRequestReadiness `json:"readiness"`
		}
		expectState := func(pr api.PullRequest, state string) mergeResult {
			t.Helper()
			body, isError := call(pr, pr.Head.Sha, state == "scheduled")
			require.False(t, isError, body)
			var result mergeResult
			require.NoError(t, json.Unmarshal([]byte(body), &result))
			assert.Equal(t, state, result.State)
			assert.Equal(t, pr.Head.Sha, result.Readiness.HeadSHA)
			assert.Equal(t, pr.Base.Ref, result.Readiness.Base)
			assert.NotEmpty(t, result.Readiness.Fingerprint)
			return result
		}

		squash := repo.MustGetUnit(t.Context(), unit.TypePullRequests)
		squash.PullRequestsConfig().DefaultMergeStyle = repo_model.MergeStyleSquash
		require.NoError(t, repo_model.UpdateRepoUnitConfig(t.Context(), squash))
		squashed := expectState(createPR("mcp-default-style"), "merged")
		commit := DecodeJSON(t, MakeRequest(t, NewRequestf(t, "GET", "/api/v1/repos/user2/repo1/git/commits/%s", squashed.MergeCommitSHA), http.StatusOK), &api.Commit{})
		assert.Len(t, commit.Parents, 1, "no style means the repository's default, squash here")

		pr := createPR("mcp-merge")
		pr.Base.Ref = "old-target"
		body, isError := call(pr, pr.Head.Sha, false)
		assert.True(t, isError, body)
		assert.Contains(t, body, "REST returned 409")
		pr.Base.Ref = repo.DefaultBranch
		body, isError = call(pr, pr.Base.Sha, false)
		assert.True(t, isError, body)
		assert.Contains(t, body, "REST returned 409")
		merged := expectState(pr, "merged")
		mergedPR := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID, HasMerged: true})
		assert.Equal(t, mergedPR.MergedCommitID, merged.MergeCommitSHA)
		assert.NotEmpty(t, merged.MergeCommitSHA)
		assert.Contains(t, merged.Readiness.Blockers, "closed")
		comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: mergedPR.IssueID, Type: issues_model.CommentTypeMergePull})
		credit, err := comment.AgentIdentity(t.Context())
		require.NoError(t, err)
		assert.Equal(t, token.AgentIdentity, credit)

		pr = createPR("mcp-schedule")
		protectMergeQueue(t)
		setMergeQueueStatus(t, pr.Head.Sha, commitstatus.CommitStatusPending)
		body, isError = call(pr, pr.Base.Sha, true)
		assert.True(t, isError, body)
		assert.Contains(t, body, "REST returned 409")
		unittest.AssertNotExistsBean(t, &pull_model.AutoMerge{PullID: pr.ID})
		scheduled := expectState(pr, "scheduled")
		assert.Empty(t, scheduled.MergeCommitSHA)
		assert.Contains(t, scheduled.Readiness.Blockers, "checks_pending")
		unittest.AssertExistsAndLoadBean(t, &pull_model.AutoMerge{PullID: pr.ID})

		pr = createPR("mcp-queue")
		setMergeQueueStatus(t, pr.Head.Sha, commitstatus.CommitStatusSuccess)
		queued := expectState(pr, "queued")
		assert.Empty(t, queued.MergeCommitSHA)
		unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{PullID: pr.ID, HeadSHA: pr.Head.Sha})
	})
}

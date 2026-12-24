// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	activities_model "gitea.dev/models/activities"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/auth/source/oauth2"
	"gitea.dev/services/automerge"
	"gitea.dev/services/githubsync"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var mona = fakeUser{"mona", 7}

func TestBranchroomGitHubWork(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		t.Run("InCharge", testGitHubWorkInCharge)
		t.Run("Write", testGitHubWorkWrite)
		t.Run("People", testGitHubWorkPeople)
		t.Run("Checks", testGitHubWorkChecks)
		t.Run("Merge", testGitHubWorkMerge)
		t.Run("Stacks", testGitHubWorkStacks)
		t.Run("Switch", testGitHubWorkSwitch)
	})
}

func linkGitHubAccount(t *testing.T, f *fakeGitHub, userID int64, account fakeUser) *user_model.User {
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: userID})
	token := "token-of-" + account.Login
	f.edit(func(f *fakeGitHub) { f.people[token] = account })
	_, err := githubsync.LinkAccount(t.Context(), user, token)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo_model.DeleteGitHubAccount(context.Background(), userID) })
	return user
}

func importedPull(t *testing.T, repo *repo_model.Repository, index int64) *issues_model.PullRequest {
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: index, IsPull: true})
	return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{IssueID: issue.ID})
}

func testGitHubWorkInCharge(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-charge", repo_model.GitHubSyncFollow)
	f.edit(func(f *fakeGitHub) { f.addPull(1, "Feature", "feature", "main", mona) })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	pr, user := importedPull(t, repo, 1), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, user)
	require.NoError(t, err)

	readiness, err := pull_service.GetReadiness(ctx, pr)
	require.NoError(t, err)
	assert.Contains(t, readiness.Blockers, pull_service.BlockerGitHubInCharge)

	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
	merge := func(do string, whenReady bool) {
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-charge/pulls/1/merge", map[string]any{
			"Do": do, "merge_when_checks_succeed": whenReady, "MergeCommitID": f.revParse("refs/heads/feature"), "force_merge": true,
		}).AddTokenAuth(token), NoExpectedStatus)
		assert.GreaterOrEqual(t, resp.Code, 400, do)
		assert.Less(t, resp.Code, 500, do)
	}
	for _, do := range []string{"merge", "squash", "fast-forward-only", "manually-merged"} {
		merge(do, false)
	}
	merge("merge", true)
	loginUser(t, "user2").MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/gh-charge/pulls/1/merge", map[string]string{"do": "merge"}), http.StatusBadRequest)
	assert.ErrorIs(t, automerge.ScheduleAutoMerge(ctx, user, pr, repo_model.MergeStyleMerge, "", "", false), repo_model.ErrGitHubMerges)
	assert.ErrorIs(t, pull_service.CheckPullMergeable(ctx, user, &perm, pr, pull_service.MergeCheckTypeGeneral, repo_model.MergeStyleMerge, true), repo_model.ErrGitHubMerges)
	assert.False(t, importedPull(t, repo, 1).HasMerged)

	head := localHead(t, repo, "main")
	_, err = createFile(user, repo, "pushed-here.txt")
	require.Error(t, err)
	assert.Equal(t, head, localHead(t, repo, "main"), "only GitHub writes the code")
	require.ErrorIs(t, repo_service.DeleteBranch(ctx, user, repo, nil, "feature"), repo_model.ErrGitHubOwnsCode)
}

func testGitHubWorkWrite(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-work", repo_model.GitHubSyncFollow)
	f.edit(func(f *fakeGitHub) { f.addPull(1, "Feature", "feature", "main", mona) })
	runGitHubSync(t, repo)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
	comment := func(token, body string, status int) {
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-work/issues/1/comments", &api.CreateIssueCommentOption{Body: body}).AddTokenAuth(token), status)
	}
	comment(token, "Only for us", http.StatusCreated)
	require.NoError(t, githubsync.SetMode(ctx, repo, repo_model.GitHubSyncWork))
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Empty(t, f.notes, "what was written before people worked through GitHub stays here")

	// without an account of their own on GitHub, a person can read and nothing is sent as somebody else
	comment(token, "As nobody", http.StatusForbidden)
	unittest.AssertNotExistsBean(t, &issues_model.Comment{Content: "As nobody"})
	page := loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", "/user2/gh-work/pulls/1"), http.StatusOK).Body.String()
	assert.Contains(t, page, "/user/settings/github")

	linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	comment(token, "As myself", http.StatusCreated)
	head := f.revParse("refs/heads/feature")
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-work/pulls/1/reviews", &api.CreatePullReviewOptions{
		Event: api.ReviewStateApproved, Body: "Good", CommitID: head,
		Comments: []api.CreatePullReviewComment{{Path: "feature.txt", Body: "Nice line", NewLineNum: 1}},
	}).AddTokenAuth(token), http.StatusOK)
	for range 3 {
		assert.Empty(t, runGitHubSync(t, repo).LastError)
	}
	require.Len(t, f.notes, 1)
	for _, note := range f.notes {
		assert.Equal(t, "two", note.User.Login)
		assert.True(t, strings.HasPrefix(note.Body, "As myself"))
		assert.NotContains(t, note.Body, "Written by")
	}
	require.Len(t, f.reviews[1], 1)
	assert.Equal(t, "APPROVED", f.reviews[1][0].State)
	assert.Equal(t, "two", f.reviews[1][0].User.Login)
	assert.Equal(t, head, f.reviews[1][0].CommitID)
	require.Len(t, f.lines, 1)
	for _, line := range f.lines {
		assert.Equal(t, 1, line.Line)
	}
	pull := importedPull(t, repo, 1)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.IssueID}, 1)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: pull.IssueID}, 4) // two comments, the review and its line, none of them copied back

	// one person's revoked token stops their own writes only, and tells them
	linkGitHubAccount(t, f, 1, fakeUser{"one", 503})
	f.edit(func(f *fakeGitHub) { delete(f.people, "token-of-two") })
	comment(token, "Revoked meanwhile", http.StatusCreated)
	comment(getUserToken(t, "user1", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue), "From somebody else", http.StatusCreated)
	assert.Contains(t, runGitHubSync(t, repo).LastError, "user2 has no working GitHub account")
	sent := func(prefix string) (count int) {
		for _, note := range f.notes {
			if strings.HasPrefix(note.Body, prefix) {
				count++
			}
		}
		return count
	}
	assert.Zero(t, sent("Revoked meanwhile"))
	assert.Equal(t, 1, sent("From somebody else"))
	comment(token, "Refused now", http.StatusForbidden)
	linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Equal(t, 1, sent("Revoked meanwhile"))
	assert.Equal(t, 1, sent("From somebody else"))
}

func testGitHubWorkPeople(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-people", repo_model.GitHubSyncWork)
	runGitHubSync(t, repo)
	reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, reviewer, perm.AccessModeWrite))
	// the sign-in source has a name of its own, its provider is what makes it GitHub
	source := &auth_model.Source{Type: auth_model.OAuth2, Name: "Company login", IsActive: true, Cfg: &oauth2.Source{Provider: "github"}}
	require.NoError(t, auth_model.CreateSource(ctx, source))
	require.NoError(t, db.Insert(ctx, &user_model.ExternalLoginUser{ExternalID: "504", UserID: reviewer.ID, LoginSourceID: source.ID, Provider: source.Name}))

	f.edit(func(f *fakeGitHub) {
		pull := f.addPull(1, "Feature", "feature", "main", mona)
		pull.Requested = []fakeUser{{"four", 504}}
		f.addNote(1, "I wrote this there", fakeUser{"four", 504})
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	pull := importedPull(t, repo, 1)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pull.IssueID, ReviewerID: reviewer.ID, Type: issues_model.ReviewTypeRequest})
	unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{UserID: reviewer.ID, IssueID: pull.IssueID})
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: pull.IssueID, PosterID: reviewer.ID, Content: "I wrote this there"})
	f.edit(func(f *fakeGitHub) { f.issues[1].Requested, f.issues[1].Updated = nil, f.tick() })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertNotExistsBean(t, &issues_model.Review{IssueID: pull.IssueID, ReviewerID: reviewer.ID, Type: issues_model.ReviewTypeRequest})

	// a pull request that GitHub retargets and force-pushes follows it
	f.edit(func(f *fakeGitHub) {
		f.commit("next", f.revParse("refs/heads/main"), "next.txt", "next")
		sha := f.commit("feature", f.revParse("refs/heads/next"), "rewritten.txt", "again")
		f.git("update-ref", "refs/pull/1/head", sha)
		f.issues[1].Base, f.issues[1].HeadSHA, f.issues[1].Updated = "next", sha, f.tick()
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	pull = importedPull(t, repo, 1)
	assert.Equal(t, "next", pull.BaseBranch)
	assert.Equal(t, f.revParse("refs/heads/next"), pull.MergeBase)
	assert.Equal(t, f.revParse("refs/heads/feature"), localHead(t, repo, "feature"))
}

func testGitHubWorkChecks(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-checks", repo_model.GitHubSyncWork)
	require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "main", ProtectedBranchConfig: git_model.ProtectedBranchConfig{
		EnableStatusCheck: true, StatusCheckContexts: []string{"GitHub: build"},
	}}, git_model.WhitelistOptions{}))
	var sha string
	run := func(status, conclusion string) {
		f.edit(func(f *fakeGitHub) { // GitHub leaves the pull request's updated_at alone when only a check changes
			f.checks[sha] = []map[string]any{{"id": 1, "name": "build", "status": status, "conclusion": conclusion, "app": map[string]any{"id": 15}, "html_url": f.srv.URL + "/run"}}
		})
	}
	f.edit(func(f *fakeGitHub) { sha = f.addPull(1, "Feature", "feature", "main", mona).HeadSHA })
	blockers := func() []pull_service.ReadinessBlocker {
		assert.Empty(t, runGitHubSync(t, repo).LastError)
		readiness, err := pull_service.GetReadiness(ctx, importedPull(t, repo, 1))
		require.NoError(t, err)
		return readiness.Blockers
	}
	run("in_progress", "")
	assert.Contains(t, blockers(), pull_service.BlockerChecksPending)
	run("completed", "failure")
	assert.Contains(t, blockers(), pull_service.BlockerChecksFailing)
	run("completed", "success")
	f.edit(func(f *fakeGitHub) { f.results[sha] = []map[string]any{{"context": "legacy", "state": "failure"}} })
	assert.Empty(t, blockers())
	unittest.AssertExistsAndLoadBean(t, &git_model.CommitStatus{RepoID: repo.ID, SHA: sha, Context: "GitHub: legacy", State: commitstatus.CommitStatusFailure})
	before := unittest.GetCount(t, &git_model.CommitStatus{RepoID: repo.ID})
	runGitHubSync(t, repo)
	assert.Equal(t, before, unittest.GetCount(t, &git_model.CommitStatus{RepoID: repo.ID}), "an unchanged result is not written again")

	f.edit(func(f *fakeGitHub) { f.issues[1].Mergeable = "blocked" })
	assert.Equal(t, []pull_service.ReadinessBlocker{pull_service.BlockerGitHubNotReady}, blockers())
	f.edit(func(f *fakeGitHub) { f.issues[1].Mergeable, f.noRuns = "clean", true })
	assert.Contains(t, runGitHubSync(t, repo).LastError, "can not read check runs")
	unittest.AssertExistsAndLoadBean(t, &git_model.CommitStatus{RepoID: repo.ID, SHA: sha, State: commitstatus.CommitStatusPending, Context: "GitHub: GitHub check runs"})

	// a batch result goes to the commits that were tested and no others
	pull := importedPull(t, repo, 1)
	post := func(head string) {
		require.NoError(t, githubsync.PostResult(ctx, repo, []githubsync.BatchPull{{PullRequest: pull, HeadSHA: head}}, commitstatus.CommitStatusSuccess, "Tested with #2", "https://example.com/batch"))
	}
	f.edit(func(f *fakeGitHub) { f.results = map[string][]map[string]any{} })
	post(f.revParse("refs/heads/main"))
	assert.Empty(t, f.results)
	post(sha)
	require.Len(t, f.results[sha], 1)
	assert.Equal(t, githubsync.BatchContext, f.results[sha][0]["context"])
	assert.Equal(t, "success", f.results[sha][0]["state"])
}

func testGitHubWorkMerge(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-merge", repo_model.GitHubSyncWork)
	f.edit(func(f *fakeGitHub) {
		f.addPull(1, "First", "first", "main", mona)
		f.addPull(2, "Second", "second", "main", mona)
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	merge := func(index int, sha string, status int) *api.APIError {
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-merge/pulls/%d/merge", index), map[string]any{"Do": "squash", "head_commit_id": sha}).AddTokenAuth(token), status)
		return DecodeJSON(t, resp, &api.APIError{})
	}
	main, first := localHead(t, repo, "main"), f.revParse("refs/heads/first")
	merge(1, first, http.StatusForbidden)
	assert.Empty(t, f.posts, "nobody else's token is used")
	linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	merge(1, main, http.StatusConflict)
	assert.Empty(t, f.posts, "a commit the person did not see is refused here")

	merge(1, first, http.StatusAccepted)
	merge(1, first, http.StatusBadRequest)
	assert.Len(t, f.posts, 1)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.False(t, importedPull(t, repo, 1).HasMerged)
	assert.Equal(t, main, localHead(t, repo, "main"))
	page := loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", "/user2/gh-merge/pulls/1"), http.StatusOK).Body.String()
	assert.Contains(t, page, "Waiting for GitHub to merge this")
	assert.Error(t, githubsync.Disconnect(ctx, repo), "GitHub still has an open request")

	f.edit(func(f *fakeGitHub) { f.land("merge-1") })
	runGitHubSync(t, repo)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	merged := importedPull(t, repo, 1)
	assert.True(t, merged.HasMerged)
	assert.Equal(t, f.revParse("refs/heads/main"), merged.MergedCommitID)
	assert.Equal(t, merged.MergedCommitID, localHead(t, repo, "main"))
	assert.EqualValues(t, 2, merged.MergerID)

	// GitHub's reason is shown, and an answer that got lost is looked up instead of asking twice
	second := f.revParse("refs/heads/second")
	f.edit(func(f *fakeGitHub) { f.refuse = "Required review is missing" })
	assert.Contains(t, merge(2, second, http.StatusConflict).Message, "Required review is missing")
	f.edit(func(f *fakeGitHub) { f.refuse, f.dropped, f.posts = "", true, nil })
	merge(2, second, http.StatusAccepted)
	runGitHubSync(t, repo)
	merge(2, second, http.StatusBadRequest)
	assert.Len(t, f.posts, 1)
	f.edit(func(f *fakeGitHub) { f.land("merge-2") })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.True(t, importedPull(t, repo, 2).HasMerged)
}

func testGitHubWorkStacks(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-stack", repo_model.GitHubSyncWork)
	f.edit(func(f *fakeGitHub) {
		f.issues[1] = &fakeIssue{Number: 1, Title: "Not in it", State: "open", User: mona, Created: f.tick()}
		f.issues[1].Updated = f.clock
		f.addPull(2, "Bottom", "bottom", "main", mona)
		f.addPull(3, "Top", "top", "bottom", mona)
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	user := linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	send := func() bool {
		sent, err := githubsync.SendStack(ctx, user, repo, importedPull(t, repo, 3))
		require.NoError(t, err)
		return sent
	}
	loginUser(t, "user2").MakeRequest(t, NewRequest(t, "POST", "/user2/gh-stack/pull/3/stack/github"), http.StatusOK)
	require.Len(t, f.stacks, 1)
	assert.Equal(t, []int{2, 3}, f.stacks[0].Pulls)
	assert.False(t, send(), "GitHub has it already")
	f.edit(func(f *fakeGitHub) { f.addPull(4, "Roof", "roof", "top", mona) })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.True(t, send())
	assert.Equal(t, []string{"stacks", "stacks/1/add"}, f.posts)
	assert.Equal(t, []int{2, 3, 4}, f.stacks[0].Pulls)
	assert.Empty(t, runGitHubSync(t, repo).LastError)

	// merging a layer takes the ones below with it, which the person has to agree to
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, user)
	require.NoError(t, err)
	opts := githubsync.MergeOptions{Method: repo_model.MergeStyleMerge, HeadSHA: f.revParse("refs/heads/top")}
	_, err = githubsync.RequestMerge(ctx, user, perm, importedPull(t, repo, 3), opts)
	require.Error(t, err)
	opts.Below = true
	_, err = githubsync.RequestMerge(ctx, user, perm, importedPull(t, repo, 3), opts)
	require.NoError(t, err)
	readiness, err := pull_service.GetReadiness(ctx, importedPull(t, repo, 2))
	require.NoError(t, err)
	assert.Contains(t, readiness.Blockers, pull_service.BlockerGitHubPending)
	f.edit(func(f *fakeGitHub) { f.land("merge-1") })
	runGitHubSync(t, repo)
	assert.True(t, importedPull(t, repo, 2).HasMerged)
	assert.True(t, importedPull(t, repo, 3).HasMerged)
	assert.False(t, importedPull(t, repo, 4).HasMerged)
	waiting, err := repo_model.FindWaitingGitHubMerges(ctx, repo.ID)
	require.NoError(t, err)
	assert.Empty(t, waiting)
}

func testGitHubWorkSwitch(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-switch", repo_model.GitHubSyncWork)
	f.edit(func(f *fakeGitHub) {
		f.addPull(1, "Feature", "feature", "main", mona)
		f.addPull(2, "Draft", "draft", "main", mona).Draft = true
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	user := linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, user)
	require.NoError(t, err)
	session := loginUser(t, "user2")
	link := "/user2/gh-switch/settings/github_sync/switch"
	assert.Contains(t, session.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body.String(), "2 on GitHub, 2 here")

	_, err = githubsync.RequestMerge(ctx, user, perm, importedPull(t, repo, 1), githubsync.MergeOptions{Method: repo_model.MergeStyleMerge, HeadSHA: f.revParse("refs/heads/feature")})
	require.NoError(t, err)
	require.ErrorIs(t, githubsync.SwitchOver(ctx, user, repo, ""), githubsync.ErrSwitchBlocked)
	f.edit(func(f *fakeGitHub) { f.merges["merge-1"].State = "failed" })
	session.MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{"action": "switch", "repo_name": "user2/other"}), http.StatusSeeOther)
	mode, err := repo_model.GetGitHubSyncMode(ctx, repo.ID)
	require.NoError(t, err)
	require.Equal(t, repo_model.GitHubSyncWork, mode, "the name was wrong")
	session.MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{"action": "switch", "repo_name": "user2/gh-switch"}), http.StatusSeeOther)
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	require.NoError(t, err)
	require.False(t, s.Connected())
	assert.Empty(t, s.Token)
	assert.True(t, importedPull(t, repo, 2).IsWorkInProgress(ctx), "GitHub's draft is one here too")

	// the project moves on here
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-switch/pulls/1/merge", map[string]any{"Do": "squash"}).AddTokenAuth(token), http.StatusOK)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-switch/issues", &api.CreateIssueOption{Title: "Opened here"}).AddTokenAuth(token), http.StatusCreated)
	main, writes := localHead(t, repo, "main"), f.writes

	page := session.MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{"action": "back", "repo_name": "user2/gh-switch", "token": f.token}), http.StatusOK).Body.String()
	assert.Contains(t, page, "Opened here")
	assert.Contains(t, page, "merged here, close it on GitHub")
	assert.Equal(t, main, f.revParse("refs/heads/main"), "the commits made here reach GitHub")
	f.edit(func(f *fakeGitHub) {
		f.issues[1].Title = "Edited on GitHub since"
		sha := f.commit("feature", "", "more.txt", "more")
		f.git("update-ref", "refs/pull/1/head", sha)
		f.issues[1].HeadSHA, f.issues[1].Updated = sha, f.tick()
	})
	for range 2 {
		assert.Empty(t, runGitHubSync(t, repo).LastError)
	}
	pull := importedPull(t, repo, 1)
	assert.True(t, pull.HasMerged, "a merge made here is never taken back")
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pull.IssueID, Title: "Edited on GitHub since"}).IsClosed)
	assert.Equal(t, writes, f.writes, "nothing but commits is sent")
	assert.Equal(t, []int{1, 2}, slices.Sorted(maps.Keys(f.issues)))
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 3)
}

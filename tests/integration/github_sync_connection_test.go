// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/egress/policy"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/routers"
	"gitea.dev/services/githubsync"
	"gitea.dev/services/privatearea"
	repo_service "gitea.dev/services/repository"
	user_service "gitea.dev/services/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGitHubSyncFailures(t *testing.T) {
	repo, f, _ := newGitHubSyncRepo(t, "gh-fail", repo_model.GitHubSyncFollow)
	runGitHubSync(t, repo)

	// a revoked token stops sync with a reason and changes nothing
	f.edit(func(f *fakeGitHub) {
		f.token = "rotated"
		f.issues[1] = &fakeIssue{Number: 1, Title: "Hidden", State: "open", User: f.me, Created: f.tick()}
		f.issues[1].Updated = f.clock
	})
	s := runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "GitHub rejected the token")
	unittest.AssertNotExistsBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1})

	// a rate limit pauses sync until GitHub's reset instead of retrying
	f.edit(func(f *fakeGitHub) { f.token, f.limited = "fake-token", true })
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "rate limited by GitHub")
	assert.Greater(t, s.PausedUntil.AsTime(), time.Now().Add(30*time.Minute))
	f.edit(func(f *fakeGitHub) { f.limited = false })
	runGitHubSync(t, repo)
	unittest.AssertNotExistsBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1})
	s.PausedUntil = 0
	require.NoError(t, repo_model.UpdateGitHubSyncCols(t.Context(), s, "paused_until"))
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1})

	f.edit(func(f *fakeGitHub) {
		f.addIssue(2, "Before", mona)
		f.addIssue(3, "Interrupted", mona)
		f.addNote(3, "Retry this comment", mona)
		f.addIssue(4, "After", mona)
		f.fault, f.status = "/issues/3/comments", http.StatusServiceUnavailable
	})
	assert.Contains(t, runGitHubSync(t, repo).LastError, "503")
	unittest.AssertNotExistsBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 4})
	f.edit(func(f *fakeGitHub) { f.status = http.StatusTooManyRequests })
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "rate limited")
	assert.True(t, s.PausedUntil.AsTime().After(time.Now()))
	f.edit(func(f *fakeGitHub) { f.fault = "" })
	s.PausedUntil = 0
	require.NoError(t, repo_model.UpdateGitHubSyncCols(t.Context(), s, "paused_until"))
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 4)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 3})
	unittest.AssertCount(t, &issues_model.Comment{IssueID: issue.ID, Content: "Retry this comment"}, 1)

	// the issue disappears between reading the list and fetching its comments
	f.edit(func(f *fakeGitHub) {
		f.addIssue(5, "About to disappear", mona)
		f.addNote(5, "Too late", mona)
		f.addIssue(6, "Still here", mona)
		f.stall = func(r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/issues/5/comments") {
				f.edit(func(f *fakeGitHub) { f.gone[5] = http.StatusGone })
			}
		}
	})
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "GitHub #5")
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID, Title: "Still here"}, 1)
	assert.Equal(t, f.issues[6].Updated.Unix(), int64(s.Cursor))
	f.edit(func(f *fakeGitHub) { f.stall = nil })

	// polling GitHub costs none of the token owner's hourly limit while nothing changes
	runGitHubSync(t, repo)
	f.edit(func(f *fakeGitHub) { f.counted = 0 })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Zero(t, f.counted)

	// the last fifth of that limit is left to them
	f.edit(func(f *fakeGitHub) { f.left = 999 })
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "rate limited by GitHub")
	assert.Greater(t, s.PausedUntil.AsTime(), time.Now().Add(30*time.Minute))
	s.PausedUntil = 0
	require.NoError(t, repo_model.UpdateGitHubSyncCols(t.Context(), s, "paused_until"))

	// blocked hosts apply to every sync, not only when connecting
	loopback, err := policy.NewRule(policy.RuleSpec{CIDRs: []string{"loopback"}})
	require.NoError(t, err)
	defer test.MockVariableValue(&setting.Egress.Migrations.Deny, []policy.Rule{loopback})()
	s = runGitHubSync(t, repo)
	assert.NotEmpty(t, s.LastError)
}

func testGitHubSyncRestart(t *testing.T) {
	repo, f, _ := newGitHubSyncRepo(t, "gh-restart", repo_model.GitHubSyncAll)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.edit(func(f *fakeGitHub) {
		f.addIssue(1, "First", mona)
		f.addIssue(2, "Interrupted", mona).State = "closed"
		f.addNote(2, "After restart", mona)
		f.stall = func(r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/issues/2/comments") {
				cancel()
			}
		}
	})
	require.ErrorIs(t, githubsync.Run(ctx, repo.ID), context.Canceled)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 2})
	unittest.AssertNotExistsBean(t, &issues_model.Comment{IssueID: issue.ID})
	f.edit(func(f *fakeGitHub) { f.stall = nil })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 2)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: issue.ID, Content: "After restart"}, 1)
	fresh := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
	assert.Equal(t, 1, fresh.NumOpenIssues)
	assert.Equal(t, 1, fresh.NumClosedIssues)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue)
	resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-restart/issues", &api.CreateIssueOption{Title: "Next"}).AddTokenAuth(token), http.StatusCreated)
	assert.EqualValues(t, 3, DecodeJSON(t, resp, &api.Issue{}).Index)
}

func testGitHubSyncDisconnect(t *testing.T) {
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo, f, _ := newGitHubSyncRepo(t, "gh-leave", repo_model.GitHubSyncAll)
	f.edit(func(f *fakeGitHub) {
		f.issues[1] = &fakeIssue{Number: 1, Title: "Kept", State: "open", User: fakeUser{"mona", 7}, Created: f.tick()}
		f.issues[1].Updated = f.clock
	})
	runGitHubSync(t, repo)
	githubHead := f.revParse("refs/heads/main")

	require.NoError(t, githubsync.Disconnect(t.Context(), repo))
	s, err := repo_model.GetGitHubSync(t.Context(), repo.ID)
	require.NoError(t, err)
	assert.False(t, s.Connected())
	assert.Empty(t, s.Token, "the token is forgotten")
	_, err = createFile(user, repo, "after-disconnect.txt")
	require.NoError(t, err)
	runGitHubSync(t, repo)
	assert.Equal(t, githubHead, f.revParse("refs/heads/main"), "nothing reaches GitHub once disconnected")
	assert.Len(t, f.issues, 1)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "Kept"})

	// connecting the same repository again copies nothing twice
	_, err = githubsync.Connect(t.Context(), user, repo, githubsync.ConnectOptions{Repository: "octo/gh-leave", Token: f.token, Mode: repo_model.GitHubSyncAll})
	require.NoError(t, err)
	runGitHubSync(t, repo)
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 1)
	assert.Len(t, f.issues, 1)
	assert.Equal(t, localHead(t, repo, "main"), f.revParse("refs/heads/main"), "the commit made while disconnected is sent")

	// the token goes with the person who gave it
	leaver := &user_model.User{Name: "gh-leaver", Email: "gh-leaver@example.com", Passwd: "unused-Password-1"}
	require.NoError(t, user_model.CreateUser(t.Context(), leaver, &user_model.Meta{}))
	s, err = repo_model.GetGitHubSync(t.Context(), repo.ID)
	require.NoError(t, err)
	s.ConnectedByID = leaver.ID
	require.NoError(t, repo_model.UpdateGitHubSyncCols(t.Context(), s, "connected_by_id"))
	require.NoError(t, user_service.DeleteUser(t.Context(), leaver, true))
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.Token)
	assert.Contains(t, s.LastError, "connect it again")
	_, err = githubsync.Connect(t.Context(), user, repo, githubsync.ConnectOptions{Repository: "octo/gh-leave", Token: f.token, Mode: repo_model.GitHubSyncAll})
	require.NoError(t, err)
	runGitHubSync(t, repo)

	// nobody waits for a long import to disconnect
	reading, release := make(chan struct{}, 10), make(chan struct{})
	f.edit(func(f *fakeGitHub) {
		f.stall = func(r *http.Request) {
			reading <- struct{}{}
			<-release
		}
	})
	done := make(chan error, 1)
	go func() { done <- githubsync.Run(context.Background(), repo.ID) }()
	<-reading
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	assert.NoError(t, githubsync.Disconnect(ctx, repo))
	close(release)
	assert.NoError(t, <-done)
}

func testGitHubSyncRoutes(t *testing.T) {
	repo, f, secret := newGitHubSyncRepo(t, "gh-routes", repo_model.GitHubSyncFollow)
	writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, writer, perm.AccessModeWrite))

	link := "/user2/gh-routes/settings/github_sync"
	loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK)
	session := loginUser(t, writer.Name)
	session.MakeRequest(t, NewRequest(t, "GET", link), http.StatusNotFound)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{"action": "disconnect"}), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther)
	s, err := repo_model.GetGitHubSync(t.Context(), repo.ID)
	require.NoError(t, err)
	assert.True(t, s.Connected(), "nobody but an admin of the repository can disconnect it")

	for _, token := range []string{"", "not a\ntoken"} {
		loginUser(t, "user2").MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{"action": "connect", "github_repository": "octo/gh-routes", "mode": "follow", "token": token}), http.StatusOK)
	}
	resp := loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", "/user2/gh-routes/issues/new"), http.StatusSeeOther)
	assert.Contains(t, resp.Header().Get("Location"), "octo/gh-routes/issues/new", "issues are opened where they are accepted")

	hook := "/api/github/user2/gh-routes"
	payload := []byte(`{"zen":"ok"}`)
	for _, signature := range []string{"", "sha256=00", signWebhook("wrong", payload)} {
		req := NewRequestWithBody(t, "POST", hook, strings.NewReader(string(payload)))
		req.Header.Set("X-Hub-Signature-256", signature)
		MakeRequest(t, req, http.StatusNotFound)
	}
	renewed, err := githubsync.Connect(t.Context(), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), repo, githubsync.ConnectOptions{Repository: "octo/gh-routes", Token: f.token, Mode: repo_model.GitHubSyncFollow})
	require.NoError(t, err)
	assert.Empty(t, renewed, "the webhook keeps its secret when only the token is new")
	req := NewRequestWithBody(t, "POST", hook, strings.NewReader(string(payload)))
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, payload))
	MakeRequest(t, req, http.StatusNoContent)
	req = NewRequestWithBody(t, "POST", "/api/github/user2/no-such-repo", strings.NewReader(string(payload)))
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, payload))
	MakeRequest(t, req, http.StatusNotFound)

	func() {
		defer test.MockVariableValue(&setting.Service.RequireSignInViewStrict, true)()
		defer test.MockVariableValue(&testWebRoutes, routers.NormalRoutes())()
		req := NewRequestWithBody(t, "POST", hook, strings.NewReader(string(payload)))
		req.Header.Set("X-GitHub-Event", "ping")
		req.Header.Set("X-Hub-Signature-256", signWebhook(secret, payload))
		MakeRequest(t, req, http.StatusNoContent) // GitHub never signs in
	}()

	admin := loginUser(t, "user2")
	admin.MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{"action": "disconnect"}), http.StatusSeeOther)
	s, err = repo_model.GetGitHubSync(t.Context(), repo.ID)
	require.NoError(t, err)
	assert.False(t, s.Connected())
}

func testGitHubSyncPrivateArea(t *testing.T) {
	defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()
	repo, f, _ := newGitHubSyncRepo(t, "gh-area", repo_model.GitHubSyncFollow)
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: repo.OwnerID})
	area, err := privatearea.Create(t.Context(), repo, owner, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRolePublish, People: []*user_model.User{owner}})
	require.NoError(t, err)
	head := f.commit("main", "", "from-github.txt", "hello")
	runGitHubSync(t, repo)
	assert.Equal(t, head, localHead(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID}), "main"))
}

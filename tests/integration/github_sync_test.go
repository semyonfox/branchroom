// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/egress/policy"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/migration"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/routers"
	"gitea.dev/services/githubsync"
	issue_service "gitea.dev/services/issue"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBranchroomGitHubSync(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		t.Run("Follow", testGitHubSyncFollow)
		t.Run("Numbers", testGitHubSyncNumbers)
		t.Run("Mirror", testGitHubSyncMirror)
		t.Run("Code", testGitHubSyncCode)
		t.Run("Discussions", testGitHubSyncDiscussions)
		t.Run("Untrusted", testGitHubSyncUntrusted)
		t.Run("Failures", testGitHubSyncFailures)
		t.Run("Disconnect", testGitHubSyncDisconnect)
		t.Run("Routes", testGitHubSyncRoutes)
	})
}

// newGitHubSyncRepo makes a private repository here, a GitHub copy of it, and connects them
func newGitHubSyncRepo(t *testing.T, name string, mode repo_model.GitHubSyncMode) (*repo_model.Repository, *fakeGitHub, string) {
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo, err := repo_service.CreateRepositoryDirectly(t.Context(), user, user, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", DefaultBranch: "main", IsPrivate: true}, true)
	require.NoError(t, err)
	f := newFakeGitHub(t, "octo", name)
	f.seed(filepath.Join(setting.RepoRootPath, gitrepo.RepoCodeGitRepoRelativePath(repo.OwnerName, repo.Name)))
	secret, err := githubsync.Connect(t.Context(), user, repo, githubsync.ConnectOptions{Repository: "octo/" + name, Token: f.token, Mode: mode})
	require.NoError(t, err)
	return repo, f, secret
}

func runGitHubSync(t *testing.T, repo *repo_model.Repository) *repo_model.GitHubSync {
	require.NoError(t, githubsync.Run(t.Context(), repo.ID))
	s, err := repo_model.GetGitHubSync(t.Context(), repo.ID)
	require.NoError(t, err)
	return s
}

func localHead(t *testing.T, repo *repo_model.Repository, branch string) string {
	sha, err := git.GetBranchCommitID(t.Context(), repo, branch)
	require.NoError(t, err)
	return sha
}

func signWebhook(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func testGitHubSyncFollow(t *testing.T) {
	repo, f, secret := newGitHubSyncRepo(t, "gh-follow", repo_model.GitHubSyncFollow)
	head := f.commit("main", "", "from-github.txt", "hello")
	f.edit(func(f *fakeGitHub) {
		f.issues[1] = &fakeIssue{Number: 1, Title: "Broken build", Body: "It fails", State: "open", User: fakeUser{"mona", 7}, Created: f.tick()}
		f.issues[1].Updated = f.clock
		f.addNote(1, "Same here", fakeUser{"hubot", 8})
		feature := f.commit("feature", head, "feature.txt", "feature")
		f.git("update-ref", "refs/pull/2/head", feature)
		f.issues[2] = &fakeIssue{Number: 2, Title: "Add feature", Body: "Please merge", State: "open", User: fakeUser{"mona", 7}, Created: f.tick(), Head: "feature", Base: "main", HeadSHA: feature}
		f.issues[2].Updated = f.clock
		f.reviews[2] = []*fakeReview{{ID: 900, State: "APPROVED", Body: "Looks good", User: fakeUser{"hubot", 8}, Submit: stamp(f.tick()), CommitID: feature}}
	})

	s := runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, head, localHead(t, repo, "main"), "follow fast-forwards from GitHub")
	assert.Equal(t, head, s.LastCommit)
	assert.NotZero(t, s.LastSyncUnix)

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1})
	assert.Equal(t, "Broken build", issue.Title)
	assert.Equal(t, "mona", issue.OriginalAuthor, "a GitHub author without an account here keeps their GitHub name")
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: issue.ID, Content: "Same here", OriginalAuthor: "hubot"})
	pull := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 2, IsPull: true})
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{IssueID: pull.ID})
	assert.Equal(t, f.revParse("refs/heads/feature"), localHead(t, repo, "feature"))

	// an approval from GitHub never counts towards branch protection here
	review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pull.ID, Type: issues_model.ReviewTypeApprove})
	assert.False(t, review.Official)
	rule := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "main", RequiredApprovals: 1}
	assert.Zero(t, issues_model.GetGrantedApprovalsCount(t.Context(), rule, pr, f.revParse("refs/heads/feature")))

	// GitHub is in charge of issues, a new one here would take a number GitHub hands out next
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-follow/issues", &api.CreateIssueOption{Title: "here"}).AddTokenAuth(token), http.StatusBadRequest)

	// replayed and late deliveries only wake sync up, the state always comes from GitHub
	f.edit(func(f *fakeGitHub) { f.issues[1].Title, f.issues[1].Updated = "Broken build on main", f.tick() })
	stale := []byte(`{"action":"edited","issue":{"number":1,"title":"Broken build"}}`)
	for range 2 {
		req := NewRequestWithBody(t, "POST", "/api/github/user2/gh-follow", strings.NewReader(string(stale)))
		req.Header.Set("X-GitHub-Event", "issues")
		req.Header.Set("X-Hub-Signature-256", signWebhook(secret, stale))
		MakeRequest(t, req, http.StatusNoContent)
	}
	runGitHubSync(t, repo)
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	issue = unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID})
	assert.Equal(t, "Broken build on main", issue.Title)
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 2)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: issue.ID, Type: issues_model.CommentTypeComment}, 1)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.ID}, 1)

	// a GitHub migration leaves the same rows without sync records, those are recognised instead of copied again
	_, err := db.GetEngine(t.Context()).Where("repo_id = ?", repo.ID).Delete(&repo_model.GitHubSyncItem{})
	require.NoError(t, err)
	f.edit(func(f *fakeGitHub) {
		f.issues[1].Title = "Renamed since the migration"
		f.issues[1].Updated, f.issues[2].Updated = f.tick(), f.clock
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 2)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: issue.ID, Type: issues_model.CommentTypeComment}, 1)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.ID}, 1)

	assert.Zero(t, f.writes, "nothing is written to GitHub while following it")
}

func testGitHubSyncNumbers(t *testing.T) {
	repo, f, _ := newGitHubSyncRepo(t, "gh-numbers", repo_model.GitHubSyncFollow)
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	local := &issues_model.Issue{RepoID: repo.ID, Repo: repo, Title: "Opened here before connecting", PosterID: user.ID, Poster: user}
	perm, err := access_model.GetIndividualUserRepoPermission(t.Context(), repo, user)
	require.NoError(t, err)
	require.NoError(t, githubsync.Disconnect(t.Context(), repo))
	require.NoError(t, issue_service.NewIssue(t.Context(), repo, perm, local, issue_service.NewIssueOptions{}))
	_, err = githubsync.Connect(t.Context(), user, repo, githubsync.ConnectOptions{Repository: "octo/gh-numbers", Token: f.token, Mode: repo_model.GitHubSyncFollow})
	require.NoError(t, err)
	f.edit(func(f *fakeGitHub) {
		for _, number := range []int{2, 1, 3} {
			f.issues[number] = &fakeIssue{Number: number, Title: fmt.Sprintf("GitHub %d", number), State: "open", User: fakeUser{"mona", 7}, Created: f.tick()}
			f.issues[number].Updated = f.clock
		}
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	for index, title := range map[int64]string{1: local.Title, 2: "GitHub 2", 3: "GitHub 3", 4: "GitHub 1"} {
		assert.Equal(t, title, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: index}).Title)
	}
}

func testGitHubSyncMirror(t *testing.T) {
	ctx := t.Context()
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	f := newFakeGitHub(t, "octo", "gh-mirror")
	f.seed(filepath.Join(setting.RepoRootPath, gitrepo.RepoCodeGitRepoRelativePath("user2", "repo1")))
	cloneURL, err := url.Parse(githubsync.GitBaseURL + "octo/gh-mirror.git")
	require.NoError(t, err)
	cloneURL.User = url.UserPassword("x-access-token", f.token)
	opts := migration.MigrateOptions{RepoName: "gh-mirror", Mirror: true, Private: true, CloneAddr: cloneURL.String()}
	repo, err := repo_service.CreateRepositoryDirectly(ctx, user, user, repo_service.CreateRepoOptions{Name: opts.RepoName, IsPrivate: true, IsMirror: true}, false)
	require.NoError(t, err)
	repo, err = repo_service.MigrateRepositoryGitData(ctx, user, repo, opts, nil)
	require.NoError(t, err)
	_, err = githubsync.Connect(ctx, user, repo, githubsync.ConnectOptions{Repository: "octo/gh-mirror", Token: f.token, Mode: repo_model.GitHubSyncFollow})
	require.NoError(t, err)

	// following a mirror keeps its Git pull and adds the discussions
	head := f.commit("master", "", "from-github.txt", "hello")
	f.edit(func(f *fakeGitHub) {
		f.issues[3] = &fakeIssue{Number: 3, Title: "On a mirror", State: "open", User: fakeUser{"mona", 7}, Created: f.tick()}
		f.issues[3].Updated = f.clock
	})
	s := runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, head, localHead(t, repo, "master"))
	assert.Equal(t, head, s.LastCommit)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 3, Title: "On a mirror"})

	// writing to GitHub needs a repository that is not a mirror
	require.NoError(t, githubsync.SetMode(ctx, repo, repo_model.GitHubSyncCode))
	repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
	assert.False(t, repo.IsMirror)
	_, err = createFile(user, repo, "written-here.txt")
	require.NoError(t, err)
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, localHead(t, repo, "master"), f.revParse("refs/heads/master"))
	stray, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(refname)", "refs/refs/").WithRepo(repo).RunStdString(ctx)
	require.NoError(t, err)
	assert.Empty(t, stray, "GitHub's branches land under refs/heads only")
}

func testGitHubSyncCode(t *testing.T) {
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo, f, _ := newGitHubSyncRepo(t, "gh-code", repo_model.GitHubSyncCode)
	runGitHubSync(t, repo)

	// here to GitHub
	_, err := createFile(user, repo, "written-here.txt")
	require.NoError(t, err)
	runGitHubSync(t, repo)
	assert.Equal(t, localHead(t, repo, "main"), f.revParse("refs/heads/main"))

	// GitHub to here
	fromGitHub := f.commit("main", "", "written-there.txt", "there")
	s := runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, fromGitHub, localHead(t, repo, "main"))

	// a new branch here reaches GitHub, deleting it here does not delete it there
	_, err = createFileInBranch(user, repo, createFileInBranchOptions{OldBranch: "main", NewBranch: "topic"}, map[string]string{"topic.txt": "topic"})
	require.NoError(t, err)
	runGitHubSync(t, repo)
	topic := f.revParse("refs/heads/topic")
	require.Equal(t, localHead(t, repo, "topic"), topic)
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	require.NoError(t, repo_service.DeleteBranch(t.Context(), user, repo, gitRepo, "topic"))
	gitRepo.Close()
	runGitHubSync(t, repo)
	assert.Equal(t, topic, f.revParse("refs/heads/topic"))

	// a branch protected here is not deleted from GitHub, and GitHub's refs stay out of clones
	require.NoError(t, db.Insert(t.Context(), &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "release", CanPush: true}))
	release := f.commit("release", fromGitHub, "release.txt", "release")
	runGitHubSync(t, repo)
	require.Equal(t, release, localHead(t, repo, "release"))
	f.git("update-ref", "-d", "refs/heads/release")
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "release: ")
	_, err = git.GetBranchCommitID(t.Context(), repo, "release")
	assert.NoError(t, err)
	advertised, _, err := gitcmd.NewCommand("upload-pack", "--advertise-refs", ".").WithRepo(repo).RunStdString(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, advertised, "branchroom-github")

	// both sides at once: the branch stops, each side keeps its commit, nothing is forced
	_, err = createFile(user, repo, "both-here.txt")
	require.NoError(t, err)
	here := localHead(t, repo, "main")
	there := f.commit("main", fromGitHub, "both-there.txt", "there")
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "main: diverged")
	assert.Equal(t, here, localHead(t, repo, "main"))
	assert.Equal(t, there, f.revParse("refs/heads/main"))
	ref := unittest.AssertExistsAndLoadBean(t, &repo_model.GitHubSyncRef{RepoID: repo.ID, RefName: "refs/heads/main"})
	assert.Equal(t, repo_model.GitHubRefDiverged, ref.Problem)
	assert.Equal(t, here, ref.LocalSHA)
	assert.Equal(t, there, ref.RemoteSHA)

	// a commit from GitHub that carries a secret is stopped by push protection, like a push here would be
	defer test.MockVariableValue(&setting.SecretScanning.PushProtection, true)()
	f.commit("leaky", fromGitHub, "config.ini", "aws_access_key_id = AKIA"+"Q3EGRKMT2OQ5VY7Z\n")
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "leaky: secret")
	_, err = git.GetBranchCommitID(t.Context(), repo, "leaky")
	assert.Error(t, err, "the branch with a secret never arrives here")
}

func testGitHubSyncDiscussions(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-all", repo_model.GitHubSyncAll)
	runGitHubSync(t, repo)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)

	// an issue here reaches GitHub with who wrote it and a marker, and is not copied back
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-all/issues", &api.CreateIssueOption{Title: "Written here", Body: "Body here"}).AddTokenAuth(token), http.StatusCreated)
	runGitHubSync(t, repo)
	require.Len(t, f.issues, 1)
	remote := f.issues[1]
	assert.Equal(t, "Written here", remote.Title)
	assert.Contains(t, remote.Body, "Written by user2 on Cearta")
	assert.Contains(t, remote.Body, "<!-- cearta-sync ")
	writes := f.writes
	runGitHubSync(t, repo)
	runGitHubSync(t, repo)
	assert.Equal(t, writes, f.writes, "an echo of our own write changes nothing")
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 1)
	local := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "Written here"})
	assert.Equal(t, "Body here", local.Content, "the marker never shows here")

	// a comment on GitHub arrives, a comment here goes there
	f.edit(func(f *fakeGitHub) { f.addNote(1, "Reply on GitHub", fakeUser{"mona", 7}) })
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-all/issues/%d/comments", local.Index), &api.CreateIssueCommentOption{Body: "Reply here"}).AddTokenAuth(token), http.StatusCreated)
	runGitHubSync(t, repo)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: local.ID, Content: "Reply on GitHub", OriginalAuthor: "mona"})
	var mine *fakeNote
	for _, n := range f.notes {
		if strings.HasPrefix(n.Body, "Reply here") {
			mine = n
		}
	}
	require.NotNil(t, mine)
	runGitHubSync(t, repo)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: local.ID, Type: issues_model.CommentTypeComment}, 2)
	assert.Len(t, f.notes, 2)

	// both sides edit the same issue: the newer edit wins and the older one stays in the edit history here
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/gh-all/issues/%d", local.Index), &api.EditIssueOption{Body: new("Edited here")}).AddTokenAuth(token), http.StatusCreated)
	f.edit(func(f *fakeGitHub) {
		f.clock = time.Now().Add(time.Minute) // GitHub's edit is the later one
		f.issues[1].Body, f.issues[1].Updated = "Edited on GitHub", f.clock
	})
	runGitHubSync(t, repo)
	local = unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: local.ID})
	assert.Equal(t, "Edited on GitHub", local.Content)
	history, err := issues_model.FetchIssueContentHistoryList(ctx, local.ID, 0)
	require.NoError(t, err)
	assert.NotEmpty(t, history, "the edit made here is kept in the history")
	assert.Equal(t, "Edited on GitHub", f.issues[1].Body, "GitHub's newer edit is not overwritten")

	// a crash after GitHub stored a comment but before it was recorded here does not send it twice
	f.edit(func(f *fakeGitHub) { f.dropped = true })
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-all/issues/%d/comments", local.Index), &api.CreateIssueCommentOption{Body: "Sent once"}).AddTokenAuth(token), http.StatusCreated)
	require.NoError(t, githubsync.Run(ctx, repo.ID))
	runGitHubSync(t, repo)
	s := runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	sent := 0
	for _, n := range f.notes {
		if strings.HasPrefix(n.Body, "Sent once") {
			sent++
		}
	}
	assert.Equal(t, 1, sent)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: local.ID, Content: "Sent once"}, 1)

	// an approval here becomes a comment on GitHub unless the token's own account made it, an agent's never approves
	head := f.commit("feature", f.revParse("refs/heads/main"), "feature.txt", "x")
	f.git("update-ref", "refs/pull/2/head", head)
	f.edit(func(f *fakeGitHub) {
		f.issues[2] = &fakeIssue{Number: 2, Title: "From GitHub", State: "open", User: fakeUser{"mona", 7}, Created: f.tick(), Head: "feature", Base: "main", HeadSHA: head}
		f.issues[2].Updated = f.clock
	})
	runGitHubSync(t, repo)
	pull := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "From GitHub"})
	pause := func(until timeutil.TimeStamp) {
		s.PausedUntil = until
		require.NoError(t, repo_model.UpdateGitHubSyncCols(ctx, s, "paused_until"))
	}
	pause(timeutil.TimeStampNow().Add(3600)) // the review would be sent before it is credited below
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-all/pulls/%d/reviews", pull.Index), &api.CreatePullReviewOptions{Event: api.ReviewStateApproved, Body: "Ship it"}).AddTokenAuth(token), http.StatusOK)
	review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pull.ID, Type: issues_model.ReviewTypeApprove})
	require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "review", TargetID: review.ID, Agent: "helper-bot"}))
	pause(0)
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	require.Len(t, f.reviews[2], 1)
	assert.Equal(t, "COMMENTED", f.reviews[2][0].State)
	assert.Contains(t, f.reviews[2][0].Body, "Approved by the agent helper-bot for user2 on Cearta")
	runGitHubSync(t, repo)
	assert.Len(t, f.reviews[2], 1)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.ID}, 1) // our own review is not copied back
}

// anyone who can comment on GitHub can read a marker there and write their own
func testGitHubSyncUntrusted(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-untrusted", repo_model.GitHubSyncAll)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-untrusted/issues", &api.CreateIssueOption{Title: "Ours"}).AddTokenAuth(token), http.StatusCreated)
	s := runGitHubSync(t, repo)
	victim := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: 2}) // in another repository
	victimIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	mona := fakeUser{"mona", 7}
	var note *fakeNote
	f.edit(func(f *fakeGitHub) {
		note = f.addNote(1, fmt.Sprintf("mine\n\n<!-- cearta-sync %s comment %d -->", s.Marker, victim.ID), mona)
		f.issues[2] = &fakeIssue{Number: 2, Title: "forged", Body: fmt.Sprintf("mine\n\n<!-- cearta-sync %s issue %d -->", s.Marker, victimIssue.ID), State: "open", User: mona, Created: f.tick()}
		f.issues[2].Updated = f.clock
	})
	runGitHubSync(t, repo)
	f.edit(func(f *fakeGitHub) {
		note.Body = strings.Replace(note.Body, "mine", "overwritten", 1)
		f.issues[2].Body, f.issues[2].State = strings.Replace(f.issues[2].Body, "mine", "overwritten", 1), "closed"
		note.Updated = f.tick()
		f.issues[1].Updated, f.issues[2].Updated = f.clock, f.clock
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Equal(t, victim.Content, unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: victim.ID}).Content, "a forged marker reaches a comment in another repository")
	assert.Equal(t, victimIssue.Content, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: victimIssue.ID}).Content, "a forged marker reaches an issue in another repository")
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{OriginalAuthor: "mona", Content: "overwritten"})
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID, Title: "forged", IsClosed: true}, 1)
	fresh := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
	assert.Equal(t, 1, fresh.NumClosedIssues)
	assert.Equal(t, 1, fresh.NumOpenIssues)

	require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second))
	found := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/gh-untrusted/issues?state=all&q=forged").AddTokenAuth(token), http.StatusOK), []*api.Issue{})
	assert.Len(t, found, 1, "an imported issue can be searched")

	// something deleted here does not stop the sync when GitHub edits it
	local := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{OriginalAuthor: "mona", Content: "overwritten"})
	require.NoError(t, issues_model.DeleteComment(ctx, local))
	f.edit(func(f *fakeGitHub) {
		note.Body, note.Updated = "edited after it was deleted here", f.tick()
		f.addNote(1, "after the deleted one", mona)
	})
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	unittest.AssertCount(t, &issues_model.Comment{OriginalAuthor: "mona", Content: "after the deleted one"}, 1)
	forged := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "forged"})
	require.NoError(t, issue_service.DeleteIssue(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), forged))
	f.edit(func(f *fakeGitHub) {
		f.issues[2].Title, f.issues[2].Updated = "edited after it was deleted here", f.tick()
	})
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
}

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
}

func testGitHubSyncRoutes(t *testing.T) {
	repo, _, secret := newGitHubSyncRepo(t, "gh-routes", repo_model.GitHubSyncFollow)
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

	hook := "/api/github/user2/gh-routes"
	payload := []byte(`{"zen":"ok"}`)
	for _, signature := range []string{"", "sha256=00", signWebhook("wrong", payload)} {
		req := NewRequestWithBody(t, "POST", hook, strings.NewReader(string(payload)))
		req.Header.Set("X-Hub-Signature-256", signature)
		MakeRequest(t, req, http.StatusNotFound)
	}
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

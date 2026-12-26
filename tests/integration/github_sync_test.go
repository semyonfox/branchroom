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

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/migration"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/githubsync"
	issue_service "gitea.dev/services/issue"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBranchroomGitHubSync(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		t.Run("Follow", testGitHubSyncFollow)
		t.Run("Stopped", testGitHubSyncStopped)
		t.Run("Numbers", testGitHubSyncNumbers)
		t.Run("Mirror", testGitHubSyncMirror)
		t.Run("Code", testGitHubSyncCode)
		t.Run("Discussions", testGitHubSyncDiscussions)
		t.Run("Edits", testGitHubSyncEdits)
		t.Run("Moved", testGitHubSyncMoved)
		t.Run("Untrusted", testGitHubSyncUntrusted)
		t.Run("Failures", testGitHubSyncFailures)
		t.Run("Restart", testGitHubSyncRestart)
		t.Run("Restore", testGitHubSyncRestore)
		t.Run("Disconnect", testGitHubSyncDisconnect)
		t.Run("Routes", testGitHubSyncRoutes)
		t.Run("PrivateArea", testGitHubSyncPrivateArea)
		t.Run("RepeatedChecks", testGitHubRepeatedChecks)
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
	require.NoError(t, git_model.UpdateProtectBranch(t.Context(), repo, &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "main"}, git_model.WhitelistOptions{}))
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
		f.addLine(&fakeLine{Issue: 2, Path: "feature.txt", Line: 1, Body: "Nice line", User: f.reviews[2][0].User})
	})

	s := runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, head, localHead(t, repo, "main"), "follow fast-forwards from GitHub, also when nobody may push to main here")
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
	line := &issues_model.Comment{IssueID: pull.ID, Type: issues_model.CommentTypeComment, Content: "Comment on `feature.txt` line 1:\n\nNice line"}
	unittest.AssertCount(t, line, 1)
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
	unittest.AssertCount(t, line, 1)

	// zero is also the original author id of everything written here
	f.edit(func(f *fakeGitHub) {
		f.addNote(2, "Unidentified comment", fakeUser{})
		f.reviews[2] = append(f.reviews[2], &fakeReview{ID: 901, State: "COMMENTED", Body: "Unidentified review", Submit: stamp(f.clock), CommitID: review.CommitID})
	})
	now := timeutil.TimeStamp(f.clock.Unix())
	require.NoError(t, issues_model.InsertIssueComments(t.Context(), []*issues_model.Comment{{IssueID: pull.ID, Type: issues_model.CommentTypeComment, PosterID: 2, Content: "Local comment", CreatedUnix: now}}))
	require.NoError(t, issues_model.InsertReviews(t.Context(), []*issues_model.Review{{IssueID: pull.ID, ReviewerID: 2, Content: "Local review", CreatedUnix: now, Type: issues_model.ReviewTypeComment, CommitID: review.CommitID}}))
	require.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: pull.ID, Content: "Unidentified comment"}, 1)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.ID, Content: "Unidentified review"}, 1)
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

	_, err := createFile(user, repo, "written-here.txt")
	require.NoError(t, err)
	runGitHubSync(t, repo)
	assert.Equal(t, localHead(t, repo, "main"), f.revParse("refs/heads/main"))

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

	// rewinding either branch must not silently restore the commits that were removed
	f.edit(func(f *fakeGitHub) {
		f.addPull(2, "Rewritten here", "here", "main", mona)
		f.commit("there", fromGitHub, "there.txt", "there")
		f.addPull(1, "Still open", "open", "main", mona)
	})
	require.Empty(t, runGitHubSync(t, repo).LastError)
	open := localHead(t, repo, "open")
	pullRef := importedPull(t, repo, 2).GetGitHeadRefName()
	require.NoError(t, git.UpdateRef(t.Context(), repo, "refs/heads/here", fromGitHub))
	require.NoError(t, git.UpdateRef(t.Context(), repo, pullRef, fromGitHub))
	f.git("update-ref", "refs/heads/there", fromGitHub)
	f.git("update-ref", "-d", "refs/heads/open")
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "here: diverged")
	assert.Contains(t, s.LastError, "there: diverged")
	assert.Equal(t, fromGitHub, localHead(t, repo, "here"))
	pullHead, err := git.GetFullCommitID(t.Context(), repo, pullRef)
	require.NoError(t, err)
	assert.Equal(t, fromGitHub, pullHead)
	assert.Equal(t, fromGitHub, f.revParse("refs/heads/there"))
	assert.Contains(t, s.LastError, "open: deleted_on_github")
	assert.Empty(t, f.revParse("refs/heads/open"))
	assert.Equal(t, open, localHead(t, repo, "open"))
	f.edit(func(f *fakeGitHub) { f.issues[1].State, f.issues[1].Updated = "closed", f.tick() })
	runGitHubSync(t, repo)
	runGitHubSync(t, repo)
	_, err = git.GetBranchCommitID(t.Context(), repo, "open")
	assert.Error(t, err)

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

	// a new pull can arrive after the branches have already diverged
	require.NoError(t, git.UpdateRef(t.Context(), repo, "refs/heads/split", here))
	var remoteHead string
	f.edit(func(f *fakeGitHub) {
		remoteHead = f.addPull(3, "Already split", "split", "main", mona).HeadSHA
		f.results[remoteHead] = []map[string]any{{"context": "build", "state": "success"}}
		f.addIssue(4, "After the split", mona)
	})
	s = runGitHubSync(t, repo)
	assert.Equal(t, f.issues[4].Updated.Unix(), int64(s.Cursor))
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID, Title: "After the split"}, 1)
	refName := importedPull(t, repo, 3).GetGitHeadRefName()
	pullHead, err = git.GetFullCommitID(t.Context(), repo, refName)
	require.NoError(t, err)
	assert.Equal(t, here, pullHead)
	status := &git_model.CommitStatus{RepoID: repo.ID, Context: "GitHub: build"}
	unittest.AssertCount(t, status, 0)
	require.NoError(t, git.UpdateRef(t.Context(), repo, "refs/heads/split", remoteHead))
	runGitHubSync(t, repo)
	pullHead, err = git.GetFullCommitID(t.Context(), repo, refName)
	require.NoError(t, err)
	assert.Equal(t, remoteHead, pullHead)
	status.SHA = remoteHead
	unittest.AssertCount(t, status, 1)

	// GitHub renamed and pushed the open branch just after the fetch
	f.edit(func(f *fakeGitHub) {
		f.stall = func(r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/issues") {
				f.edit(func(f *fakeGitHub) {
					f.stall = nil
					sha := f.commit("renamed", remoteHead, "later.txt", "later")
					f.git("update-ref", "refs/pull/3/head", sha)
					f.issues[3].Head, f.issues[3].HeadSHA, f.issues[3].Updated = "renamed", sha, f.tick()
					f.addIssue(5, "After the rename", mona)
				})
			}
		}
	})
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "has not arrived")
	assert.Equal(t, f.issues[5].Updated.Unix(), int64(s.Cursor))
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID, Title: "After the rename"}, 1)
	runGitHubSync(t, repo)
	assert.Equal(t, "renamed", importedPull(t, repo, 3).HeadBranch)

	// a commit from GitHub that carries a secret is stopped by push protection, like a push here would be
	defer test.MockVariableValue(&setting.SecretScanning.PushProtection, true)()
	f.commit("leaky", fromGitHub, "config.ini", "aws_access_key_id = AKIA"+"Q3EGRKMT2OQ5VY7Z\n")
	s = runGitHubSync(t, repo)
	assert.Contains(t, s.LastError, "leaky: secret")
	_, err = git.GetBranchCommitID(t.Context(), repo, "leaky")
	assert.Error(t, err, "the branch with a secret never arrives here")
}

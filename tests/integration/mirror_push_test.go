// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/egress/policy"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/migration"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	mirror_service "gitea.dev/services/mirror"
	repo_service "gitea.dev/services/repository"
	wiki_service "gitea.dev/services/wiki"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMirrorPush(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, serverURL *url.URL) {
		t.Run("SettingsUpdate", func(t *testing.T) {
			session := loginUser(t, "user2")
			repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
			testCreatePushMirror(t, session, "user2", "repo2", "https://127.0.0.1/user1/repo1.git", "", "", "24h")

			pushMirrors, cnt, err := repo_model.GetPushMirrorsByRepoID(t.Context(), repo2.ID, db.ListOptions{})
			assert.NoError(t, err)
			assert.EqualValues(t, 1, cnt)
			assert.Equal(t, 24*time.Hour, pushMirrors[0].Interval)
			repo2PushMirrorID := pushMirrors[0].ID

			// update repo2 push mirror
			assert.True(t, doUpdatePushMirror(t, session, "user2", "repo2", repo2PushMirrorID, "10m0s"))
			pushMirror := unittest.AssertExistsAndLoadBean(t, &repo_model.PushMirror{ID: repo2PushMirrorID})
			assert.Equal(t, 10*time.Minute, pushMirror.Interval)

			// avoid updating repo2 push mirror from repo1
			assert.False(t, doUpdatePushMirror(t, session, "user2", "repo1", repo2PushMirrorID, "20m0s"))
			pushMirror = unittest.AssertExistsAndLoadBean(t, &repo_model.PushMirror{ID: repo2PushMirrorID})
			assert.Equal(t, 10*time.Minute, pushMirror.Interval) // not changed

			// avoid deleting repo2 push mirror from repo1
			assert.False(t, doRemovePushMirror(t, session, "user2", "repo1", repo2PushMirrorID))
			unittest.AssertExistsAndLoadBean(t, &repo_model.PushMirror{ID: repo2PushMirrorID})

			// delete repo2 push mirror
			assert.True(t, doRemovePushMirror(t, session, "user2", "repo2", repo2PushMirrorID))
			unittest.AssertNotExistsBean(t, &repo_model.PushMirror{ID: repo2PushMirrorID})
		})
		t.Run("APIDelete", func(t *testing.T) {
			testMirrorPushAPIDelete(t, serverURL)
		})
		t.Run("Push", func(t *testing.T) {
			testMirrorPush(t, serverURL)
		})
		t.Run("WikiDefaultBranchMismatch", func(t *testing.T) {
			testMirrorPushWikiDefaultBranchMismatch(t, serverURL)
		})
		t.Run("MakePrimary", func(t *testing.T) {
			testMirrorMakePrimary(t, serverURL)
		})
	})
}

func testMirrorPushAPIDelete(t *testing.T, u *url.URL) {
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	createPushMirror := func() string {
		req := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/push_mirrors", &api.CreatePushMirrorOption{
			RemoteAddress:  u.String() + "user2/repo1.git",
			RemoteUsername: "user2",
			RemotePassword: userPassword,
			Interval:       "0",
		}).AddTokenAuth(token)
		return DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.PushMirror{}).RemoteName
	}

	remoteName := createPushMirror()
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/repos/user2/repo1/push_mirrors/"+remoteName).AddTokenAuth(token), http.StatusNoContent)
	_, err := git.GetRemoteAddress(t.Context(), repo1, remoteName)
	assert.True(t, git.IsRemoteNotExistError(err))
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/repos/user2/repo1/push_mirrors/"+remoteName).AddTokenAuth(token), http.StatusNotFound)

	remoteName = createPushMirror()
	_, err = git.GetRemoteAddress(t.Context(), repo1.WikiStorageRepo(), remoteName)
	require.NoError(t, err)
	require.NoError(t, git.ManagedRemoteRemove(t.Context(), repo1, remoteName))
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/repos/user2/repo1/push_mirrors/"+remoteName).AddTokenAuth(token), http.StatusNoContent)
	_, err = git.GetRemoteAddress(t.Context(), repo1.WikiStorageRepo(), remoteName)
	assert.True(t, git.IsRemoteNotExistError(err))
}

func testMirrorPush(t *testing.T, u *url.URL) {
	_ = db.TruncateBeans(t.Context(), &repo_model.PushMirror{})
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	srcRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})

	mirrorRepo, err := repo_service.CreateRepositoryDirectly(t.Context(), user, user, repo_service.CreateRepoOptions{
		Name: "test-push-mirror",
	}, true)
	assert.NoError(t, err)

	session := loginUser(t, user.Name)

	branchPrefix := setting.Repository.PullRequest.MergeQueueBranchPrefix
	queueBranch, ordinaryBranch := branchPrefix+"queued", branchPrefix+"ordinary"
	for _, branch := range []string{queueBranch, ordinaryBranch} {
		require.NoError(t, git.CreateBranch(t.Context(), srcRepo, branch, "master"))
		defer func() { assert.NoError(t, git.DeleteBranch(t.Context(), srcRepo, branch, true)) }()
	}
	queueEntry := &pull_model.MergeQueueEntry{RepoID: srcRepo.ID, PullID: 2, GroupRef: git.BranchPrefix + queueBranch}
	require.NoError(t, db.Insert(t.Context(), queueEntry))
	defer func() { assert.NoError(t, db.DeleteByIDs[pull_model.MergeQueueEntry](t.Context(), queueEntry.ID)) }()

	pushMirrorURL := fmt.Sprintf("%s%s/%s", u.String(), url.PathEscape(user.Name), url.PathEscape(mirrorRepo.Name))
	testCreatePushMirror(t, session, user.Name, srcRepo.Name, pushMirrorURL, user.LowerName, userPassword, "0")

	mirrors, _, err := repo_model.GetPushMirrorsByRepoID(t.Context(), srcRepo.ID, db.ListOptions{})
	assert.NoError(t, err)
	assert.Len(t, mirrors, 1)

	ok := mirror_service.SyncPushMirror(t.Context(), mirrors[0].ID)
	assert.True(t, ok)
	assert.NotZero(t, unittest.AssertExistsAndLoadBean(t, &repo_model.PushMirror{ID: mirrors[0].ID}).LastUpdateUnix)

	srcGitRepo, err := git.OpenRepository(t.Context(), srcRepo)
	assert.NoError(t, err)
	defer srcGitRepo.Close()

	srcCommit, err := srcGitRepo.GetBranchCommit(t.Context(), "master")
	assert.NoError(t, err)

	mirrorGitRepo, err := git.OpenRepository(t.Context(), mirrorRepo)
	assert.NoError(t, err)
	defer mirrorGitRepo.Close()

	mirrorCommit, err := mirrorGitRepo.GetBranchCommit(t.Context(), "master")
	assert.NoError(t, err)

	assert.Equal(t, srcCommit.ID, mirrorCommit.ID)
	assert.False(t, git.IsBranchExist(t.Context(), mirrorRepo, queueBranch))
	assert.True(t, git.IsBranchExist(t.Context(), mirrorRepo, ordinaryBranch))

	defer test.MockVariableValue(&setting.Egress, setting.Egress)()
	setting.Egress.Migrations = setting.EgressPolicy{Mode: policy.Lax}
	assert.False(t, mirror_service.SyncPushMirror(t.Context(), mirrors[0].ID))
	assert.NotEmpty(t, unittest.AssertExistsAndLoadBean(t, &repo_model.PushMirror{ID: mirrors[0].ID}).LastError)

	// Cleanup
	assert.True(t, doRemovePushMirror(t, session, user.Name, srcRepo.Name, mirrors[0].ID))
	mirrors, _, err = repo_model.GetPushMirrorsByRepoID(t.Context(), srcRepo.ID, db.ListOptions{})
	assert.NoError(t, err)
	assert.Empty(t, mirrors)
}

func testMirrorPushWikiDefaultBranchMismatch(t *testing.T, u *url.URL) {
	_ = db.TruncateBeans(t.Context(), &repo_model.PushMirror{})
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	srcRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})

	mirrorRepo, err := repo_service.CreateRepositoryDirectly(t.Context(), user, user, repo_service.CreateRepoOptions{
		Name:          "test-push-mirror-wiki",
		DefaultBranch: "develop",
		AutoInit:      true,
		Readme:        "Default",
	}, true)
	require.NoError(t, err)

	wikiBranch, err := git.GetDefaultBranch(t.Context(), srcRepo.WikiStorageRepo())
	require.NoError(t, err)
	require.NotEqual(t, mirrorRepo.DefaultBranch, wikiBranch)
	require.NoError(t, wiki_service.ChangeDefaultWikiBranch(t.Context(), mirrorRepo, wikiBranch))

	session := loginUser(t, user.Name)
	testAPICreateWikiPage(t, session, user.Name, mirrorRepo.Name, "Home", http.StatusCreated)
	wikiCommitID, err := git.GetBranchCommitID(t.Context(), mirrorRepo.WikiStorageRepo(), wikiBranch)
	require.NoError(t, err)
	require.NoError(t, git.CreateBranch(t.Context(), mirrorRepo.WikiStorageRepo(), mirrorRepo.DefaultBranch, wikiCommitID))

	pushMirrorURL := fmt.Sprintf("%s%s/%s", u.String(), url.PathEscape(user.Name), url.PathEscape(mirrorRepo.Name))
	testCreatePushMirror(t, session, user.Name, srcRepo.Name, pushMirrorURL, user.LowerName, userPassword, "0")

	mirrors, _, err := repo_model.GetPushMirrorsByRepoID(t.Context(), srcRepo.ID, db.ListOptions{})
	require.NoError(t, err)
	require.Len(t, mirrors, 1)

	require.True(t, mirror_service.SyncPushMirror(t.Context(), mirrors[0].ID))
	assert.False(t, git.IsBranchExist(t.Context(), mirrorRepo.WikiStorageRepo(), mirrorRepo.DefaultBranch))
	srcWikiCommitID, err := git.GetBranchCommitID(t.Context(), srcRepo.WikiStorageRepo(), wikiBranch)
	require.NoError(t, err)
	mirrorWikiCommitID, err := git.GetBranchCommitID(t.Context(), mirrorRepo.WikiStorageRepo(), wikiBranch)
	require.NoError(t, err)
	assert.Equal(t, srcWikiCommitID, mirrorWikiCommitID)
}

func testCreatePushMirror(t *testing.T, session *TestSession, owner, repo, address, username, password, interval string) {
	req := NewRequestWithValues(t, "POST", fmt.Sprintf("/%s/%s/settings", url.PathEscape(owner), url.PathEscape(repo)), map[string]string{
		"action":               "push-mirror-add",
		"push_mirror_address":  address,
		"push_mirror_username": username,
		"push_mirror_password": password,
		"push_mirror_interval": interval,
	})
	session.MakeRequest(t, req, http.StatusOK)

	flashMsg := session.GetCookieFlashMessage()
	assert.NotEmpty(t, flashMsg.SuccessMsg)
}

func doRemovePushMirror(t *testing.T, session *TestSession, owner, repo string, pushMirrorID int64) bool {
	req := NewRequestWithValues(t, "POST", fmt.Sprintf("/%s/%s/settings", url.PathEscape(owner), url.PathEscape(repo)), map[string]string{
		"action":         "push-mirror-remove",
		"push_mirror_id": strconv.FormatInt(pushMirrorID, 10),
	})
	resp := session.MakeRequest(t, req, NoExpectedStatus)
	flashMsg := session.GetCookieFlashMessage()
	return resp.Code == http.StatusOK && assert.NotEmpty(t, flashMsg.SuccessMsg)
}

func doUpdatePushMirror(t *testing.T, session *TestSession, owner, repo string, pushMirrorID int64, interval string) bool {
	req := NewRequestWithValues(t, "POST", fmt.Sprintf("/%s/%s/settings", owner, repo), map[string]string{
		"action":                 "push-mirror-update",
		"push_mirror_id":         strconv.FormatInt(pushMirrorID, 10),
		"push_mirror_interval":   interval,
		"push_mirror_defer_sync": "true",
	})
	resp := session.MakeRequest(t, req, NoExpectedStatus)
	return resp.Code == http.StatusOK
}

func testMirrorMakePrimary(t *testing.T, u *url.URL) {
	ctx := t.Context()
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	sourceRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	sourceURL := u.String() + "user2/repo1.git"
	sourceGit, err := git.OpenRepository(ctx, sourceRepo)
	require.NoError(t, err)
	defer sourceGit.Close()
	pullHead, err := sourceGit.GetRefCommitID(ctx, "refs/pull/2/head")
	require.NoError(t, err)
	cloneAddr, err := git.ParseRemoteAddr(sourceURL, user.LowerName, userPassword)
	require.NoError(t, err)

	mirrorRepo, err := repo_service.CreateRepositoryDirectly(ctx, user, user, repo_service.CreateRepoOptions{Name: "test-make-primary", IsMirror: true}, false)
	require.NoError(t, err)
	mirrorRepo, err = repo_service.MigrateRepositoryGitData(ctx, user, mirrorRepo, migration.MigrateOptions{RepoName: mirrorRepo.Name, Mirror: true, CloneAddr: cloneAddr}, nil)
	require.NoError(t, err)

	masterCommit := func(repo *repo_model.Repository) string {
		commitID, err := git.GetBranchCommitID(ctx, repo, "master")
		require.NoError(t, err)
		return commitID
	}
	_, err = createFile(user, sourceRepo, "pushed-after-the-last-sync.txt")
	require.NoError(t, err)
	require.NotEqual(t, masterCommit(sourceRepo), masterCommit(mirrorRepo))

	session := loginUser(t, user.Name)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/test-make-primary/settings", map[string]string{
		"action":    "make_primary",
		"repo_name": "user2/test-make-primary",
	}), http.StatusOK)

	mirrorRepo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: mirrorRepo.ID})
	assert.False(t, mirrorRepo.IsMirror)
	assert.True(t, mirrorRepo.UnitEnabled(ctx, unit.TypePullRequests), "a mirror has no pull requests, a primary repository needs them")
	unittest.AssertNotExistsBean(t, &repo_model.Mirror{RepoID: mirrorRepo.ID})
	assert.Equal(t, masterCommit(sourceRepo), masterCommit(mirrorRepo), "the switch pulls once more before it starts pushing")
	pushMirror := unittest.AssertExistsAndLoadBean(t, &repo_model.PushMirror{RepoID: mirrorRepo.ID})
	assert.Equal(t, sourceURL, pushMirror.RemoteAddress)
	assert.True(t, pushMirror.SyncOnCommit)

	// a pull request opened here after the cutover, which the old repository must not receive
	_, _, err = gitcmd.NewCommand("update-ref", "refs/pull/99/head", "master").WithRepo(mirrorRepo).RunStdString(ctx)
	require.NoError(t, err)
	_, err = createFile(user, mirrorRepo, "written-here.txt")
	require.NoError(t, err)
	// the commit queues a sync on its own, a second push would race it for the ref lock
	want := masterCommit(mirrorRepo)
	assert.Eventually(t, func() bool {
		pushed, err := git.GetBranchCommitID(ctx, sourceRepo, "master")
		return err == nil && pushed == want
	}, 10*time.Second, 50*time.Millisecond)
	afterPullHead, err := sourceGit.GetRefCommitID(ctx, "refs/pull/2/head")
	require.NoError(t, err)
	assert.Equal(t, pullHead, afterPullHead)
	_, err = sourceGit.GetRefCommitID(ctx, "refs/pull/99/head")
	assert.Error(t, err)
}

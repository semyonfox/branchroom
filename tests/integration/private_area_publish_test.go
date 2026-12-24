// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	branchroom_service "gitea.dev/services/branchroom"
	"gitea.dev/services/privatearea"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrivateAreaPublish(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		parent, area := newPrivateArea(t, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRolePublish})
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
		remote := u.JoinPath("user2/repo1.git")
		remote.User = url.UserPassword("user4", userPassword)
		clone := filepath.Join(t.TempDir(), "member")
		requireGit(t, filepath.Dir(clone), "clone", remote.String(), clone)
		requireGit(t, clone, "config", "user.name", "Someone Else")
		requireGit(t, clone, "config", "user.email", "else@example.com")
		requireGit(t, clone, "checkout", "-b", "private/hotfix")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "fix.txt"), []byte("fixed"), 0o600))
		requireGit(t, clone, "lfs", "install", "--local")
		requireGit(t, clone, "lfs", "track", "*.bin")
		large := []byte("a large private file")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "large.bin"), large, 0o600))
		pointer, err := lfs.GeneratePointer(bytes.NewReader(large))
		require.NoError(t, err)
		requireGit(t, clone, "add", ".")
		requireGit(t, clone, "commit", "-m", "secret reasoning")
		requireGit(t, clone, "push", "origin", "private/hotfix")
		master := func() string {
			return strings.Fields(requireGit(t, clone, "ls-remote", "origin", "refs/heads/master"))[0]
		}
		start := master()

		api := "/api/v1/repos/" + hidden.FullName()
		pull := postAPI[structs.PullRequest](t, "user4", api+"/pulls", structs.CreatePullRequestOption{Head: "private/hotfix", Base: "master", Title: "Fix the parser"}, http.StatusCreated)
		postAPI[any](t, "user4", fmt.Sprintf("%s/pulls/%d/merge", api, pull.Index), map[string]string{"Do": "merge"}, http.StatusConflict)
		postAPI[any](t, "user4", fmt.Sprintf("%s/pulls/%d/merge", api, pull.Index), map[string]any{"Do": "merge", "merge_when_checks_succeed": true}, http.StatusBadRequest)

		member := loginUser(t, "user4")
		page := fmt.Sprintf("%s/-/publish/%d", hidden.Link(), pull.Index)
		assert.Contains(t, member.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pulls/%d", hidden.Link(), pull.Index)), http.StatusOK).Body.String(), page)
		assert.Contains(t, member.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "Fix the parser")
		assert.NotContains(t, member.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pulls/%d", hidden.Link(), pull.Index)), http.StatusOK).Body.String(), "Ready to merge")
		loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
		post := func(link string, values map[string]string) string {
			resp := member.MakeRequest(t, NewRequestWithValues(t, "POST", link, values), http.StatusSeeOther)
			return member.MakeRequest(t, NewRequest(t, "GET", resp.Header().Get("Location")), http.StatusOK).Body.String()
		}
		prepare := func(message string) (string, string) {
			body := post(page, map[string]string{"message": message})
			publication, err := branchroom_model.GetLatestAreaPublication(t.Context(), area.ID, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).ID)
			if err != nil {
				return "", body
			}
			return publication.CandidateSHA, body
		}
		report := func(commitID, state string) {
			postAPI[structs.CommitStatus](t, "user4", api+"/statuses/"+commitID, structs.CreateStatusOption{State: commitstatus.CommitStatusState(state), Context: "unit"}, http.StatusCreated)
		}

		commitID, body := prepare("Merge private/hotfix")
		assert.Empty(t, commitID)
		assert.Contains(t, body, "only people in the private area know")
		hasPublicLFS := func() bool {
			_, err := git_model.GetLFSMetaObjectByOid(t.Context(), parent.ID, pointer.Oid)
			return err == nil
		}
		assert.False(t, hasPublicLFS())

		publication := fmt.Sprintf("%s/pulls/%d/publication", api, pull.Index)
		look := func(name string, status int) *structs.PrivatePublication {
			return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", publication).AddBasicAuth(name), status), &structs.PrivatePublication{})
		}
		look("user2", http.StatusNotFound)
		assert.Empty(t, look("user4", http.StatusOK).CommitID)
		prepared := postAPI[structs.PrivatePublication](t, "user4", publication, structs.PreparePrivatePublicationOption{Message: "Fix the parser"}, http.StatusCreated)
		assert.Equal(t, "no_tests", prepared.Blocker)
		commitID = prepared.CommitID
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "No tests ran")
		report(commitID, "failure")
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "Tests failed")
		report(commitID, "success")

		// the public branch moves on, so the tested commit is no longer what would land
		require.NoError(t, createOrReplaceFileInBranch(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), parent, "other.txt", "master", "other"))
		moved := master()
		require.NotEqual(t, start, moved)
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "has moved on")
		stale := commitID
		commitID, _ = prepare("Fix the parser")
		require.NotEqual(t, stale, commitID)
		report(commitID, "success")
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": stale}), "newer commit")

		// publishing counts as a merge: the rule asks for the same, and approvals given in private count
		rule := &git_model.ProtectedBranch{RepoID: parent.ID, RuleName: "master", CanPush: true, RequiredApprovals: 1, BlockOnRejectedReviews: true, ProtectedFilePatterns: "fix.txt"}
		updateRule := func() {
			require.NoError(t, git_model.UpdateProtectBranch(t.Context(), parent, rule, git_model.WhitelistOptions{}))
		}
		updateRule()
		assert.Equal(t, []string{"protected_files", "approvals"}, look("user4", http.StatusOK).Needs)
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "changes a protected file")
		rule.ProtectedFilePatterns, rule.CanPush, rule.RequireMergeQueue = "", false, true
		updateRule()
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "More approvals")
		assert.Equal(t, moved, master())
		setTitle := func(title string) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s/pulls/%d", api, pull.Index), structs.EditPullRequestOption{Title: title}).AddBasicAuth("user4"), http.StatusCreated)
		}
		setTitle("WIP: Fix the parser")
		assert.Equal(t, []string{"draft", "approvals"}, look("user4", http.StatusOK).Needs)
		setTitle("Fix the parser")

		// a commit made for one default branch must not go out under the rules of the next
		setDefault := func(branch string) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1", structs.EditRepoOption{DefaultBranch: &branch}).AddBasicAuth("user2"), http.StatusOK)
		}
		postAPI[any](t, "user2", "/api/v1/repos/user2/repo1/branches", structs.CreateBranchRepoOption{BranchName: "next", OldRefName: "master"}, http.StatusCreated)
		setDefault("next")
		assert.Equal(t, "target_moved", look("user4", http.StatusOK).Blocker)
		setDefault("master")
		assert.Empty(t, look("user4", http.StatusOK).Blocker)

		// a claim that a crash left behind is no pass
		claimed, err := branchroom_model.GetLatestAreaPublication(t.Context(), area.ID, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).ID)
		require.NoError(t, err)
		require.NoError(t, branchroom_model.SetAreaPublisher(t.Context(), claimed, 4))
		inFlight, err := branchroom_service.PublicationInFlight(t.Context(), parent.ID, 4, "master", commitID)
		require.NoError(t, err)
		assert.Nil(t, inFlight)

		_, err = gitIn(t, clone, "push", "origin", "private/hotfix:refs/heads/oops")
		require.Error(t, err)

		reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), parent, reviewer, perm.AccessModeWrite))
		require.NoError(t, privatearea.SetPerson(t.Context(), parent, area, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), reviewer, branchroom_model.AreaRoleRead, 0))
		// what a review counts for depends on the person's access to the public repository, not on their role in the area
		postAPI[any](t, "user5", fmt.Sprintf("%s/pulls/%d/reviews", api, pull.Index), structs.CreatePullReviewOptions{Event: "REQUEST_CHANGES", Body: "one more thing"}, http.StatusOK)
		assert.Equal(t, []string{"approvals", "changes_requested"}, look("user4", http.StatusOK).Needs)
		postAPI[any](t, "user5", fmt.Sprintf("%s/pulls/%d/reviews", api, pull.Index), structs.CreatePullReviewOptions{Event: "APPROVED"}, http.StatusOK)
		assert.Empty(t, look("user4", http.StatusOK).Needs)
		assert.False(t, hasPublicLFS(), "a refused commit must not leave its files in the public repository")

		archive := func(archived bool) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1", structs.EditRepoOption{Archived: &archived}).AddBasicAuth("user2"), http.StatusOK)
		}
		archive(true)
		postAPI[any](t, "user4", api+"/branches", structs.CreateBranchRepoOption{BranchName: "private/later"}, http.StatusLocked)
		assert.Contains(t, member.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "The public repository is archived")
		post(page+"/publish", map[string]string{"commit_id": commitID})
		assert.Equal(t, moved, master())
		assert.Zero(t, unittest.AssertExistsAndLoadBean(t, &branchroom_model.AreaPublication{ID: claimed.ID}).PublisherID, "the next publication clears the claim, or it would count while that one runs")
		archive(false)
		assert.NotNil(t, postAPI[structs.PrivatePublication](t, "user4", publication+"/publish", structs.PublishPrivatePublicationOption{CommitID: commitID}, http.StatusOK).Published)
		assert.Equal(t, commitID, master(), "the exact tested commit lands")
		requireGit(t, clone, "fetch", "origin")
		author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		assert.Equal(t, author.GitName()+"|Fix the parser", strings.TrimSpace(requireGit(t, clone, "log", "-1", "--format=%an|%B", "origin/master")))
		assert.Equal(t, moved, strings.TrimSpace(requireGit(t, clone, "rev-parse", "origin/master^@")))
		_, err = gitIn(t, clone, "cat-file", "-e", commitID+":fix.txt")
		require.NoError(t, err)
		assert.True(t, hasPublicLFS())
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).HasMerged)

		// what landed is ordinary public work now, the commits behind it are not
		requireGit(t, clone, "push", "origin", "origin/master:refs/heads/followup")
		_, err = gitIn(t, clone, "push", "origin", "private/hotfix:refs/heads/oops")
		require.Error(t, err)
	})
}

func TestPrivateAreaTeamRules(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()
		parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		member := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, createOrReplaceFileInBranch(owner, parent, "CODEOWNERS", "master", "*.md @org3/team1\n"))
		area, err := privatearea.Create(t.Context(), parent, owner, privatearea.CreateOptions{Name: "embargo", People: []*user_model.User{member}, Role: branchroom_model.AreaRolePublish})
		require.NoError(t, err)
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
		api := "/api/v1/repos/" + hidden.FullName()
		postAPI[any](t, "user4", api+"/contents/owned.md", structs.CreateFileOptions{FileOptions: structs.FileOptions{BranchName: "master", NewBranchName: "private/fix"}, ContentBase64: base64.StdEncoding.EncodeToString([]byte("fixed"))}, http.StatusCreated)
		pull := postAPI[structs.PullRequest](t, "user4", api+"/pulls", structs.CreatePullRequestOption{Head: "private/fix", Base: "master", Title: "Fix it"}, http.StatusCreated)

		rule := &git_model.ProtectedBranch{RepoID: parent.ID, RuleName: "master", BlockOnCodeownerReviews: true}
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), parent, rule, git_model.WhitelistOptions{}))
		require.NoError(t, git_model.ReplacePathReviewerRules(t.Context(), rule, []*git_model.BranchroomPathReviewer{{Pattern: "*.md", TeamID: 2, RequiredApprovals: 1}}))
		needs := func() []string {
			resp := MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pulls/%d/publication", api, pull.Index)).AddBasicAuth("user4"), http.StatusOK)
			return DecodeJSON(t, resp, &structs.PrivatePublication{}).Needs
		}
		assert.Equal(t, []string{"code_owners", "path_reviews"}, needs())
		require.NoError(t, privatearea.SetPerson(t.Context(), parent, area, member, owner, branchroom_model.AreaRoleRead, 0))
		postAPI[any](t, "user2", fmt.Sprintf("%s/pulls/%d/reviews", api, pull.Index), structs.CreatePullReviewOptions{Event: "APPROVED"}, http.StatusOK)
		assert.Empty(t, needs())
	})
}

func TestPrivateAreaLFS(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		parent, area := newPrivateArea(t, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRoleWrite})
		remote := u.JoinPath("user2/repo1.git")
		remote.User = url.UserPassword("user4", userPassword)
		dir := t.TempDir()
		clone := filepath.Join(dir, "member")
		requireGit(t, dir, "clone", remote.String(), clone)
		requireGit(t, clone, "config", "user.name", "Member")
		requireGit(t, clone, "config", "user.email", "member@example.com")
		requireGit(t, clone, "lfs", "install", "--local")
		requireGit(t, clone, "lfs", "track", "*.bin")
		commitFile := func(branch, content string) string {
			requireGit(t, clone, "checkout", "-b", branch)
			require.NoError(t, os.WriteFile(filepath.Join(clone, "large.bin"), []byte(content), 0o600))
			requireGit(t, clone, "add", ".")
			requireGit(t, clone, "commit", "-m", "large")
			pointer, err := lfs.GeneratePointer(strings.NewReader(content))
			require.NoError(t, err)
			return pointer.Oid
		}
		has := func(repoID int64, oid string) bool {
			_, err := git_model.GetLFSMetaObjectByOid(t.Context(), repoID, oid)
			return err == nil
		}
		oid := commitFile("private/large", "private bytes")
		requireGit(t, clone, "push", "origin", "private/large")
		assert.True(t, has(area.HiddenRepoID, oid))
		assert.False(t, has(parent.ID, oid))

		second := filepath.Join(dir, "second")
		requireGit(t, dir, "init", second)
		requireGit(t, second, "config", "http.extraHeader", "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("user4:"+userPassword)))
		requireGit(t, second, "config", "lfs."+u.String()+".access", "basic")
		requireGit(t, second, "lfs", "install", "--local")
		requireGit(t, second, "remote", "add", "origin", remote.String())
		requireGit(t, second, "fetch", "origin")
		requireGit(t, second, "checkout", "private/large")
		content, err := os.ReadFile(filepath.Join(second, "large.bin"))
		require.NoError(t, err)
		assert.Equal(t, "private bytes", string(content))

		_, err = gitIn(t, clone, "push", "origin", "private/large:refs/heads/oops")
		require.Error(t, err)
		assert.False(t, has(parent.ID, oid))

		withKeyFile(t, "private-lfs", func(keyFile string) {
			t.Run("AddKey", doAPICreateUserKey(NewAPITestContext(t, "user4", "repo1", auth_model.AccessTokenScopeWriteUser), "private-lfs", keyFile))
			ssh := createSSHUrl("user2/repo1.git", u).String()
			// the SSH command is a process of its own and reads the setting from the file
			allowPureSSH := func(value string) {
				cfg, err := setting.CfgProvider.PrepareSaving()
				require.NoError(t, err)
				cfg.Section("server").Key("LFS_ALLOW_PURE_SSH").SetValue(value)
				require.NoError(t, cfg.Save())
			}
			allowPureSSH("true")
			defer allowPureSSH("false")
			for _, transfer := range []string{"never", "always"} {
				requireGit(t, clone, "config", "lfs.sshtransfer", transfer)
				overSSH := commitFile("private/ssh-"+transfer, "private bytes over ssh "+transfer)
				requireGit(t, clone, "push", ssh, "private/ssh-"+transfer)
				assert.True(t, has(area.HiddenRepoID, overSSH), transfer)
				assert.False(t, has(parent.ID, overSSH), transfer)
			}
		})

		batch := func(name, operation, ref string) *httptest.ResponseRecorder {
			request := lfs.BatchRequest{Operation: operation, Objects: []lfs.Pointer{{Oid: oid, Size: int64(len("private bytes"))}}}
			if ref != "" {
				request.Ref = &lfs.Reference{Name: ref}
			}
			return MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1.git/info/lfs/objects/batch", request).
				SetHeader("Accept", lfs.AcceptHeader).SetHeader("Content-Type", lfs.MediaType).AddBasicAuth(name), NoExpectedStatus)
		}
		assert.Equal(t, http.StatusUnprocessableEntity, batch("user4", "upload", "").Code)
		taken := batch("user2", "upload", "refs/heads/private/large")
		assert.Equal(t, http.StatusUnprocessableEntity, taken.Code)
		assert.Equal(t, batch("user2", "upload", "refs/heads/private/free").Body.String(), taken.Body.String())
		assert.NotContains(t, batch("user2", "download", "refs/heads/private/large").Body.String(), "actions")
		assert.Contains(t, batch("user4", "download", "").Body.String(), "actions")
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1.git/info/lfs/locks", map[string]any{"path": "secret.bin", "ref": map[string]string{"name": "refs/heads/private/large"}}).
			SetHeader("Accept", lfs.AcceptHeader).SetHeader("Content-Type", lfs.MediaType).AddBasicAuth("user4"), http.StatusUnprocessableEntity)
	})
}

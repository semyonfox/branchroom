// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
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
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/privatearea"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

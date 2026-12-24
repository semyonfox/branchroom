// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	activities_model "gitea.dev/models/activities"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	webhook_model "gitea.dev/models/webhook"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/mailer"
	"gitea.dev/services/mailer/sender"
	"gitea.dev/services/privatearea"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// newPrivateArea makes user4 the only person in a private area of the public user2/repo1. user2 owns the repository and isn't in it.
func newPrivateArea(t *testing.T, opts privatearea.CreateOptions) (*repo_model.Repository, *branchroom_model.Area) {
	t.Helper()
	t.Cleanup(test.MockVariableValue(&setting.Branchroom.PrivateAreas, true))
	parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	member := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), parent, member, perm.AccessModeWrite))
	opts.People = []*user_model.User{member}
	area, err := privatearea.Create(t.Context(), parent, owner, opts)
	require.NoError(t, err)
	return parent, area
}

func gitIn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	stdout, stderr, err := gitcmd.NewCommand().AddArguments(gitcmd.ToTrustedCmdArgs(args)...).WithDir(dir).RunStdString(t.Context())
	if err != nil {
		return stdout + stderr, err
	}
	return stdout + stderr, nil
}

func requireGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitIn(t, dir, args...)
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return out
}

func postAPI[T any](t *testing.T, name, link string, body any, status int) *T {
	t.Helper()
	resp := MakeRequest(t, NewRequestWithJSON(t, "POST", link, body).AddBasicAuth(name), status)
	if status >= http.StatusBadRequest {
		return nil
	}
	return DecodeJSON(t, resp, new(T))
}

func TestPrivateAreaGit(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		as := func(name string) string {
			signed := *u.JoinPath("user2/repo1.git")
			signed.User = url.UserPassword(name, userPassword)
			return signed.String()
		}
		// everything Git asks for, as people who aren't in the area
		outsiderAnswers := func() (answers []string) {
			for _, name := range []string{"", "user5", "user2"} {
				for _, service := range []string{"git-upload-pack", "git-receive-pack"} {
					for _, protocol := range []string{"", "version=2"} {
						req := NewRequest(t, "GET", "/user2/repo1.git/info/refs?service="+service).SetHeader("Git-Protocol", protocol)
						if name != "" {
							req.AddBasicAuth(name)
						}
						resp := MakeRequest(t, req, NoExpectedStatus)
						resp.Header().Del("Set-Cookie")
						resp.Header().Del("Date")
						answers = append(answers, name+service+protocol, resp.Result().Status, resp.Body.String())
						for _, header := range []string{"Cache-Control", "Content-Type", "Expires", "Pragma", "Vary", "Content-Length"} {
							answers = append(answers, header+resp.Header().Get(header))
						}
					}
				}
			}
			return answers
		}
		before := outsiderAnswers()
		parent, area := newPrivateArea(t, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRoleWrite})
		assert.Equal(t, before, outsiderAnswers())

		dir := t.TempDir()
		clone := filepath.Join(dir, "member")
		requireGit(t, dir, "clone", as("user4"), clone)
		requireGit(t, clone, "config", "user.name", "Member")
		requireGit(t, clone, "config", "user.email", "member@example.com")
		commit := func(file string) string {
			require.NoError(t, os.WriteFile(filepath.Join(clone, file), []byte(file), 0o600))
			requireGit(t, clone, "add", ".")
			requireGit(t, clone, "commit", "-m", file)
			return strings.TrimSpace(requireGit(t, clone, "rev-parse", "HEAD"))
		}

		requireGit(t, clone, "checkout", "-b", "private/fix")
		secret := commit("marker.txt")
		out := requireGit(t, clone, "push", "origin", "private/fix")
		assert.Contains(t, out, "[new branch]")
		assert.Equal(t, before, outsiderAnswers(), "a private branch must not change one byte for anyone else")

		// a named person reads it when Git sends who they are, which it does by itself only when asked to
		authorization := "http.extraHeader=" + "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("user4:"+userPassword))
		public := u.JoinPath("user2/repo1.git").String()
		assert.Contains(t, requireGit(t, dir, "-c", authorization, "ls-remote", public), "refs/heads/private/fix")
		assert.NotContains(t, requireGit(t, dir, "ls-remote", public), "private")
		if git.DefaultFeatures().CheckVersionAtLeast("2.46") {
			assert.Contains(t, requireGit(t, dir, "-c", "http.proactiveAuth=basic", "ls-remote", as("user4")), "refs/heads/private/fix")
		}
		requireGit(t, dir, "-c", authorization, "clone", "--branch", "private/fix", public, "second")
		assert.FileExists(t, filepath.Join(dir, "second", "marker.txt"))
		assert.NotContains(t, requireGit(t, clone, "ls-remote", public), "cearta", "internal refs stay internal")

		t.Run("PublicPushFromSomeoneWhoSeesPrivateBranches", func(t *testing.T) {
			requireGit(t, clone, "checkout", "-b", "ordinary", "origin/master")
			ordinary := commit("ordinary.txt")
			requireGit(t, clone, "push", "origin", "ordinary")
			assert.Contains(t, requireGit(t, dir, "ls-remote", public), ordinary)
			_, err := gitIn(t, clone, "push", "origin", "private/fix:refs/heads/oops")
			require.Error(t, err, "private commits must not reach a public branch")
			out, err := gitIn(t, clone, "push", "origin", "private/fix:refs/heads/private/again", "ordinary:refs/heads/ordinary2")
			require.Error(t, err)
			assert.Contains(t, out, "push private and public branches separately")
			_, err = gitIn(t, clone, "push", "origin", "private/fix:refs/tags/oops")
			require.Error(t, err)
			assert.NotContains(t, requireGit(t, dir, "ls-remote", public), "oops")
		})
		t.Run("ObjectsStayOut", func(t *testing.T) {
			_, _, err := gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments(secret).WithRepo(parent).RunStdString(t.Context())
			require.Error(t, err)
			requireGit(t, dir, "init", "thief")
			_, fetchErr := gitIn(t, filepath.Join(dir, "thief"), "fetch", public, secret)
			require.Error(t, fetchErr)
		})
		t.Run("OutsiderPush", func(t *testing.T) {
			requireGit(t, clone, "checkout", "-b", "guess", "origin/master")
			commit("guess.txt")
			_, err := gitIn(t, clone, "push", as("user5"), "guess:refs/heads/private/guess")
			require.Error(t, err)
			out, err := gitIn(t, clone, "push", as("user2"), "guess:refs/heads/private/fix")
			require.Error(t, err)
			assert.Contains(t, out, "kept for private branches")
			free, err := gitIn(t, clone, "push", as("user2"), "guess:refs/heads/private/free")
			require.Error(t, err)
			assert.Equal(t, strings.ReplaceAll(out, "private/fix", "private/free"), free, "a taken name must look like a free one")
		})
		t.Run("ForcePushAndDelete", func(t *testing.T) {
			requireGit(t, clone, "checkout", "private/fix")
			requireGit(t, clone, "commit", "--amend", "-m", "amended")
			requireGit(t, clone, "push", "--force", "origin", "private/fix")
			requireGit(t, clone, "push", "origin", "private/fix:private/gone")
			requireGit(t, clone, "push", "origin", ":private/gone")
			assert.NotContains(t, requireGit(t, dir, "-c", authorization, "ls-remote", public), "gone")
		})
		t.Run("SSH", func(t *testing.T) {
			ctx := NewAPITestContext(t, "user4", "repo1", auth_model.AccessTokenScopeWriteUser)
			withKeyFile(t, "private-area", func(keyFile string) {
				t.Run("AddKey", doAPICreateUserKey(ctx, "private-area", keyFile))
				remote := createSSHUrl("user2/repo1.git", u).String()
				assert.Contains(t, requireGit(t, clone, "ls-remote", remote), "refs/heads/private/fix")
				requireGit(t, clone, "checkout", "private/fix")
				commit("over-ssh.txt")
				requireGit(t, clone, "push", remote, "private/fix")
				requireGit(t, clone, "push", remote, "private/fix:private/ssh")
				requireGit(t, clone, "push", remote, ":private/ssh")
				_, err := gitIn(t, clone, "push", remote, "private/fix:refs/heads/oops")
				require.Error(t, err)
				requireGit(t, clone, "checkout", "ordinary")
				commit("ordinary-ssh.txt")
				requireGit(t, clone, "push", remote, "ordinary")
			})
		})
		t.Run("Removed", func(t *testing.T) {
			admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
			reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			require.NoError(t, privatearea.SetPerson(t.Context(), parent, area, admin, reader, branchroom_model.AreaRoleRead, 0))
			require.NoError(t, privatearea.RemovePerson(t.Context(), area, admin, 4))
			assert.NotContains(t, requireGit(t, dir, "-c", authorization, "ls-remote", public), "private")
			out, err := gitIn(t, clone, "push", "--force", as("user2"), "guess:refs/heads/private/fix")
			require.Error(t, err)
			assert.Contains(t, out, "not push to it")
		})
		MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK)
	})
}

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
		unittest.AssertNotExistsBean(t, &git_model.LFSMetaObject{RepositoryID: parent.ID, Pointer: lfs.Pointer{Oid: pointer.Oid}})

		commitID, _ = prepare("Fix the parser")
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

		rule := &git_model.ProtectedBranch{RepoID: parent.ID, RuleName: "master"}
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), parent, rule, git_model.WhitelistOptions{}))
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "refused the commit")
		assert.Equal(t, moved, master())
		_, err = gitIn(t, clone, "push", "origin", "private/hotfix:refs/heads/oops")
		require.Error(t, err)

		rule.CanPush = true
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), parent, rule, git_model.WhitelistOptions{}))
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "Published.")
		assert.Equal(t, commitID, master(), "the exact tested commit lands")
		requireGit(t, clone, "fetch", "origin")
		author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		assert.Equal(t, author.GitName()+"|Fix the parser", strings.TrimSpace(requireGit(t, clone, "log", "-1", "--format=%an|%B", "origin/master")))
		assert.Equal(t, moved, strings.TrimSpace(requireGit(t, clone, "rev-parse", "origin/master^@")))
		_, err = gitIn(t, clone, "cat-file", "-e", commitID+":fix.txt")
		require.NoError(t, err)
		unittest.AssertExistsAndLoadBean(t, &git_model.LFSMetaObject{RepositoryID: parent.ID, Pointer: lfs.Pointer{Oid: pointer.Oid}})
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).HasMerged)

		// what landed is ordinary public work now, the commits behind it are not
		requireGit(t, clone, "push", "origin", "origin/master:refs/heads/followup")
		_, err = gitIn(t, clone, "push", "origin", "private/hotfix:refs/heads/oops")
		require.Error(t, err)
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

// the command line client is a separate program, so this runs it as one
func TestPrivateAreaClient(t *testing.T) {
	if !git.DefaultFeatures().CheckVersionAtLeast("2.46") {
		t.Skip("git can't send a password before it is asked for one")
	}
	client := filepath.Join(t.TempDir(), "cearta")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", client, "./cli")
	build.Dir = setting.GetGiteaTestSourceRoot()
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))

	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		_, branches := newPrivateArea(t, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRoleWrite})
		_, folder := newPrivateArea(t, privatearea.CreateOptions{Name: "notes", FolderPath: "internal/notes", Role: branchroom_model.AreaRoleWrite})
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: folder.HiddenRepoID})
		member := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, createOrReplaceFileInBranch(member, hidden, "plan.txt", hidden.DefaultBranch, "the plan"))

		dir := t.TempDir()
		as := func(name, workDir string, args ...string) (string, error) {
			token := getUserToken(t, name, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeReadUser)
			cmd := exec.CommandContext(t.Context(), client, args...)
			cmd.Dir = workDir
			cmd.Env = append(os.Environ(), "HOME="+dir, "CEARTA_CONFIG_DIR="+filepath.Join(dir, "config"), "CEARTA_HOST="+u.String(), "CEARTA_TOKEN="+token, "GIT_TERMINAL_PROMPT=0")
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		out, err := as("user4", dir, "clone", "user2/repo1")
		require.NoError(t, err, out)
		clone := filepath.Join(dir, "repo1")
		content, err := os.ReadFile(filepath.Join(clone, "internal", "notes", "plan.txt"))
		require.NoError(t, err)
		assert.Equal(t, "the plan", string(content))
		assert.Empty(t, requireGit(t, clone, "status", "--porcelain"), "the private folder must not be offered to the public repository")

		requireGit(t, clone, "config", "user.name", "Member")
		requireGit(t, clone, "config", "user.email", "member@example.com")
		requireGit(t, clone, "checkout", "-b", "private/cli")
		requireGit(t, clone, "commit", "--allow-empty", "-m", "from the client")
		remote := u.JoinPath("user2/repo1.git")
		remote.User = url.UserPassword("user4", userPassword)
		requireGit(t, clone, "push", remote.String(), "private/cli")
		out, err = as("user4", clone, "pr", "create", "--title", "Private change")
		require.NoError(t, err, out)
		unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: branches.HiddenRepoID, HeadBranch: "private/cli"})

		out, err = as("user2", dir, "clone", "user2/repo1", "owner")
		require.NoError(t, err, out)
		assert.NoDirExists(t, filepath.Join(dir, "owner", "internal"))
		assert.NotContains(t, requireGit(t, filepath.Join(dir, "owner"), "branch", "--all"), "private")
	})
}

// one marker in everything private, looked for in everything people outside can open
func TestPrivateAreaLeaks(t *testing.T) {
	const marker = "zqxmarker"
	var mails []*sender.Message
	defer test.MockVariableValue(&mailer.SendAsync, func(messages ...*sender.Message) { mails = append(mails, messages...) })()
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		t.Cleanup(test.MockVariableValue(&setting.Branchroom.PrivateAreas, true))
		postAPI[structs.Repository](t, "user2", "/api/v1/orgs/org3/repos", structs.CreateRepoOption{Name: "open", AutoInit: true, DefaultBranch: "main"}, http.StatusCreated)
		parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "org3", Name: "open"})
		user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
		admin, orgOwner, member, unnamed, removed := user(1), user(2), user(4), user(8), user(10)
		for _, person := range []*user_model.User{member, unnamed, removed} {
			require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), parent, person, perm.AccessModeWrite))
		}
		everything := &webhook_module.HookEvent{SendEverything: true}
		for _, hook := range []*webhook_model.Webhook{{IsSystemWebhook: true}, {OwnerID: parent.OwnerID}, {RepoID: parent.ID}} {
			hook.URL, hook.ContentType, hook.IsActive, hook.HookEvent, hook.Type = "http://127.0.0.1:1/", webhook_model.ContentTypeJSON, true, everything, webhook_module.GITEA
			require.NoError(t, hook.UpdateEvent())
			require.NoError(t, webhook_model.CreateWebhook(t.Context(), hook))
		}
		publicIssue := postAPI[structs.Issue](t, "user2", "/api/v1/repos/org3/open/issues", structs.CreateIssueOption{Title: "public"}, http.StatusCreated)
		pages := []string{
			"/", "/org3", "/org3/open", "/org3/open/branches", "/org3/open/branches/list", "/org3/open/issues", "/org3/open/issues?q=overflow", "/org3/open/pulls", "/org3/open/pulls?state=all", "/org3/open/issues.md", "/org3/open/pulls.md",
			"/org3/open/issues/1", "/org3/open/issues/2", "/org3/open/pulls/2", "/org3/open/activity", "/org3/open/activity/contributors/data", "/org3/open/actions", "/org3/open/projects", "/org3/open/releases", "/org3/open/tags", "/org3/open/forks",
			"/org3/open/graph", "/org3/open/commits/branch/main", "/org3/open/search?q=overflow", "/org3/open/find/branch/main", "/org3/open/issues/search?q=overflow", "/org3/open/issues/suggestions?q=overflow", "/org3/open/compare/main...private/zqx",
			"/org3/open.rss", "/org3/open.atom", "/org3.rss", "/-/ownername.rss/user4", "/user4", "/user4?tab=activity", "/user4.rss", "/user10?tab=activity", "/-/ownername.atom/cearta-private",
			"/explore/repos?q=c", "/explore/repos?sort=newest", "/explore/users?q=cearta", "/explore/organizations?q=cearta", "/explore/code?q=overflow", "/issues", "/issues?type=all_open&q=overflow", "/pulls", "/pulls?type=all", "/issues/search?q=overflow",
			"/org/org3/issues", "/org/org3/pulls", "/org/org3/dashboard", "/org3/-/projects", "/org3/-/code?q=overflow", "/notifications", "/notifications?q=read", "/notifications/subscriptions", "/notifications/watching", "/inbox", "/repo/search?q=c&limit=50",
			"/user4/-/heatmap", "/user/settings/repos", "/org3/open/settings", "/org3/open/settings/branches", "/org3/open/settings/collaboration", "/org3/open/settings/lfs", "/org3/open/settings/actions/runners", "/org3/open/settings/actions/general", "/org3/open/-/private", "/org3/open/-/reports", "/org/org3/settings/actions/runners",
			"/org3/open/-/job_queue", "/org3/open/actions/job_queue", "/sitemap.xml", "/explore/repos/sitemap-1.xml", "/explore/users/sitemap-1.xml", "/org3/open/sitemap.xml",
			"/api/v1/repos/search?limit=50", "/api/v1/repos/issues/search?state=all&limit=50", "/api/v1/repos/issues/search?q=overflow", "/api/v1/repos/org3/open", "/api/v1/repos/org3/open/branches", "/api/v1/repos/org3/open/git/refs", "/api/v1/repos/org3/open/issues?state=all", "/api/v1/repos/org3/open/issues/1/timeline",
			"/api/v1/repos/org3/open/pulls?state=all", "/api/v1/repos/org3/open/actions/runs", "/api/v1/repos/org3/open/actions/tasks", "/api/v1/repos/org3/open/actions/artifacts", "/api/v1/repos/org3/open/activities/feeds", "/api/v1/repos/org3/open/private-areas", "/api/v1/repos/org3/open/notifications?all=true", "/api/v1/repos/org3/open/contributors",
			"/api/v1/orgs/org3/repos", "/api/v1/orgs/org3/activities/feeds", "/api/v1/orgs/org3/actions/runs", "/api/v1/orgs/org3/actions/runners", "/api/v1/notifications?all=true", "/api/v1/notifications/new", "/api/v1/user/repos", "/api/v1/user/inbox", "/api/v1/user/subscriptions", "/api/v1/user/issues", "/api/v1/users/search?q=cearta",
			"/api/v1/users/cearta-private", "/api/v1/users/cearta-private/repos", "/api/v1/users/user4/activities/feeds", "/api/v1/users/user4/heatmap", "/api/v1/users/user4/repos", "/api/v1/users/user4/subscriptions", "/api/v1/search/code?q=overflow", "/api/v1/topics/search?q=z",
		}
		type actor struct {
			name string
			user *user_model.User
		}
		outsiders := []actor{{"Anonymous", nil}, {"Stranger", user(5)}, {"UnnamedMember", unnamed}, {"OrganisationOwner", orgOwner}, {"Removed", removed}}
		sessions := map[string]*TestSession{"Member": loginUser(t, member.Name)}
		for _, a := range outsiders {
			if sessions[a.name] = emptyTestSession(t); a.user != nil {
				sessions[a.name] = loginUser(t, a.user.Name)
			}
		}
		open := func(name string, person *user_model.User, link string) (int, string) {
			req := NewRequest(t, "GET", link)
			if strings.HasPrefix(link, "/api/") {
				if person != nil {
					req.AddBasicAuth(person.Name)
				}
				resp := MakeRequest(t, req, NoExpectedStatus)
				return resp.Code, resp.Body.String()
			}
			resp := sessions[name].MakeRequest(t, req, NoExpectedStatus)
			return resp.Code, resp.Body.String()
		}

		area, err := privatearea.Create(t.Context(), parent, orgOwner, privatearea.CreateOptions{Name: marker, Role: branchroom_model.AreaRoleWrite, People: []*user_model.User{member, removed}})
		require.NoError(t, err)
		folder, err := privatearea.Create(t.Context(), parent, orgOwner, privatearea.CreateOptions{Name: marker + "folder", FolderPath: "docs/" + marker, Role: branchroom_model.AreaRoleWrite, People: []*user_model.User{member, removed}})
		require.NoError(t, err)
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
		hiddenFolder := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: folder.HiddenRepoID})

		// a runner anyone in the organisation controls must never be handed the private job
		orgToken, err := actions_model.NewRunnerToken(t.Context(), parent.OwnerID, 0)
		require.NoError(t, err)
		holderToken, err := actions_model.NewRunnerToken(t.Context(), hidden.OwnerID, 0)
		require.NoError(t, err)
		orgRunner, privateRunner := newMockRunner(), newMockRunner()
		orgRunner.doRegister(t, "org-runner", orgToken.Token, []string{"private-label"}, false)
		privateRunner.doRegister(t, marker+"-runner", holderToken.Token, []string{"private-label"}, false)

		remote := u.JoinPath("org3/open.git")
		remote.User = url.UserPassword(member.Name, userPassword)
		clone := filepath.Join(t.TempDir(), "member")
		requireGit(t, filepath.Dir(clone), "clone", remote.String(), clone)
		requireGit(t, clone, "config", "user.name", "Member")
		requireGit(t, clone, "config", "user.email", member.Email)
		requireGit(t, clone, "checkout", "-b", "private/"+marker)
		workflow := filepath.Join(clone, ".gitea", "workflows", marker+".yml")
		require.NoError(t, os.MkdirAll(filepath.Dir(workflow), 0o755))
		require.NoError(t, os.WriteFile(workflow, []byte("name: "+marker+"\non: push\njobs:\n  "+marker+":\n    runs-on: private-label\n    steps:\n      - run: echo "+marker+"\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(clone, marker+".txt"), []byte(marker+" overflow"), 0o600))
		requireGit(t, clone, "add", ".")
		requireGit(t, clone, "commit", "-m", marker+" overflow, closes org3/open#1")
		requireGit(t, clone, "push", "origin", "private/"+marker)
		secret := strings.TrimSpace(requireGit(t, clone, "rev-parse", "HEAD"))
		orgRunner.fetchNoTask(t)
		task := privateRunner.fetchTask(t)
		privateRunner.execTask(t, task, &mockTaskOutcome{result: runnerv1.Result_RESULT_FAILURE, logRows: []*runnerv1.LogRow{{Time: timestamppb.Now(), Content: marker}}})
		job := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RepoID: hidden.ID})

		api := "/api/v1/repos/" + hidden.FullName()
		body := marker + " overflow @user2 @user5 @user8 @user10 @org3/owners, see org3/open#1 and closes org3/open#1"
		issue := postAPI[structs.Issue](t, member.Name, api+"/issues", structs.CreateIssueOption{Title: marker, Body: body, Assignees: []string{removed.Name}}, http.StatusCreated)
		postAPI[structs.Comment](t, removed.Name, fmt.Sprintf("%s/issues/%d/comments", api, issue.Index), structs.CreateIssueCommentOption{Body: body}, http.StatusCreated)
		pull := postAPI[structs.PullRequest](t, member.Name, api+"/pulls", structs.CreatePullRequestOption{Head: "private/" + marker, Base: "main", Title: marker, Body: body}, http.StatusCreated)
		postAPI[structs.CommitStatus](t, member.Name, api+"/statuses/"+secret, structs.CreateStatusOption{State: commitstatus.CommitStatusSuccess, Context: marker, Description: marker}, http.StatusCreated)
		postAPI[structs.Issue](t, member.Name, "/api/v1/repos/"+hiddenFolder.FullName()+"/issues", structs.CreateIssueOption{Title: marker, Body: body}, http.StatusCreated)
		upload := new(bytes.Buffer)
		form := multipart.NewWriter(upload)
		part, err := form.CreateFormFile("attachment", marker+".txt")
		require.NoError(t, err)
		_, _ = part.Write([]byte(marker))
		contentType := form.FormDataContentType()
		require.NoError(t, form.Close())
		attachment := DecodeJSON(t, MakeRequest(t, NewRequestWithBody(t, "POST", fmt.Sprintf("%s/issues/%d/assets", api, issue.Index), upload).
			SetHeader("Content-Type", contentType).AddBasicAuth(member.Name), http.StatusCreated), &structs.Attachment{})

		t.Run("MemberSeesIt", func(t *testing.T) { // or everything below proves nothing
			for _, link := range []string{
				"/org3/open/issues", "/org3/open/pulls", "/org3/open/branches", "/org3/open", "/org3/open/-/private", "/api/v1/repos/org3/open/private-areas", "/api/v1/repos/issues/search?state=all&limit=50", "/issues/search?q=overflow",
				api + "/issues", api + "/pulls", api + "/actions/runs", hidden.Link() + "/raw/commit/" + secret + "/" + marker + ".txt", fmt.Sprintf("%s/actions/runs/%d/jobs/%d/logs", hidden.Link(), job.RunID, job.ID), "/attachments/" + attachment.UUID,
			} {
				status, body := open("Member", member, link)
				assert.Equal(t, http.StatusOK, status, link)
				assert.Contains(t, body, marker, link)
			}
		})
		require.NoError(t, privatearea.RemovePerson(t.Context(), area, admin, removed.ID))
		require.NoError(t, privatearea.RemovePerson(t.Context(), folder, admin, removed.ID))

		// anything the runner, notification and webhook queues still hold has to be out before looking
		require.NoError(t, queue.GetManager().FlushAll(t.Context(), 0))

		byID := []string{
			"/org3/open/commit/" + secret, "/org3/open/commit/" + secret + ".patch", "/org3/open/src/commit/" + secret, "/org3/open/raw/commit/" + secret + "/" + marker[:6] + ".txt", "/org3/open/archive/" + secret + ".zip", "/org3/open/compare/main..." + secret,
			"/api/v1/repos/org3/open/git/commits/" + secret, "/api/v1/repos/org3/open/commits/" + secret + "/status", "/api/v1/repos/org3/open/git/trees/" + secret, "/api/v1/repos/org3/open/archive/" + secret + ".zip", "/api/v1/repos/org3/open/statuses/" + secret,
			"/attachments/" + attachment.UUID, fmt.Sprintf("/api/v1/repositories/%d", hidden.ID), fmt.Sprintf("/api/v1/repositories/%d", hiddenFolder.ID), "/cearta-private", "/cearta-private?tab=activity",
			fmt.Sprintf("/org3/open/actions/runs/%d", job.RunID), fmt.Sprintf("/org3/open/actions/runs/%d/jobs/%d/logs", job.RunID, job.ID), fmt.Sprintf("/api/v1/repos/org3/open/actions/runs/%d", job.RunID), fmt.Sprintf("/api/v1/repos/org3/open/actions/jobs/%d/logs", job.ID),
		}
		direct := []string{
			"", "/issues", "/pulls", "/branches", "/actions", "/activity", "/settings", "/releases", "/fork", "/graph", "/commit/" + secret, "/archive/" + secret + ".zip", ".rss", ".git/info/refs?service=git-upload-pack", ".git/info/refs?service=git-receive-pack", "/-/private", "/-/reports",
			fmt.Sprintf("/issues/%d", issue.Index), fmt.Sprintf("/pulls/%d", pull.Index), fmt.Sprintf("/pulls/%d.diff", pull.Index), fmt.Sprintf("/-/publish/%d", pull.Index), fmt.Sprintf("/actions/runs/%d", job.RunID), fmt.Sprintf("/actions/runs/%d/jobs/%d/logs", job.RunID, job.ID), fmt.Sprintf("/actions/runs/%d/artifacts/log", job.RunID),
		}
		free := "/cearta-private/" + strings.Repeat("a", len(hidden.Name))
		for _, a := range outsiders {
			t.Run(a.name, func(t *testing.T) {
				look := func(link, answer string) {
					answer = strings.ToLower(answer)
					for _, private := range []string{marker, hidden.Name, hiddenFolder.Name} {
						if at := strings.Index(answer, private); at >= 0 {
							t.Errorf("%s shows %s: %q", link, private, answer[max(0, at-150):min(len(answer), at+150)])
						}
					}
				}
				for _, link := range slices.Concat(pages, byID) {
					status, answer := open(a.name, a.user, link)
					assert.Less(t, status, http.StatusInternalServerError, link)
					look(link, answer)
					if !strings.Contains(link, "cearta") {
						assert.NotContains(t, answer, "cearta-private", link)
					}
				}
				for _, prefix := range []string{"", "/api/v1/repos"} {
					for _, rest := range direct {
						status, answer := open(a.name, a.user, prefix+hidden.Link()+rest)
						freeStatus, freeAnswer := open(a.name, a.user, prefix+free+rest)
						assert.Equal(t, freeStatus, status, prefix+rest)
						assert.Equal(t, freeAnswer, strings.ReplaceAll(answer, hidden.Name, path.Base(free)), "%s%s must look like a repository that doesn't exist", prefix, rest)
					}
				}
				if a.user != nil {
					token := getUserToken(t, a.user.Name, auth_model.AccessTokenScopeAll)
					for tool, args := range map[string]map[string]any{
						"inbox": {}, "find_work": {"query": "state=all"}, "read_pr": {"owner": "cearta-private", "repo": hidden.Name, "index": pull.Index}, "get_job_logs": {"owner": "org3", "repo": "open", "job_id": job.ID},
						"compare": {"owner": "org3", "repo": "open", "base": "main", "head": secret},
					} {
						text, _ := callMCPTool(t, token, tool, args)
						assert.NotContains(t, text, marker, tool)
					}
				}
			})
		}
		t.Run("RemovedOverSSH", func(t *testing.T) {
			withKeyFile(t, "private-removed", func(keyFile string) {
				t.Run("AddKey", doAPICreateUserKey(NewAPITestContext(t, removed.Name, hidden.Name, auth_model.AccessTokenScopeWriteUser), "private-removed", keyFile))
				for _, command := range []string{"ls-remote", "push"} {
					try := func(repo string) string {
						out, err := gitIn(t, clone, command, createSSHUrl(repo+".git", u).String())
						require.Error(t, err)
						return strings.ReplaceAll(out, repo, "")
					}
					assert.Equal(t, try(free[1:]), try(hidden.FullName()), command)
				}
			})
		})
		t.Run("LeavesNothingBehind", func(t *testing.T) {
			var tasks []*webhook_model.HookTask
			require.NoError(t, db.GetEngine(t.Context()).Find(&tasks))
			require.NotEmpty(t, tasks, "the public issue should have reached the webhooks")
			for _, task := range tasks {
				assert.NotContains(t, task.PayloadContent, marker)
				assert.NotContains(t, task.PayloadContent, hidden.Name)
			}
			told := 0
			for _, mail := range mails {
				assert.NotContains(t, fmt.Sprint(mail.Subject, mail.Body, mail.Headers, mail.FromDisplayName), marker)
				if strings.Contains(mail.Body, hidden.Name) || strings.Contains(mail.Body, hiddenFolder.Name) {
					told++
					assert.True(t, strings.Contains(mail.To, member.Email) || strings.Contains(mail.To, removed.Email), mail.To)
				}
			}
			assert.Positive(t, told, "people in the area do get mail")
			assert.Equal(t, structs.StateOpen, DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/org3/open/issues/%d", publicIssue.Index)), http.StatusOK), &structs.Issue{}).State)
			unittest.AssertNotExistsBean(t, &issues_model.Comment{IssueID: publicIssue.ID})
			for _, a := range outsiders[1:4] {
				unittest.AssertNotExistsBean(t, &activities_model.Notification{UserID: a.user.ID, RepoID: hidden.ID})
			}
		})
	})
}

func TestPrivateAreaPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	owner, member, stranger := loginUser(t, "user2"), loginUser(t, "user4"), loginUser(t, "user5")
	get := func(session *TestSession, link string, status int) string {
		t.Helper()
		return session.MakeRequest(t, NewRequest(t, "GET", link), status).Body.String()
	}
	post := func(session *TestSession, link string, values map[string]string) string {
		t.Helper()
		resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", link, values), http.StatusSeeOther)
		return get(session, resp.Header().Get("Location"), http.StatusOK)
	}
	get(owner, "/user2/repo1/-/private", http.StatusNotFound)
	defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()
	assert.Contains(t, get(owner, "/user2/repo1/-/private", http.StatusOK), "Turn on a private area")
	get(stranger, "/user2/repo1/-/private", http.StatusNotFound)
	stranger.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/-/private", map[string]string{"name": "mine", "kind": "branch", "people": "user5", "role": "write"}), http.StatusNotFound)

	form := map[string]string{"name": "embargo", "kind": "branch", "people": "nobody-here", "role": "write"}
	assert.Contains(t, post(owner, "/user2/repo1/-/private", form), "no user called nobody-here")
	unittest.AssertNotExistsBean(t, &branchroom_model.Area{RepoID: 1})
	form["people"] = "user2, @user4"
	post(owner, "/user2/repo1/-/private", form)
	area := unittest.AssertExistsAndLoadBean(t, &branchroom_model.Area{RepoID: 1})
	hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
	assert.Contains(t, get(member, "/user2/repo1/issues", http.StatusOK), "embargo")
	assert.NotContains(t, get(stranger, "/user2/repo1/issues", http.StatusOK), "embargo")

	people := fmt.Sprintf("/user2/repo1/-/private/%d/people", area.ID)
	member.MakeRequest(t, NewRequestWithValues(t, "POST", people, map[string]string{"people": "user5", "role": "write"}), http.StatusNotFound)
	assert.Contains(t, post(owner, people, map[string]string{"people": "user5", "role": "read", "expires": "2001-01-01"}), "end date in the future")
	get(stranger, hidden.Link(), http.StatusNotFound)
	post(owner, people, map[string]string{"people": "user5", "role": "read"})
	get(stranger, hidden.Link()+"/issues", http.StatusOK)
	post(owner, people+"/remove", map[string]string{"user_id": "5"})
	get(stranger, hidden.Link()+"/issues", http.StatusNotFound)

	t.Run("Reports", func(t *testing.T) {
		get(stranger, "/user2/repo1/-/reports/new", http.StatusNotFound)
		post(owner, "/user2/repo1/-/private/readers", map[string]string{"people": "user4"})
		assert.Contains(t, get(stranger, "/user2/repo1/issues", http.StatusOK), "/user2/repo1/-/reports/new")
		report := map[string]string{"title": "Token in the logs", "content": "Run it twice", "version": "1.2"}
		assert.Contains(t, post(stranger, "/user2/repo1/-/reports", report), "Report sent")
		row := unittest.AssertExistsAndLoadBean(t, &branchroom_model.Report{RepoID: 1})
		link := "/user2/repo1/-/reports/" + row.PublicKey
		get(owner, link, http.StatusNotFound)
		assert.NotContains(t, get(owner, "/user2/repo1/-/reports", http.StatusOK), row.Title)
		assert.Contains(t, get(member, "/user2/repo1/-/reports", http.StatusOK), row.Title)
		assert.Contains(t, get(member, link, http.StatusOK), "Run it twice")

		member.MakeRequest(t, NewRequestWithValues(t, "POST", link+"/accept", map[string]string{"area_id": strconv.FormatInt(area.ID, 10)}), http.StatusSeeOther)
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: hidden.ID})
		assert.Equal(t, row.Title, issue.Title)
		seen := get(stranger, link, http.StatusOK)
		assert.Contains(t, seen, "Accepted")
		assert.NotContains(t, seen, hidden.Name)
		assert.NotContains(t, seen, "embargo")
		assert.Contains(t, post(stranger, link+"/comment", map[string]string{"content": "More detail"}), "More detail")

		for range 4 {
			post(stranger, "/user2/repo1/-/reports", report)
		}
		resp := stranger.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/-/reports", report), http.StatusOK)
		assert.Contains(t, resp.Body.String(), "Try again tomorrow")
	})

	remove := fmt.Sprintf("/user2/repo1/-/private/%d/delete", area.ID)
	assert.Contains(t, post(owner, remove, map[string]string{"confirm": "wrong"}), "embargo")
	assert.NotContains(t, post(owner, remove, map[string]string{"confirm": "embargo"}), "embargo")
	unittest.AssertNotExistsBean(t, &repo_model.Repository{ID: hidden.ID})
}

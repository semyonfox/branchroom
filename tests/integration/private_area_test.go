// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/privatearea"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		_, branches := newPrivateArea(t, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRolePublish})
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
		require.NoError(t, os.WriteFile(filepath.Join(clone, "client.txt"), []byte("client"), 0o600))
		requireGit(t, clone, "add", "client.txt")
		requireGit(t, clone, "commit", "-m", "from the client")
		remote := u.JoinPath("user2/repo1.git")
		remote.User = url.UserPassword("user4", userPassword)
		requireGit(t, clone, "push", remote.String(), "private/cli")
		out, err = as("user4", clone, "pr", "create", "--title", "Private change")
		require.NoError(t, err, out)
		pull := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: branches.HiddenRepoID, HeadBranch: "private/cli"})

		out, err = as("user4", clone, "pr", "publish")
		require.NoError(t, err, out)
		assert.Contains(t, out, "Nothing prepared yet")
		out, err = as("user4", clone, "pr", "publish", "--prepare", "-m", "From the client")
		require.NoError(t, err, out)
		assert.Contains(t, out, "no tests ran")
		commitID, _, _ := strings.Cut(out, " ")
		out, err = as("user4", clone, "pr", "publish", "--commit", commitID)
		require.Error(t, err)
		assert.Contains(t, out, "No tests ran")
		postAPI[structs.CommitStatus](t, "user4", "/api/v1/repos/cearta-private/"+unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: branches.HiddenRepoID}).Name+"/statuses/"+commitID, structs.CreateStatusOption{State: commitstatus.CommitStatusSuccess, Context: "unit"}, http.StatusCreated)
		requireGit(t, clone, "checkout", "master")
		out, err = as("user4", clone, "pr", "publish", strconv.FormatInt(pull.Index, 10), "--commit", commitID)
		require.NoError(t, err, out)
		assert.Contains(t, requireGit(t, clone, "ls-remote", remote.String(), "refs/heads/master"), commitID)

		out, err = as("user2", dir, "clone", "user2/repo1", "owner")
		require.NoError(t, err, out)
		assert.NoDirExists(t, filepath.Join(dir, "owner", "internal"))
		assert.NotContains(t, requireGit(t, filepath.Join(dir, "owner"), "branch", "--all"), "private")
	})
}

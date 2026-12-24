// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type conflictRepo struct {
	t    *testing.T
	repo *repo_model.Repository
	dir  string
}

func newConflictRepo(t *testing.T, u *url.URL, owner, name string) *conflictRepo {
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: owner})
	repo, err := repo_service.CreateRepository(t.Context(), user, user, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", DefaultBranch: "main"})
	require.NoError(t, err)
	c := &conflictRepo{t: t, repo: repo, dir: t.TempDir()}
	remote := *u
	remote.Path, remote.User = owner+"/"+name+".git", url.UserPassword(owner, userPassword)
	require.NoError(t, git.Clone(t.Context(), remote.String(), c.dir, git.CloneRepoOptions{}))
	return c
}

func (c *conflictRepo) git(args ...string) string {
	c.t.Helper()
	stdout, _, err := gitcmd.NewCommand().AddArguments("-c", "user.name=Local", "-c", "user.email=local@example.com", "-c", "core.autocrlf=false").
		AddArguments(gitcmd.ToTrustedCmdArgs(args)...).WithDir(c.dir).RunStdString(c.t.Context())
	require.NoError(c.t, err)
	return strings.TrimSpace(stdout)
}

func (c *conflictRepo) write(files map[string]string) {
	for name, content := range files {
		path := filepath.Join(c.dir, name)
		require.NoError(c.t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(c.t, os.WriteFile(path, []byte(content), 0o644))
	}
}

func (c *conflictRepo) commit(message string) {
	c.t.Helper()
	c.git("add", "-A")
	c.git("commit", "-m", message)
}

func (c *conflictRepo) openPull(headUser, head string) *issues_model.PullRequest {
	c.t.Helper()
	token := getUserToken(c.t, headUser, auth_model.AccessTokenScopeWriteRepository)
	req := NewRequestWithJSON(c.t, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls", c.repo.FullName()), &api.CreatePullRequestOption{Head: head, Base: "main", Title: "conflicting"}).AddTokenAuth(token)
	created := DecodeJSON(c.t, MakeRequest(c.t, req, http.StatusCreated), &api.PullRequest{})
	return unittest.AssertExistsAndLoadBean(c.t, &issues_model.PullRequest{BaseRepoID: c.repo.ID, Index: created.Index})
}

type conflictFileData struct {
	Path     string                `json:"path"`
	Segments []git.ConflictSegment `json:"segments"`
}

func viewConflicts(t *testing.T, session *TestSession, link string) (head, base string, files []conflictFileData) {
	t.Helper()
	page := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body).Find(".forge-conflicts")
	require.Equal(t, 1, page.Length())
	require.NoError(t, json.Unmarshal([]byte(page.AttrOr("data-files", "")), &files))
	return page.AttrOr("data-head-commit-id", ""), page.AttrOr("data-base-commit-id", ""), files
}

func resolveRequest(t *testing.T, link, head, base string, files map[string]string) *RequestWrapper {
	list := make([]map[string]string, 0, len(files))
	for path, content := range files {
		list = append(list, map[string]string{"path": path, "content": content})
	}
	return NewRequestWithJSON(t, "POST", link, map[string]any{"headCommitID": head, "baseCommitID": base, "files": list})
}

func TestPullConflictsResolve(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		c := newConflictRepo(t, u, "user2", "resolve-conflicts")
		clean := strings.Repeat("line\n", 30)
		c.write(map[string]string{
			"docs/guide.rst": "Guide\n=======\n\none\ntwo\nthree\n",
			"run.sh":         "first\r\nsecond\r\nthird\r\n",
			"clean.txt":      clean,
		})
		require.NoError(t, os.Chmod(filepath.Join(c.dir, "run.sh"), 0o755))
		c.commit("start")
		c.git("checkout", "-b", "feature")
		c.write(map[string]string{"docs/guide.rst": "Guide\n=======\n\none\nHead\n=======\nthree\n", "run.sh": "first\r\nhead\r\nthird\r\n", "clean.txt": "head\n" + clean, "added.txt": "new\n"})
		c.commit("head")
		c.git("checkout", "main")
		c.write(map[string]string{"docs/guide.rst": "Guide\n=======\n\none\nBase\nthree\n", "run.sh": "first\r\nbase\r\nthird\r\n", "clean.txt": clean + "base\n"})
		c.commit("base")
		c.git("push", "origin", "main", "feature")

		session := loginUser(t, "user2")
		warning := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/resolve-conflicts/compare/main...feature"), http.StatusOK).Body).Find(".ui.warning.message").Text()
		assert.Contains(t, warning, "docs/guide.rst")
		assert.Contains(t, warning, "run.sh")
		assert.NotContains(t, warning, "clean.txt")

		pr := c.openPull("user2", "feature")
		pullLink := fmt.Sprintf("/user2/resolve-conflicts/pulls/%d", pr.Index)
		link := pullLink + "/conflicts"
		resolveButton := fmt.Sprintf(`#pull-conflict-help a[href="%s"]`, link)
		assert.Equal(t, 1, NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pullLink), http.StatusOK).Body).Find(resolveButton).Length())

		head, base, files := viewConflicts(t, session, link)
		assert.Equal(t, []conflictFileData{
			{Path: "docs/guide.rst", Segments: []git.ConflictSegment{{Text: "Guide\n=======\n\none\n"}, {Conflict: true, Ours: "Head\n=======\n", Theirs: "Base\n"}, {Text: "three\n"}}},
			{Path: "run.sh", Segments: []git.ConflictSegment{{Text: "first\n"}, {Conflict: true, Ours: "head\n", Theirs: "base\n"}, {Text: "third\n"}}},
		}, files)
		resolved := map[string]string{"docs/guide.rst": "Guide\n=======\n\none\nHead\n=======\nBase\nthree\n", "run.sh": "first\nedited é\nthird\n"}

		// somebody who can read the pull request but not push to its branch
		stranger := loginUser(t, "user5")
		assert.Zero(t, NewHTMLParser(t, stranger.MakeRequest(t, NewRequest(t, "GET", pullLink), http.StatusOK).Body).Find(resolveButton).Length())
		stranger.MakeRequest(t, NewRequest(t, "GET", link), http.StatusNotFound)
		stranger.MakeRequest(t, resolveRequest(t, link, head, base, resolved), http.StatusNotFound)

		refused := func(files map[string]string, message string) {
			t.Helper()
			resp := session.MakeRequest(t, resolveRequest(t, link, head, base, files), http.StatusBadRequest)
			assert.Contains(t, resp.Body.String(), message)
			current, err := git.GetBranchCommitID(t.Context(), c.repo, "feature")
			require.NoError(t, err)
			assert.Equal(t, head, current)
		}
		refused(map[string]string{"run.sh": resolved["run.sh"]}, "no answer yet")
		refused(map[string]string{"run.sh": "x\n", "clean.txt": "not a conflict\n"}, "no answer yet")
		func() {
			defer test.MockVariableValue(&setting.SecretScanning.PushProtection, true)()
			refused(map[string]string{"docs/guide.rst": "TEST=AKIA" + "Q3EGRKMT2OQ5VY7Z\n", "run.sh": resolved["run.sh"]}, "AWS access key in docs/guide.rst")
		}()
		rule := &git_model.ProtectedBranch{RepoID: c.repo.ID, RuleName: "feature", CanPush: true, RequireSignedCommits: true}
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), c.repo, rule, git_model.WhitelistOptions{}))
		refused(resolved, "protected from unverified commit")
		rule.CanPush, rule.RequireSignedCommits = false, false
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), c.repo, rule, git_model.WhitelistOptions{}))
		session.MakeRequest(t, resolveRequest(t, link, head, base, resolved), http.StatusNotFound)
		require.NoError(t, git_model.DeleteProtectedBranch(t.Context(), c.repo, rule.ID))

		session.MakeRequest(t, resolveRequest(t, link, head, base, resolved), http.StatusOK)
		mergeCommitID, err := git.GetBranchCommitID(t.Context(), c.repo, "feature")
		require.NoError(t, err)

		// the same choices on a computer give the same commit
		c.git("checkout", "feature")
		_, _, err = gitcmd.NewCommand("merge", "main").WithDir(c.dir).RunStdString(t.Context())
		require.Error(t, err)
		c.write(map[string]string{"docs/guide.rst": resolved["docs/guide.rst"], "run.sh": strings.ReplaceAll(resolved["run.sh"], "\n", "\r\n")})
		c.commit("local merge")
		c.git("fetch", "origin")
		assert.Equal(t, c.git("rev-parse", "HEAD^{tree}", "HEAD^1", "HEAD^2"), c.git("rev-parse", mergeCommitID+"^{tree}", mergeCommitID+"^1", mergeCommitID+"^2"))
		assert.Equal(t, "Merge branch 'main' into feature", c.git("log", "-1", "--format=%s", mergeCommitID))

		// the page was opened before the merge
		resp := session.MakeRequest(t, resolveRequest(t, link, head, base, resolved), http.StatusBadRequest)
		assert.Contains(t, resp.Body.String(), "Your text is still here")
		current, err := git.GetBranchCommitID(t.Context(), c.repo, "feature")
		require.NoError(t, err)
		assert.Equal(t, mergeCommitID, current)
		session.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther)
	})
}

func TestPullConflictsFromFork(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		c := newConflictRepo(t, u, "user2", "fork-conflicts")
		c.write(map[string]string{"a.txt": "start\n"})
		c.commit("start")
		c.git("push", "origin", "main")
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user2"})
		outsider := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user5"})
		fork, err := repo_service.ForkRepository(t.Context(), outsider, outsider, repo_service.ForkRepoOptions{BaseRepo: c.repo, Name: "fork-conflicts"})
		require.NoError(t, err)
		require.NoError(t, createOrReplaceFileInBranch(outsider, fork, "a.txt", "main", "fork\n"))
		require.NoError(t, createOrReplaceFileInBranch(owner, c.repo, "a.txt", "main", "base\n"))
		pr := c.openPull("user5", "user5:main")
		link := fmt.Sprintf("/user2/fork-conflicts/pulls/%d/conflicts", pr.Index)

		maintainer, session := loginUser(t, "user2"), loginUser(t, "user5")
		setMaintainerEdit := func(allowed bool) {
			pr.AllowMaintainerEdit = allowed
			require.NoError(t, pr.UpdateCols(t.Context(), "allow_maintainer_edit"))
		}
		resolve := func(session *TestSession, content string) {
			t.Helper()
			head, base, _ := viewConflicts(t, session, link)
			session.MakeRequest(t, resolveRequest(t, link, head, base, map[string]string{"a.txt": content}), http.StatusOK)

			gitRepo, err := git.OpenRepository(t.Context(), fork)
			require.NoError(t, err)
			defer gitRepo.Close()
			commit, err := gitRepo.GetBranchCommit(t.Context(), "main")
			require.NoError(t, err)
			require.Len(t, commit.Parents, 2)
			assert.Equal(t, head, commit.Parents[0].String())
			assert.Equal(t, base, commit.Parents[1].String())
			merged, err := commit.GetFileContent(t.Context(), gitRepo, "a.txt", 100)
			require.NoError(t, err)
			assert.Equal(t, content, merged)
		}

		setMaintainerEdit(false)
		maintainer.MakeRequest(t, NewRequest(t, "GET", link), http.StatusNotFound)
		resolve(session, "fork\nbase\n")

		require.NoError(t, createOrReplaceFileInBranch(outsider, fork, "a.txt", "main", "fork again\n"))
		require.NoError(t, createOrReplaceFileInBranch(owner, c.repo, "a.txt", "main", "base again\n"))
		require.Eventually(t, func() bool { // the push to the fork is synchronized by a queue
			return session.MakeRequest(t, NewRequest(t, "GET", link), NoExpectedStatus).Code == http.StatusOK
		}, 10*time.Second, 50*time.Millisecond)
		setMaintainerEdit(true)
		resolve(maintainer, "both again\n")
	})
}

func TestPullConflictsRefused(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		c := newConflictRepo(t, u, "user2", "refused-conflicts")
		pointer := func(char string) string {
			return "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat(char, 64) + "\nsize 5\n"
		}
		long := strings.Repeat("some line of text\n", 20)
		submodule := func(id string) {
			c.git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat(id, 40)+",module")
		}
		link := func(target string) {
			_ = os.Remove(filepath.Join(c.dir, "link"))
			require.NoError(t, os.Symlink(target, filepath.Join(c.dir, "link")))
		}
		commit := func(message, moduleID string) { // "git add" would drop the submodule, it isn't checked out
			c.git("add", "-A")
			submodule(moduleID)
			c.git("commit", "-m", message)
		}

		c.write(map[string]string{
			"image.bin": "\x00start", "deleted.txt": "start\n", "old-name.txt": long + "start\n", "lfs.dat": pointer("1"),
			"mixed.txt": "a\r\nstart\nb\n", "latin.txt": "caf\xe9 start\n", "divider.txt": "start\n",
		})
		link("start")
		commit("start", "1")
		c.git("checkout", "-b", "feature")
		c.write(map[string]string{
			"image.bin": "\x00head", "deleted.txt": "head\n", "lfs.dat": pointer("2"),
			"mixed.txt": "a\r\nhead\nb\n", "latin.txt": "caf\xe9 head\n", "divider.txt": strings.Repeat("=", 31) + "\n",
		})
		require.NoError(t, os.Remove(filepath.Join(c.dir, "old-name.txt")))
		c.write(map[string]string{"new-name.txt": long + "head\n"})
		link("head")
		commit("head", "2")
		c.git("checkout", "main")
		c.write(map[string]string{
			"image.bin": "\x00base", "old-name.txt": long + "base\n", "lfs.dat": pointer("3"),
			"mixed.txt": "a\r\nbase\nb\n", "latin.txt": "caf\xe9 base\n", "divider.txt": "base\n",
		})
		require.NoError(t, os.Remove(filepath.Join(c.dir, "deleted.txt")))
		link("base")
		commit("base", "3")
		c.git("push", "origin", "main", "feature")

		pr := c.openPull("user2", "feature")
		session := loginUser(t, "user2")
		pullLink := fmt.Sprintf("/user2/refused-conflicts/pulls/%d", pr.Index)
		expected := []string{
			"image.bin isn't a UTF-8 text file.",
			"latin.txt isn't a UTF-8 text file.",
			"deleted.txt was deleted on one branch and changed on the other.",
			"new-name.txt was renamed or moved on one of the branches.",
			"lfs.dat is stored with Git LFS.",
			"mixed.txt mixes different line endings.",
			"divider.txt has text that looks like conflict markers.",
			"link is a symbolic link.",
			"module is a submodule.",
		}
		page := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pullLink+"/conflicts"), http.StatusOK).Body)
		assert.ElementsMatch(t, expected, page.Find(".ui.warning.message li").Map(func(_ int, s *goquery.Selection) string { return s.Text() }))
		assert.Zero(t, page.Find(".forge-conflicts").Length())
		box := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pullLink), http.StatusOK).Body)
		assert.Equal(t, len(expected), box.Find("#pull-conflict-help li").Length())
		assert.Zero(t, box.Find(`#pull-conflict-help a[href$="/conflicts"]`).Length())
	})
}

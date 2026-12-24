// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatchRemote(t *testing.T) {
	cases := []struct {
		server, remote, want string
	}{
		{"https://git.example.com", "https://git.example.com/alice/demo.git", "alice/demo"},
		{"https://git.example.com", "https://alice:secret@git.example.com/alice/demo", "alice/demo"},
		{"https://git.example.com", "git@git.example.com:alice/demo.git", "alice/demo"},
		{"https://git.example.com", "ssh://git@git.example.com:2222/alice/demo.git", "alice/demo"},
		{"https://example.com/git", "https://example.com/git/alice/demo.git", "alice/demo"},
		{"https://example.com/git", "git@example.com:alice/demo.git", "alice/demo"},
		{"https://example.com/git", "https://example.com/alice/demo.git", ""},
		{"https://git.example.com", "https://other.example.com/alice/demo.git", ""},
		{"https://git.example.com", "https://git.example.com/alice/demo/wiki.git", ""},
		{"https://git.example.com", "/srv/repos/demo.git", ""},
		{"https://git.example.com:8443", "https://git.example.com:3000/alice/demo", ""},
		{"https://git.example.com:8443", "https://git.example.com:8443/alice/demo", "alice/demo"},
		{"https://git.example.com", "ftp://git.example.com/alice/demo", ""},
	}
	for _, c := range cases {
		owner, repo, ok := matchRemote(c.server, c.remote)
		got := ""
		if ok {
			got = owner + "/" + repo
		}
		assert.Equal(t, c.want, got, "%s on %s", c.remote, c.server)
	}
}

func TestTaskBranchName(t *testing.T) {
	assert.Equal(t, "bug/12-fix-login-on-safari", taskBranchName(12, "Fix login on Safari!", "bug"))
	assert.Equal(t, "issue/3-r-sum-upload", taskBranchName(3, "  Résumé upload ", ""))
	assert.Equal(t, "issue/4", taskBranchName(4, "???", "Not-A-Type"))
	assert.Equal(t, "issue/5-"+strings.Repeat("a", 48), taskBranchName(5, strings.Repeat("a", 60), ""))
	assert.EqualValues(t, 12, taskBranchIssue("Bug/12-anything"))
	assert.EqualValues(t, 12, taskBranchIssue("issue/12"))
	assert.EqualValues(t, 123, taskBranchIssue("bug/123-x"))
	assert.Zero(t, taskBranchIssue("hotfix/12-x"))
}

func TestConfigIsPrivate(t *testing.T) {
	t.Setenv(envConfig, filepath.Join(t.TempDir(), "cfg"))
	cfg := &config{}
	cfg.put(&host{URL: "https://git.example.com", User: "alice", Token: "secret"})
	require.NoError(t, cfg.save())
	path, err := configPath()
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
		st, err = os.Stat(filepath.Dir(path))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), st.Mode().Perm())
	}
	loaded, err := loadConfig()
	require.NoError(t, err)
	assert.Equal(t, "secret", loaded.find("https://git.example.com").Token)
}

func TestEnvTokenStaysWithItsServer(t *testing.T) {
	a, b := &host{URL: "https://a.example"}, &host{URL: "https://b.example"}
	t.Setenv(envToken, "for-a")
	t.Setenv(envHost, "a.example")
	assert.Equal(t, "for-a", (&config{Hosts: []*host{b}}).envTokenFor(a.URL))
	assert.Empty(t, (&config{Hosts: []*host{b}}).envTokenFor(b.URL))
	t.Setenv(envHost, "")
	assert.Equal(t, "for-a", (&config{Hosts: []*host{a}}).envTokenFor(a.URL))
	assert.Empty(t, (&config{Hosts: []*host{a, b}}).envTokenFor(b.URL))
}

func testServer(t *testing.T, routes map[string]http.HandlerFunc) string {
	mux := http.NewServeMux()
	for pattern, handler := range routes {
		mux.HandleFunc(pattern, handler)
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv(envConfig, t.TempDir())
	return server.URL
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestDeviceLogin(t *testing.T) {
	defer func(unit time.Duration) { pollUnit = unit }(pollUnit)
	pollUnit = time.Millisecond
	var polls atomic.Int32
	serverURL := testServer(t, map[string]http.HandlerFunc{
		"POST /login/oauth/device_authorization": func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, oauthScope, r.FormValue("scope"))
			reply(http.StatusOK, `{"device_code":"dev","user_code":"AB-CD","verification_uri":"https://x/device","expires_in":600,"interval":5}`)(w, r)
		},
		"POST /login/oauth/access_token": func(w http.ResponseWriter, r *http.Request) {
			switch polls.Add(1) {
			case 1:
				reply(http.StatusBadRequest, `{"error":"authorization_pending"}`)(w, r)
			case 2:
				reply(http.StatusBadRequest, `{"error":"slow_down"}`)(w, r)
			default:
				assert.Equal(t, "dev", r.FormValue("device_code"))
				reply(http.StatusOK, `{"access_token":"a.b.c","refresh_token":"r","expires_in":3600}`)(w, r)
			}
		},
	})
	token, err := deviceLogin(t.Context(), serverURL)
	require.NoError(t, err)
	assert.Equal(t, "a.b.c", token.AccessToken)
	assert.EqualValues(t, 3, polls.Load())

	_, err = deviceLogin(t.Context(), testServer(t, nil))
	assert.ErrorIs(t, err, errNoDeviceFlow, "a server without the flow falls back to pasting a token")
}

// using a refresh token twice can revoke the sign-in, so commands running side by side must share one refresh
func TestExpiredTokenIsRefreshedOnce(t *testing.T) {
	var refreshes atomic.Int32
	serverURL := testServer(t, map[string]http.HandlerFunc{
		"POST /login/oauth/access_token": func(w http.ResponseWriter, r *http.Request) {
			refreshes.Add(1)
			assert.Equal(t, "old-refresh", r.FormValue("refresh_token"))
			reply(http.StatusOK, `{"access_token":"new","refresh_token":"new-refresh","expires_in":3600}`)(w, r)
		},
	})
	old := host{URL: serverURL, Token: "old", Refresh: "old-refresh", Expires: time.Now().Add(-time.Minute).Unix()}
	require.NoError(t, (&config{Hosts: []*host{&old}}).save())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			h, err := fresh(t.Context(), &old)
			if assert.NoError(t, err) {
				assert.Equal(t, "new", h.Token)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, refreshes.Load())
	cfg, err := loadConfig()
	require.NoError(t, err)
	assert.Equal(t, "new-refresh", cfg.find(serverURL).Refresh)
}

// git runs the test binary as its credential helper
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "auth" && os.Args[2] == "git-credential" {
		os.Exit(run(context.Background(), os.Args))
	}
	os.Exit(m.Run())
}

func TestCloneAndWorktree(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0"} {
		t.Setenv(k, v)
	}
	const token = "secret-token"
	dir := t.TempDir()
	gitExe, err := exec.LookPath("git")
	require.NoError(t, err)
	backend := &cgi.Handler{Path: gitExe, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	var repeated atomic.Bool
	routes := map[string]http.HandlerFunc{
		"/api/v1/repos/alice/demo/issues/2": reply(200, `{"number":2,"title":"Start"}`),
		"/api/v1/repos/alice/demo/actions/runs": func(w http.ResponseWriter, r *http.Request) {
			assert.NotEmpty(t, r.URL.Query().Get("head_sha"))
			assert.Empty(t, r.URL.Query().Get("branch"))
			reply(200, `{"workflow_runs":[]}`)(w, r)
		},
		"/api/v1/repos/alice/demo/pulls": func(w http.ResponseWriter, r *http.Request) {
			body := "[]"
			if repeated.Load() && r.URL.Query().Get("page") != "3" {
				body = `[{"number":1}]`
			}
			reply(200, body)(w, r)
		},
		"/api/v1/repos/alice/demo/pulls/7": reply(http.StatusOK, `{"number":7,"head":{"ref":"feature","repo":{"full_name":"alice/demo"}}}`),
		"/api/v1/repos/alice/demo/pulls/9": reply(http.StatusOK, `{"number":9,"head":{"ref":"main","repo":{"full_name":"another/demo"}}}`),
		"/api/v1/repos/alice/demo/pulls/8": reply(http.StatusOK, `{"number":8,"head":{"ref":"main","repo":{"full_name":"mallory/demo"}}}`),
		"/api/v1/repos/alice/demo": func(w http.ResponseWriter, r *http.Request) {
			reply(http.StatusOK, `{"name":"demo","default_branch":"main","clone_url":"http://`+r.Host+`/alice/demo.git"}`)(w, r)
		},
		"/alice/demo.git/": func(w http.ResponseWriter, r *http.Request) {
			if _, password, _ := r.BasicAuth(); password != token {
				w.Header().Set("WWW-Authenticate", "Basic")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			backend.ServeHTTP(w, r)
		},
	}
	t.Setenv(envHost, testServer(t, routes))
	t.Setenv(envToken, token)
	mustGit := func(args ...string) string {
		t.Helper()
		out, err := git(t.Context(), args...)
		require.NoError(t, err)
		return out
	}

	bare, seed := filepath.Join(dir, "alice", "demo.git"), filepath.Join(dir, "seed")
	mustGit("init", "-q", "--bare", "-b", "main", bare)
	mustGit("init", "-q", "-b", "main", seed)
	mustGit("-C", seed, "commit", "-q", "--allow-empty", "-m", "base")
	mustGit("-C", seed, "push", "-q", bare, "main")
	mustGit("-C", seed, "commit", "-q", "--allow-empty", "-m", "feature")
	mustGit("-C", seed, "push", "-q", bare, "HEAD:refs/heads/feature", "HEAD:refs/pull/8/head", "HEAD:refs/pull/9/head")
	feature := mustGit("-C", seed, "rev-parse", "HEAD")

	clone := filepath.Join(dir, "demo")
	require.Equal(t, exitOK, run(t.Context(), []string{name, "clone", "alice/demo", clone}))
	config, err := os.ReadFile(filepath.Join(clone, ".git", "config"))
	require.NoError(t, err)
	assert.Contains(t, string(config), "git-credential")
	assert.NotContains(t, string(config), token)

	t.Chdir(clone)
	require.NoError(t, os.WriteFile("notes.txt", []byte("unsaved"), 0o600))
	require.Equal(t, exitOK, run(t.Context(), []string{name, "pr", "checkout", "7", "--worktree"}))
	assert.Equal(t, feature, mustGit("-C", filepath.Join(dir, "demo-pr-7"), "rev-parse", "HEAD"))
	assert.Equal(t, "origin/feature", mustGit("-C", filepath.Join(dir, "demo-pr-7"), "rev-parse", "--abbrev-ref", "@{upstream}"))
	require.Equal(t, exitOK, run(t.Context(), []string{name, "pr", "checkout", "8", filepath.Join(dir, "fork"), "--worktree"}))
	assert.Equal(t, "pr/8", mustGit("-C", filepath.Join(dir, "fork"), "branch", "--show-current"))
	assert.Equal(t, exitError1, run(t.Context(), []string{name, "pr", "checkout", "7", "--worktree"}), "an existing directory is refused")
	assert.Equal(t, "main", currentBranch(t.Context()))
	assert.FileExists(t, "notes.txt")
	mustGit("remote", "rename", "origin", "upstream")
	mustGit("remote", "add", "origin", os.Getenv(envHost)+"/other/project.git")
	mustGit("switch", "--detach")
	for _, args := range []string{"ci list --json", "pr view", "ci logs", "start 2 --base main", "pr checkout 9 --worktree " + filepath.Join(dir, "second")} {
		code, _, diag := cliOutput(t, append([]string{"--repo", "alice/demo"}, strings.Fields(args)...)...)
		want := exitOK
		if args == "pr view" || args == "ci logs" {
			want = exitUsage
		}
		assert.Equal(t, want, code, "%s %s", args, diag)
	}
	assert.Equal(t, "issue/2-start", currentBranch(t.Context()))
	code, _, diag := cliOutput(t, "--repo", "alice/demo", "pr", "create")
	assert.Equal(t, exitBlocked, code)
	assert.Contains(t, diag, "git push -u upstream issue/2-start")
	mustGit("switch", "-c", "feature-2")
	mustGit("push", "-q", bare, "HEAD:refs/heads/feature-2")
	mustGit("commit", "-q", "--allow-empty", "-m", "next")
	code, _, diag = cliOutput(t, "--repo", "alice/demo", "pr", "create")
	assert.Equal(t, exitBlocked, code)
	assert.Contains(t, diag, "git fetch upstream")
	for _, args := range []string{"--repo alice/demo stack status", "stack status --repo alice/demo"} {
		code, out, diag := cliOutput(t, strings.Fields(args)...)
		assert.Equal(t, exitOK, code, diag)
		assert.Contains(t, out, "feature-2")
	}
	repeated.Store(true)
	for _, s := range []string{"pr view", "stack status"} {
		code, _, diag := cliOutput(t, strings.Fields("--repo alice/demo "+s)...)
		assert.Equal(t, 1, code)
		assert.Contains(t, diag, "repeated page")
	}
}

func cliOutput(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "stdout"))
	require.NoError(t, err)
	defer out.Close()
	diag, err := os.Create(filepath.Join(dir, "stderr"))
	require.NoError(t, err)
	defer diag.Close()
	defer func(stdout, stderr *os.File) { os.Stdout, os.Stderr = stdout, stderr }(os.Stdout, os.Stderr)
	os.Stdout, os.Stderr = out, diag
	code := run(t.Context(), append([]string{name}, args...))
	stdout, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	stderr, err := os.ReadFile(diag.Name())
	require.NoError(t, err)
	return code, string(stdout), string(stderr)
}

func TestCLIUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(envConfig, t.TempDir())
	t.Setenv(envHost, "")
	t.Setenv(envToken, "")
	for _, args := range []string{
		"unknown",
		"pr unknown",
		"pr list --json --bad",
		"issue create",
		"issue view",
		"issue view 0",
		"issue close 1 2",
		"agent stop",
		"ci logs 0",
		"pr ask 1",
		"pr merge --head abc",
		"pr list --limit 0",
		"ci list --limit xyz",
		"issue list --state unknown",
		"stack sync extra",
		"stack submit --repo invalid",
		"release download",
		"api",
		"version extra",
		"auth logout --bad",
		"auth git-credential typo",
		"api -d data --input - /user",
		"api -H invalid /user",
		"--repo invalid issue list",
		"issue create -t x --body y -F -",
		"release create v1 --notes x -F -",
		"release download v1 --pattern [",
		"pr checkout 1 dir",
		"ci list --all --branch main",
	} {
		code, out, diag := cliOutput(t, strings.Fields(args)...)
		if code != exitUsage || out != "" || diag == "" {
			t.Errorf("%s returned %d, stdout length %d, stderr %q", args, code, len(out), diag)
		}
	}
}

func TestCLIResponseCodes(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(envToken, "test")
	var status atomic.Int32
	t.Setenv(envHost, testServer(t, map[string]http.HandlerFunc{
		"/": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "23")
			reply(int(status.Load()), `{"message":"request failed"}`)(w, r)
		},
	}))
	for httpCode, want := range map[int]int{401: 3, 403: 4, 404: 5, 409: 6, 429: 1, 503: 1} {
		status.Store(int32(httpCode))
		for _, cmd := range []string{"auth status --json", "version --json", "inbox --json", "--repo a/b issue view 1 --json"} {
			code, out, diag := cliOutput(t, strings.Fields(cmd)...)
			assert.Equal(t, want, code, "%s HTTP %d", cmd, httpCode)
			if strings.HasPrefix(cmd, "auth") {
				assert.True(t, json.Valid([]byte(out)))
			} else {
				assert.Empty(t, out)
			}
			if httpCode == 429 {
				assert.Contains(t, diag+out, "23")
			}
		}
	}
	t.Setenv(envToken, "")
	code, _, _ := cliOutput(t, "inbox")
	assert.Equal(t, exitAuth, code)
}

func TestCLIReadiness(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(envToken, "test")
	t.Setenv(envHost, testServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/repos/a/b/pulls/{id}":        reply(200, `{"number":1,"state":"open","title":"patch","base":{"ref":"main"}}`),
		"GET /api/v1/repos/a/b/pulls/2/readiness": reply(200, `{"ready":true}`),
		"GET /api/v1/repos/a/b/pulls/3/readiness": reply(200, `{"ready":true,"head_sha":"abc1234","base":"main"}`),
		"POST /api/v1/repos/a/b/pulls/{id}/merge": func(w http.ResponseWriter, r *http.Request) {
			t.Error("unsafe merge attempted")
		},
	}))
	code, out, _ := cliOutput(t, "--repo", "a/b", "pr", "view", "1", "--json")
	assert.Equal(t, 0, code)
	assert.JSONEq(t, `{"pull_request":{"number":1,"state":"open","title":"patch","base":{"ref":"main"}},"readiness":null}`, out)
	for _, id := range []string{"1", "2"} {
		code, _, diag := cliOutput(t, "--repo", "a/b", "pr", "merge", id)
		assert.Equal(t, 1, code)
		assert.Contains(t, diag, "readiness")
	}
	code, _, _ = cliOutput(t, "--repo", "a/b", "pr", "merge", "3", "--head", "0000000")
	assert.Equal(t, 6, code)
}

func TestCLIOutput(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(envToken, "test")
	const text = "café\x1b[2J\r\b\u009b\u202e"
	t.Setenv(envHost, testServer(t, map[string]http.HandlerFunc{
		"/api/v1/repos/a/b/issues/1":            reply(200, `{"number":1,"title":"café\u001b[2J\r\b`+"\u009b\u202e"+`"}`),
		"/api/v1/repos/a/b/issues/2":            reply(500, `{"message":"\u001b[2J\r\b`+"\u009b\u202e"+`"}`),
		"/api/v1/repos/a/b/issues/3":            reply(200, "<html>sign in</html>"),
		"/api/v1/repos/a/b/actions/runs/1/jobs": reply(200, `{"jobs":[{"id":2,"name":"test"}]}`),
		"/api/v1/repos/a/b/actions/jobs/2/logs": reply(200, text),
	}))
	for _, args := range []string{"issue view 1", "issue view 2", "ci logs 1"} {
		code, out, diag := cliOutput(t, append([]string{"--repo", "a/b"}, strings.Fields(args)...)...)
		assert.False(t, strings.ContainsAny(out+diag, "\x1b\r\b\u009b\u202e"), args)
		if args == "issue view 2" {
			assert.Equal(t, 1, code)
		} else {
			assert.Equal(t, 0, code)
			assert.Contains(t, out, "café")
		}
	}
	code, out, _ := cliOutput(t, "--repo", "a/b", "issue", "view", "1", "--json")
	require.Equal(t, 0, code)
	var result issue
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, text, result.Title)
	assert.False(t, strings.ContainsAny(out, "\x1b\u009b\u202e"))
	code, out, _ = cliOutput(t, "--repo", "a/b", "issue", "view", "3", "--json")
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
}

func TestCLIListPages(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(envToken, "test")
	t.Setenv(envHost, testServer(t, map[string]http.HandlerFunc{
		"/api/v1/repos/a/b/": func(w http.ResponseWriter, r *http.Request) {
			page := r.URL.Query().Get("page")
			if page == "" {
				page = "1"
			}
			if page > "3" {
				http.Error(w, "past the end", http.StatusInternalServerError)
				return
			}
			w.Header().Set("X-Total-Count", "3")
			body := `[{"id":` + page + `,"extra":"kept"}]`
			switch r.URL.Path {
			case "/api/v1/repos/a/b/actions/runs":
				body = `{"total_count":3,"workflow_runs":` + body + `}`
			case "/api/v1/repos/a/b/actions/runs/10/jobs":
				body = `{"total_count":3,"jobs":` + body + `}`
			case "/api/v1/repos/a/b/actions/jobs/3/logs":
				body = "last job"
			}
			reply(200, body)(w, r)
		},
	}))
	for _, args := range []string{"issue list --limit 2", "pr list --limit 2", "release list --limit 2", "ci list --limit 2", "queue main"} {
		code, out, diag := cliOutput(t, append([]string{"--repo", "a/b"}, strings.Fields(args+" --json")...)...)
		require.Equal(t, 0, code, diag)
		want := `[{"id":1,"extra":"kept"},{"id":2,"extra":"kept"}]`
		if strings.HasPrefix(args, "ci ") {
			want = `{"total_count":3,"workflow_runs":` + want + `}`
		}
		if args == "queue main" {
			want = strings.TrimSuffix(want, "]") + `,{"id":3,"extra":"kept"}]`
		}
		assert.JSONEq(t, want, out, args)
	}
	code, out, diag := cliOutput(t, "--repo", "a/b", "ci", "logs", "10", "--job", "3")
	assert.Equal(t, 0, code, diag)
	assert.Contains(t, out, "last job")
}

func TestCLIInput(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(envToken, "")
	var sent atomic.Int32
	t.Setenv(envHost, testServer(t, map[string]http.HandlerFunc{
		"/": func(w http.ResponseWriter, r *http.Request) { sent.Add(1); reply(200, `{"login":"test"}`)(w, r) },
	}))
	defer func(old *os.File) { os.Stdin = old }(os.Stdin)
	for _, tc := range []struct {
		args string
		size int64
	}{
		{"auth login --with-token", 4097},
		{"auth git-credential get", 65537},
		{"api -X POST --input - /user", 16*1024*1024 + 1},
	} {
		t.Setenv(envToken, "")
		if strings.HasPrefix(tc.args, "api") {
			t.Setenv(envToken, "test")
		}
		f, err := os.CreateTemp(t.TempDir(), "input")
		require.NoError(t, err)
		require.NoError(t, f.Truncate(tc.size))
		os.Stdin = f
		code, out, diag := cliOutput(t, strings.Fields(tc.args)...)
		require.NoError(t, f.Close())
		assert.Equal(t, 1, code, tc.args)
		assert.Empty(t, out)
		assert.Contains(t, diag, "too long")
	}
	assert.Zero(t, sent.Load())
}

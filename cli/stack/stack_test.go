// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoFromURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com/owner/repo.git":     "owner/repo",
		"https://example.com/sub/owner/repo":     "owner/repo",
		"ssh://git@example.com:2222/owner/repo/": "owner/repo",
		"git@example.com:owner/repo.git":         "owner/repo",
		"https://example.com/own%20er/repo.git":  "own%20er/repo",
	} {
		got, err := repoFromURL(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	_, err := repoFromURL("https://example.com/repo.git")
	assert.Error(t, err)
}

func TestOrderChain(t *testing.T) {
	node := func(commit, parent string) chainNode {
		return chainNode{layer: layer{Commit: commit}, parent: parent}
	}
	layers, err := orderChain([]chainNode{node("c", "b"), node("a", "trunk"), node("b", "a")})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, []string{layers[0].Commit, layers[1].Commit, layers[2].Commit})
	_, err = orderChain([]chainNode{node("a", "trunk"), node("b", "a"), node("c", "a")})
	assert.ErrorContains(t, err, "splits")
}

func gitStack(t *testing.T) (backend, string, func(...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	git := func(args ...string) string {
		t.Helper()
		out, err := run(t.Context(), work, nil, "git", args...)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	require.NoError(t, os.MkdirAll(work, 0o755))
	git("init", "-q", "-b", "main")
	commit := func(file string) {
		require.NoError(t, os.WriteFile(filepath.Join(work, file), []byte(file+"\n"), 0o644))
		git("add", file)
		git("commit", "-q", "-m", "add "+file)
	}
	commit("base")
	git("update-ref", "refs/remotes/origin/main", "main")
	for _, branch := range []string{"a", "b", "c"} {
		git("checkout", "-q", "-b", branch)
		commit(branch)
	}

	vcs, err := newGit(work)
	require.NoError(t, err)
	return vcs, work, git
}

func TestGitStackCycle(t *testing.T) {
	vcs, _, git := gitStack(t)
	_, err := vcs.layers(t.Context(), "main", map[string]string{"a": "c", "b": "a", "c": "b"})
	require.ErrorContains(t, err, "cycle")
	git("switch", "a")
	_, err = vcs.layers(t.Context(), "main", map[string]string{"a": "main", "b": "a", "c": "a"})
	require.ErrorContains(t, err, "splits")
	git("switch", "c")
	layers, err := vcs.layers(t.Context(), "main", map[string]string{"a": "main", "b": "a", "c": "a"})
	require.NoError(t, err)
	require.Len(t, layers, 2)
	assert.Equal(t, "a", layers[0].Branch)
	assert.Equal(t, "c", layers[1].Branch)
}

// amending the middle branch moves the branches above it, the open pull request of c keeps it on b
func TestGitFixupAfterAmend(t *testing.T) {
	vcs, work, git := gitStack(t)
	layers, err := vcs.layers(t.Context(), "main", nil)
	require.NoError(t, err)
	require.Len(t, layers, 3)
	assert.Equal(t, "add c", layers[2].Title)

	git("checkout", "-q", "b")
	require.NoError(t, os.WriteFile(filepath.Join(work, "b"), []byte("amended\n"), 0o644))
	git("commit", "-q", "-a", "--amend", "--no-edit")
	layers, err = vcs.layers(t.Context(), "main", map[string]string{"c": "b"})
	require.NoError(t, err)
	require.Len(t, layers, 3)
	moved, err := vcs.fixup(t.Context(), layers, "main", false)
	require.NoError(t, err)
	assert.True(t, moved)
	assert.Equal(t, "b", git("symbolic-ref", "--short", "HEAD"))
	assert.Equal(t, git("rev-parse", "b"), git("rev-parse", "c~1"))
	assert.Equal(t, "add c\nadd b\nadd a\nadd base", git("log", "--format=%s", "c"))
}

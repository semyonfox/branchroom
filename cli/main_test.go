// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	assert.True(t, isTaskBranchFor("Bug/12-anything", 12))
	assert.True(t, isTaskBranchFor("issue/12", 12))
	assert.False(t, isTaskBranchFor("bug/123-x", 12))
	assert.False(t, isTaskBranchFor("hotfix/12-x", 12))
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

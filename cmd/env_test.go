// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoFromRemote(t *testing.T) {
	for remote, want := range map[string]string{
		"https://git.example.com/acme/web.git":    "acme/web",
		"https://git.example.com/sub/acme/web":    "acme/web",
		"git@git.example.com:acme/web.git":        "acme/web",
		"ssh://git@git.example.com:2222/acme/web": "acme/web",
	} {
		got, err := repoFromRemote(remote)
		require.NoError(t, err, remote)
		assert.Equal(t, want, got, remote)
	}
	_, err := repoFromRemote("https://git.example.com/web")
	assert.Error(t, err)
}

func TestWritePrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(path, []byte("OLD=1\n"), 0o644))
	require.NoError(t, writePrivateFile(path, []byte("NEW=2\n")))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "NEW=2\n", string(content))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "an existing world readable file is replaced, not reused")
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left behind")
}

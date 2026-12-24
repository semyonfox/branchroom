// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDevLinkTemplate(t *testing.T) {
	for _, bad := range []string{
		"http://dev.example/?repo={url}",
		"javascript:alert(1)",
		"//dev.example/x",
		"https:///x",
		"https://:8443/x",
		"https://git.example@evil.example/x",
		"https://{branch}.example/x",
		"https://ex\u0430mple.com/x", // cyrillic a
	} {
		_, err := parseDevLinkTemplate(bad)
		assert.ErrorIs(t, err, ErrDevLinkInvalid, bad)
	}

	link, err := fillDevLink("https://dev.example:8443/new?repo={url}&ref={branch}", "https://git.example/o/r.git", "feat/a&b#c")
	require.NoError(t, err)
	assert.Equal(t, "https://dev.example:8443/new?repo=https%3A%2F%2Fgit.example%2Fo%2Fr.git&ref=feat%2Fa%26b%23c", link.URL)
	assert.Equal(t, "dev.example:8443", link.Host)

	link, err = fillDevLink("https://dev.example/{branch}#{url}", "https://git.example/o/r.git", "feat/a?b")
	require.NoError(t, err)
	assert.Equal(t, "https://dev.example/feat/a%3Fb#https://git.example/o/r.git", link.URL)
}

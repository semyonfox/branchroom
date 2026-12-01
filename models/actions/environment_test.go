// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEnvironmentAllowsRef(t *testing.T) {
	env := &ActionEnvironment{Branches: "main\n release/*\nrefs/tags/v*\n"}
	for ref, allowed := range map[string]bool{
		"refs/heads/main":        true,
		"refs/heads/release/1.0": true,
		"refs/heads/release/1/2": false,
		"refs/heads/feature":     false,
		"refs/tags/v1.2.0":       true,
		"refs/tags/main":         false, // a tag named like a branch is not that branch
		"refs/pull/3/head":       false,
	} {
		assert.Equal(t, allowed, env.AllowsRef(ref), ref)
	}
	assert.True(t, (&ActionEnvironment{}).AllowsRef("refs/pull/3/head"), "no patterns allow every ref")
}

func TestNormalizeEnvironmentName(t *testing.T) {
	for _, c := range [][2]string{{"Production", "production"}, {" staging ", "staging"}, {"eu-west.1_a", "eu-west.1_a"}} {
		got, err := NormalizeEnvironmentName(c[0])
		assert.NoError(t, err)
		assert.Equal(t, c[1], got)
	}
	for _, name := range []string{"", "-dev", "a/b", "../x", "dev env", string(make([]byte, 65))} {
		_, err := NormalizeEnvironmentName(name)
		assert.Error(t, err, name)
	}
}

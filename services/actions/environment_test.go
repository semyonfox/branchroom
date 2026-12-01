// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFormatEnvironmentValues(t *testing.T) {
	values := map[string]string{"PLAIN": "a $b `c`", "QUOTE": "it's", "LINES": "one\ntwo\\"}
	assert.Equal(t, "LINES=\"one\\ntwo\\\\\"\nPLAIN='a $b `c`'\nQUOTE=\"it's\"\n", FormatEnvironmentValues("dotenv", values))
	assert.Equal(t, "export LINES='one\ntwo\\'\nexport PLAIN='a $b `c`'\nexport QUOTE='it'\\''s'\n", FormatEnvironmentValues("shell", values))
}

func TestMissingFromManifest(t *testing.T) {
	manifest := []byte("dev: [DB_URL, API_KEY]\nproduction: [DB_URL]\n")
	missing, err := MissingFromManifest(manifest, "dev", []string{"DB_URL", "EXTRA"})
	assert.NoError(t, err)
	assert.Equal(t, []string{"API_KEY"}, missing)
	missing, err = MissingFromManifest(manifest, "staging", nil)
	assert.NoError(t, err)
	assert.Empty(t, missing, "an environment the manifest doesn't name needs nothing")
	_, err = MissingFromManifest([]byte("dev: {"), "dev", nil)
	assert.Error(t, err)
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddGitHubSync(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0)
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	require.NoError(t, AddGitHubSync(t.Context(), x))
	require.NoError(t, AddGitHubSync(t.Context(), x))
	tables := migrationtest.LoadTableSchemasMap(t, x)
	for name, column := range map[string]string{"branchroom_github_sync": "paused_until", "branchroom_github_sync_item": "hash", "branchroom_github_sync_ref": "problem"} {
		if assert.Contains(t, tables, name) {
			assert.NotNil(t, tables[name].GetColumn(column), "%s.%s", name, column)
		}
	}
}

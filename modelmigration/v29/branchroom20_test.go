// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddBranchroomEnvironments(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0)
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	require.NoError(t, AddBranchroomEnvironments(t.Context(), x))
	require.NoError(t, AddBranchroomEnvironments(t.Context(), x))
	tables := migrationtest.LoadTableSchemasMap(t, x)
	for _, name := range []string{"branchroom_environment", "branchroom_environment_value", "branchroom_environment_approval", "branchroom_environment_access", "branchroom_environment_token"} {
		assert.Contains(t, tables, name)
	}
}

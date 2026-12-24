// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddRunnerRequirementsPackageVisibilityAndPreviews(t *testing.T) {
	type Repository struct {
		ID        int64
		IsPrivate bool
	}
	type Package struct {
		ID     int64
		RepoID int64
	}
	x, cleanup := migrationtest.PrepareTestEnv(t, 0, new(Repository), new(Package))
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	_, err := x.Insert(&Repository{ID: 1, IsPrivate: true}, &Repository{ID: 2}, &Package{ID: 11, RepoID: 1}, &Package{ID: 12, RepoID: 2}, &Package{ID: 13})
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, AddRunnerRequirementsPackageVisibilityAndPreviews(t.Context(), x))
	}
	var kept []packageVisibilityMigration
	require.NoError(t, x.Find(&kept))
	assert.Equal(t, []packageVisibilityMigration{{PackageID: 11}}, kept, "a package that was open although its repository is private stays open")
}

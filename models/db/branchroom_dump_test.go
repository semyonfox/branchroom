// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package db_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"gitea.dev/modelmigration"
	br "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"

	"github.com/stretchr/testify/require"
)

func TestSQLiteDumpDeletedIDs(t *testing.T) {
	ctx := t.Context()
	require.NoError(t, unittest.PrepareTestDatabase())
	require.NoError(t, db.GetEngine(ctx).Sync(new(modelmigration.Version), new(modelmigration.BranchroomVersion)))
	removed := &br.ReportReader{RepoID: 1, UserID: 1}
	require.NoError(t, db.Insert(ctx, removed))
	_, err := db.DeleteByID[br.ReportReader](ctx, removed.ID)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "backup.sql")
	require.NoError(t, db.DumpDatabase(file, ""))
	dump, err := os.ReadFile(file)
	require.NoError(t, err)
	driver, dsn, err := db.ConnStr(db.ConnOptions{Type: setting.DatabaseTypeSQLite3, SQLitePath: filepath.Join(t.TempDir(), "restored.db")})
	require.NoError(t, err)
	restored, err := sql.Open(driver, dsn)
	require.NoError(t, err)
	defer restored.Close()
	_, err = restored.ExecContext(ctx, string(dump))
	require.NoError(t, err)
	result, err := restored.ExecContext(ctx, "INSERT INTO branchroom_report_reader (repo_id,user_id) VALUES (2,2)")
	require.NoError(t, err)
	id, err := result.LastInsertId()
	require.NoError(t, err)
	require.Greater(t, id, removed.ID)
}

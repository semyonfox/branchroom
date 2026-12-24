// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"path/filepath"

	"gitea.dev/models/db"
	"gitea.dev/modules/dump"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/services/health"
)

// excludeRuntimeFiles keeps out files that only make sense next to the running site. A -wal file restored beside
// a database loaded from gitea-db.sql would be replayed into it, and old health results would look current
func excludeRuntimeFiles(ctx context.Context, dumper *dump.Dumper) {
	dumper.GlobalExcludeAbsPath(health.StatusDir())
	if !setting.Database.Type.IsSQLite3() {
		return
	}
	path := setting.Database.Path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		dumper.GlobalExcludeAbsPath(branchroomDumpExcludes(path+suffix, setting.AppDataPath)...)
	}
	// moves what the log holds into the main file, which is still copied
	if _, err := db.GetEngine(ctx).Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
		log.Warn("Unable to checkpoint the SQLite write-ahead log: %v", err)
	}
}

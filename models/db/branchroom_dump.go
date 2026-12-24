// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package db

import (
	"fmt"
	"os"
	"strings"

	"xorm.io/xorm/schemas"
)

// restoring just the surviving rows lets new accounts inherit deleted users' IDs
func dumpSQLiteSequences(path string, tables []*schemas.Table) error {
	var sequences []struct {
		Name string
		Seq  int64
	}
	if err := xormEngine.SQL("SELECT name, seq FROM sqlite_sequence").Find(&sequences); err != nil {
		return err
	}
	last := make(map[string]int64, len(sequences))
	for _, row := range sequences {
		last[row.Name] = row.Seq
	}
	var sql strings.Builder
	for _, table := range tables {
		if seq := last[table.Name]; seq > 0 {
			name := strings.ReplaceAll(table.Name, "'", "''")
			fmt.Fprintf(&sql, "UPDATE sqlite_sequence SET seq = %d WHERE name = '%s' AND seq < %d;\n", seq, name, seq)
			fmt.Fprintf(&sql, "INSERT INTO sqlite_sequence (name, seq) SELECT '%s', %d WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = '%s');\n", name, seq, name)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(sql.String()); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

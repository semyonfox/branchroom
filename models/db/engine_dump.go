// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package db

import (
	"gitea.dev/modules/setting"

	"xorm.io/xorm/schemas"
)

// DumpDatabase dumps all data from database according the special database SQL syntax to file system.
func DumpDatabase(filePath string, dbType setting.DatabaseType) error {
	var tbs []*schemas.Table
	for _, t := range registeredModels {
		t, err := xormEngine.TableInfo(t)
		if err != nil {
			return err
		}
		tbs = append(tbs, t)
	}

	type Version struct {
		ID      int64 `xorm:"pk autoincr"`
		Version int64
	}
	t, err := xormEngine.TableInfo(&Version{})
	if err != nil {
		return err
	}
	tbs = append(tbs, t)

	// without it a restored site would run Cearta's migrations again, which would open closed packages
	type BranchroomVersion struct {
		ID      int64 `xorm:"pk autoincr"`
		Version int64
	}
	if t, err = xormEngine.TableInfo(&BranchroomVersion{}); err != nil {
		return err
	}
	tbs = append(tbs, t)

	if dbType != "" {
		err = xormEngine.DumpTablesToFile(tbs, filePath, schemas.DBType(dbType))
	} else {
		err = xormEngine.DumpTablesToFile(tbs, filePath)
	}
	if err == nil && setting.Database.Type.IsSQLite3() && (dbType == "" || dbType.IsSQLite3()) {
		return dumpSQLiteSequences(filePath, tbs)
	}
	return err
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package install

import (
	"gitea.dev/modules/fsinfo"
	"gitea.dev/modules/setting"
)

// setNewSiteJournalMode picks SQLite's write-ahead log for a new site, an existing database keeps its mode
func setNewSiteJournalMode(cfg setting.ConfigProvider, fresh bool) {
	key := cfg.Section("database").Key("SQLITE_JOURNAL_MODE")
	if !fresh || !setting.Database.Type.IsSQLite3() || key.String() != "" {
		return
	}
	if info, err := fsinfo.Of(setting.Database.Path); err == nil && info.Network != "" {
		key.SetValue("DELETE") // the write-ahead log needs shared memory, which a network mount does not have
		return
	}
	key.SetValue("WAL")
}

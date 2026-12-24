// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package health

import (
	"strconv"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
)

type Limit struct {
	Key     string // the name is admin.health.limit.<Key>
	Value   string
	Setting string // the app.ini section and key that change it
}

// Limits lists the settings that make the site refuse or delete something
func Limits(locale translation.Locale) []Limit {
	noLimit := locale.TrString("admin.health.limit.none")
	size := func(bytes int64) string {
		if bytes <= 0 {
			return noLimit
		}
		return util.FormatByteSize(bytes)
	}
	count := func(n int, unlimited bool) string {
		if unlimited {
			return noLimit
		}
		return strconv.Itoa(n)
	}
	days := func(n int64) string {
		if n <= 0 {
			return noLimit
		}
		return string(locale.TrN(n, "admin.health.limit.days_1", "admin.health.limit.days_n", n))
	}
	limits := []Limit{
		{"attachment", size(setting.Attachment.MaxSize * 1024 * 1024), "[attachment] MAX_SIZE"},
		{"lfs", size(setting.LFS.MaxFileSize), "[server] LFS_MAX_FILE_SIZE"},
		{"repositories", count(setting.Repository.MaxCreationLimit, setting.Repository.MaxCreationLimit < 0), "[repository] MAX_CREATION_LIMIT"},
		{"api", count(setting.API.RateLimitPerHour, setting.API.RateLimitPerHour <= 0), "[api] RATE_LIMIT_PER_HOUR"},
	}
	if setting.Actions.Enabled {
		limits = append(limits,
			Limit{"logs", days(setting.Actions.LogRetentionDays), "[actions] LOG_RETENTION_DAYS"},
			Limit{"artifacts", days(setting.Actions.ArtifactRetentionDays), "[actions] ARTIFACT_RETENTION_DAYS"},
		)
	}
	if setting.Branchroom.Enabled {
		limits = append(limits,
			Limit{"private_push", size(setting.Branchroom.GitRequestSizeLimit()), "[branchroom] MAX_GIT_REQUEST_SIZE"},
			Limit{"workspaces", count(setting.Branchroom.MaxWorkspacesPerOwner, setting.Branchroom.MaxWorkspacesPerOwner <= 0), "[branchroom] MAX_WORKSPACES_PER_OWNER"},
		)
	}
	return limits
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package health

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
)

// Result is what a script outside the server left about its last run, see contrib/branchroom/ops-status.sh.
// It is a file because a restore test runs on another machine, only the file has to come back
type Result struct {
	FinishedAt time.Time `json:"finished_at"`
	OK         bool      `json:"ok"`
	Message    string    `json:"message"`
}

func StatusDir() string {
	return filepath.Join(setting.AppDataPath, "ops-status")
}

func readResult(kind string) (*Result, error) {
	f, err := os.Open(filepath.Join(StatusDir(), kind+".json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64*1024))
	if err != nil {
		return nil, err
	}
	result := new(Result)
	if err := json.Unmarshal(data, result); err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name(), err)
	}
	if result.FinishedAt.IsZero() {
		return nil, fmt.Errorf("%s: finished_at is missing", f.Name())
	}
	if time.Until(result.FinishedAt) > 5*time.Minute {
		return nil, fmt.Errorf("%s: finished_at is in the future", f.Name())
	}
	return result, nil
}

// resultRow turns a result file into a row, only a recent success counts as fine
func resultRow(locale translation.Locale, kind string, maxAge time.Duration) Row {
	row := Row{Key: kind, Next: locale.Tr("admin.health." + kind + ".next")}
	result, err := readResult(kind)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		row.State, row.Fact = Unknown, locale.Tr("admin.health."+kind+".never")
	case err != nil:
		row.State, row.Fact = Unknown, locale.Tr("admin.health.result.unreadable", err.Error())
	case !result.OK:
		row.State, row.Fact = Broken, locale.Tr("admin.health.result.failed", timeSince(result.FinishedAt), result.Message)
	case time.Since(result.FinishedAt) > maxAge:
		row.State, row.Fact = Warn, locale.Tr("admin.health.result.old", timeSince(result.FinishedAt), result.Message)
	default:
		row.State, row.Fact, row.Next = OK, locale.Tr("admin.health.result.ok", timeSince(result.FinishedAt), result.Message), ""
	}
	return row
}

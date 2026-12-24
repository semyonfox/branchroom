// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package fsinfo reads the size and kind of the filesystem a path is on.
package fsinfo

import (
	"errors"
	"io/fs"
	"path/filepath"
)

type Info struct {
	Free, Total uint64
	ReadOnly    bool
	Device      uint64
	Network     string // name of the network filesystem, empty for a local one
}

// Of describes the filesystem that holds path, or its nearest existing parent when path does not exist yet
func Of(path string) (*Info, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	for {
		info, err := statfs(path)
		if err == nil || !errors.Is(err, fs.ErrNotExist) || path == filepath.Dir(path) {
			return info, err
		}
		path = filepath.Dir(path)
	}
}

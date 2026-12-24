// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux

package fsinfo

import "errors"

func statfs(string) (*Info, error) {
	return nil, errors.ErrUnsupported
}

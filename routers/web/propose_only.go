// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package web

import (
	"net/http"
	"strings"
)

// proposeOnlyWebRequestAllowed leaves a propose-only token the Git and LFS endpoints, which check each request themselves
func proposeOnlyWebRequestAllowed(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	path := req.URL.Path
	return strings.HasSuffix(path, "/git-upload-pack") || strings.HasSuffix(path, "/git-receive-pack") || strings.Contains(path, "/info/lfs/")
}

// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package web

import (
	"gitea.dev/modules/web"
	"gitea.dev/routers/web/repo"
)

func addOwnerRepoGitHTTPRouters(m *web.Router, middlewares ...any) {
	m.Group("/{username}/{reponame}", func() {
		m.Methods("POST,OPTIONS", "/git-upload-pack", repo.ServiceUploadPack)
		m.Methods("POST,OPTIONS", "/git-receive-pack", repo.ServiceReceivePack)
		m.Methods("POST,OPTIONS", "/git-upload-archive", repo.ServiceUploadArchive)
		m.Methods("GET,OPTIONS", "/info/refs", repo.GetInfoRefs)
	}, middlewares...)
}

func addBranchroomGitHTTPRouters(m *web.Router, middlewares ...any) {
	m.Group("/_branchroom/{username}/{reponame}/{routeKey}.git", func() {
		m.Any("/info/refs", repo.BranchroomGitHTTPInfoRefs)
		m.Any("/git-upload-pack", repo.BranchroomGitHTTPUploadPack)
		m.Any("/git-receive-pack", repo.BranchroomGitHTTPReceivePack)
		m.Any("", repo.BranchroomGitHTTPNotFound)
		m.Any("/*", repo.BranchroomGitHTTPNotFound)
	}, middlewares...)
}

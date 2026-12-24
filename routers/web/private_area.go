// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package web

import (
	"gitea.dev/modules/web"
	"gitea.dev/routers/web/repo"
	"gitea.dev/services/context"
)

func registerPrivateAreaRoutes(m *web.Router, reqSignIn, reqUnitCodeReader func(ctx *context.Context)) {
	m.Group("/{username}/{reponame}/-", func() {
		m.Combo("/private").Get(repo.PrivateAreas).Post(repo.PrivateAreaCreate)
		m.Post("/private/readers", repo.PrivateReportReaderAdd)
		m.Post("/private/readers/remove", repo.PrivateReportReaderRemove)
		m.Group("/private/{areaID}", func() {
			m.Post("/people", repo.PrivateAreaSetPerson)
			m.Post("/people/remove", repo.PrivateAreaRemovePerson)
			m.Post("/delete", repo.PrivateAreaDelete)
		})
		m.Combo("/publish/{index}").Get(repo.PrivatePublish).Post(repo.PrivatePublishPrepare)
		m.Post("/publish/{index}/publish", repo.PrivatePublishPost)
		m.Combo("/reports").Get(repo.PrivateReports).Post(repo.PrivateReportSend)
		m.Get("/reports/new", repo.PrivateReportNew)
		m.Get("/reports/{key}", repo.PrivateReport)
		m.Post("/reports/{key}/{action}", repo.PrivateReportPost)
	}, repo.BranchroomSourceHandoffHeaders, reqSignIn, context.RepoAssignment, reqUnitCodeReader)
}

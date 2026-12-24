// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/repo"
	"gitea.dev/services/context"
)

// GitHubWebhookRoutes is mounted apart from the API, which refuses signed-out requests on a site that requires signing in.
// GitHub signs every delivery instead.
func GitHubWebhookRoutes() *web.Router {
	m := web.NewRouter()
	m.AfterRouting(context.APIContexter())
	m.Post("/{username}/{reponame}", repo.GitHubSyncWebhook)
	return m
}

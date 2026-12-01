// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"net/http"
	"strings"

	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/repo"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
)

// EnvironmentTokenRoutes serves values to servers and other CI that hold an environment token instead of an account.
// it sits outside /api/v1 because that would reject the token as an unknown access token
func EnvironmentTokenRoutes() *web.Router {
	m := web.NewRouter()
	m.AfterRouting(context.APIContexter())
	m.Get("/values", func(ctx *context.APIContext) {
		token, ok := strings.CutPrefix(ctx.Req.Header.Get("Authorization"), "Bearer ")
		if !ok {
			ctx.APIError(http.StatusUnauthorized, "send the environment token as a bearer token")
			return
		}
		env, values, err := actions_service.PullEnvironmentValuesWithToken(ctx, strings.TrimSpace(token))
		if err != nil {
			ctx.APIError(http.StatusUnauthorized, "the environment token is unknown, revoked or expired")
			return
		}
		repo.WriteEnvironmentValues(ctx.Base, ctx.FormString("format"), env.Name, env.Revision, values)
	})
	return m
}

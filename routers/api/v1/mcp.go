// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"net/http"

	"gitea.dev/modules/web"
	mcp_router "gitea.dev/routers/api/mcp"
	"gitea.dev/routers/common"
	"gitea.dev/services/context"
)

// mcpRoutes shares API authentication and rate limits with REST and dispatches tools through its router
func mcpRoutes(rest *web.Router, limiter *common.RateLimiter) *web.Router {
	dispatch := web.NewRouter()
	dispatch.BeforeRouting(common.RequestContextHandler(), func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(common.WithoutRateLimit(req.Context()))) // the outer MCP call was counted
		})
	})
	dispatch.Mount("/api/v1", rest)
	m := web.NewRouter()
	m.AfterRouting(context.APIContexter(), apiAuth(buildAuthGroup()), rateLimit(limiter), verifyAuthWithOptionsAPI(&common.VerifyOptions{SignInRequired: true}), reqToken())
	m.Any("", mcp_router.Handler(dispatch))
	return m
}

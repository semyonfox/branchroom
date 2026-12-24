// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/services/context"

	"github.com/go-chi/chi/v5"
)

const proposeOnlyRefusal = "a propose-only token can only comment and update pull requests it opened. Push to refs/for/<branch>/<topic> to open one"

// proposeOnlyWrites are the only writes a propose-only token can reach, matched on the route so an encoded slash can't disguise another one
var proposeOnlyWrites = map[string]bool{
	http.MethodPatch + " /api/v1/repos/{username}/{reponame}/pulls/{index}":                      true,
	http.MethodPost + " /api/v1/repos/{username}/{reponame}/pulls/{index}/comments/{id}/replies": true,
	http.MethodPost + " /api/v1/repos/{username}/{reponame}/issues/{index}/comments":             true,
}

func proposeOnlyRouteAllowed(ctx *context.APIContext) bool {
	switch ctx.Req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if ctx.Req.URL.Path == "/api/mcp" || ctx.Req.URL.Path == "/api/mcp/" {
		return true // each tool dispatches through the REST routes and their checks
	}
	return proposeOnlyWrites[ctx.Req.Method+" "+chi.RouteContext(ctx.Req.Context()).RoutePattern()]
}

// reqOwnProposal keeps a propose-only token away from pull requests that another credential of the same account opened
func reqOwnProposal() func(ctx *context.APIContext) {
	return func(ctx *context.APIContext) {
		if !user_model.IsProposeOnlyDoer(ctx.Doer) {
			return
		}
		issue, err := issues_model.GetIssueByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
		if err != nil {
			ctx.APIErrorAuto(err)
			return
		}
		own, err := branchroom_model.IsIssueOpenedBy(ctx, issue.ID, user_model.GetDoerCredential(ctx.Doer))
		if err != nil {
			ctx.APIErrorInternal(err)
		} else if !own {
			ctx.APIError(http.StatusForbidden, proposeOnlyRefusal)
		}
	}
}

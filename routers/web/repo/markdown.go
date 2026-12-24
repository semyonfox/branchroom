// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/unit"
	"gitea.dev/services/context"
	repo_markdown "gitea.dev/services/repository/markdown"
)

func serveMarkdown(ctx *context.Context, doc string, err error) {
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.RespHeader().Set("Content-Type", "text/markdown; charset=utf-8")
	ctx.RespHeader().Set("X-Content-Type-Options", "nosniff")
	ctx.RespHeader().Set("Cache-Control", "private, no-store")
	ctx.Status(http.StatusOK)
	_, _ = ctx.Write([]byte(doc))
}

func RequireSourceMarkdown(ctx *context.Context) {
	context.CheckRepoScopedToken(ctx, auth_model.Read)
	if !ctx.Written() && (ctx.Repo.Repository.IsBeingCreated() || ctx.Repo.Repository.IsBroken()) {
		ctx.NotFound()
	}
}

func RepositoryMarkdown(ctx *context.Context) {
	doc, err := repo_markdown.Repository(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo, &ctx.Repo.Permission)
	serveMarkdown(ctx, doc, err)
}

func SourceMarkdown(ctx *context.Context) {
	var offset int
	if raw := ctx.FormString("offset"); raw != "" {
		var err error
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 {
			ctx.HTTPError(http.StatusBadRequest, "offset must be a non-negative number")
			return
		}
	}
	doc, err := repo_markdown.Source(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo, ctx.Repo.Commit, ctx.Repo.TreePath, offset)
	serveMarkdown(ctx, doc, err)
}

func OpenWorkMarkdown(ctx *context.Context) {
	pulls := ctx.PathParam("type") == "pulls"
	if pulls {
		context.CheckRepoScopedToken(ctx, auth_model.Read)
	} else {
		context.CheckTokenScopes(ctx, auth_model.AccessTokenScopeReadIssue)
	}
	if ctx.Written() {
		return
	}
	var before int64
	if raw := ctx.FormString("before"); raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			ctx.HTTPError(http.StatusBadRequest, "before must be a positive issue or pull request number")
			return
		}
	}
	doc, err := repo_markdown.OpenWork(ctx, ctx.Repo.Repository, pulls, before, ctx.Repo.Permission.CanRead(unit.TypeCode))
	serveMarkdown(ctx, doc, err)
}

func WorkMarkdown(ctx *context.Context) {
	context.CheckRepoScopedToken(ctx, auth_model.Read)
	if !ctx.Written() && ctx.PathParam("document") == "" {
		context.CheckTokenScopes(ctx, auth_model.AccessTokenScopeReadIssue)
	}
	if ctx.Written() {
		return
	}
	issue := prepareIssueViewLoad(ctx)
	if ctx.Written() {
		return
	}
	if issue.IsPull != (ctx.PathParam("type") == "pulls") {
		ctx.NotFound()
		return
	}
	if issue.IsPull {
		issue.PullRequest.BaseRepo = issue.Repo
	}
	var doc string
	var err error
	switch ctx.PathParam("document") {
	case "readiness":
		doc, err = repo_markdown.Readiness(ctx, ctx.Doer, issue.PullRequest)
	case "diff":
		doc, err = repo_markdown.Diff(ctx, issue.PullRequest)
	case "stack":
		doc, err = repo_markdown.Stack(ctx, issue.PullRequest)
	default:
		doc, err = repo_markdown.Work(ctx, issue, &ctx.Repo.Permission, ctx.Doer)
	}
	serveMarkdown(ctx, doc, err)
}

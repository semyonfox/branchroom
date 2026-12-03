// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/services/branchroom"
	"gitea.dev/services/context"
)

var branchroomReviewOrigin = http.NewCrossOriginProtection()

func RequireBranchroomReviewDoer(ctx *context.Context) {
	if !setting.Branchroom.Enabled || !ctx.IsSigned || !isEligibleBranchroomDoer(ctx) || ctx.IsBasicAuth || ctx.Req.Header.Get("Authorization") != "" || branchroomReviewOrigin.Check(ctx.Req) != nil {
		branchroomReviewNotFound(ctx)
	}
}

func branchroomReviewNotFound(ctx *context.Context) {
	ctx.PlainText(http.StatusNotFound, "Not found")
}

func BranchroomReviews(ctx *context.Context) {
	workspaces, err := branchroom.ListReviewWorkspaces(ctx, ctx.Repo.Repository.ID, ctx.Doer.ID)
	if err != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.branchroom.reviews")
	ctx.Data["ReviewWorkspaces"] = workspaces
	ctx.HTML(http.StatusOK, "repo/branchroom/reviews")
}

func BranchroomReview(ctx *context.Context) {
	revisionID := ctx.PathParamInt64("revisionID")
	if ctx.PathParam("revisionID") != "" && revisionID <= 0 {
		branchroomReviewNotFound(ctx)
		return
	}
	view, err := branchroom.ReadReview(ctx, ctx.Repo.Repository.ID, ctx.Doer.ID, ctx.PathParamInt64("reviewID"), revisionID)
	if err != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	ids := make([]int64, 0, len(view.Responses))
	for _, response := range view.Responses {
		ids = append(ids, response.AuthorID)
	}
	authors, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.branchroom.reviews")
	ctx.Data["ReviewView"] = view
	ctx.Data["ReviewAuthors"] = authors
	ctx.HTML(http.StatusOK, "repo/branchroom/review")
}

func BranchroomCreateReview(ctx *context.Context) {
	ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 32*1024)
	if ctx.Req.ParseForm() != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	reviewID, err := branchroom.CreateReview(ctx, ctx.Repo.Repository.ID, ctx.Doer.ID,
		ctx.PathParam("workspaceKey"), ctx.Req.PostForm.Get("title"), ctx.Req.PostForm.Get("branch"))
	if err != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	ctx.Redirect(fmt.Sprintf("%s/-/branchroom/reviews/%d", ctx.Repo.RepoLink, reviewID), http.StatusSeeOther)
}

func BranchroomAddReviewRevision(ctx *context.Context) {
	reviewID := ctx.PathParamInt64("reviewID")
	revisionID, err := branchroom.AddReviewRevision(ctx, ctx.Repo.Repository.ID, ctx.Doer.ID, reviewID)
	if err != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	ctx.Redirect(fmt.Sprintf("%s/-/branchroom/reviews/%d/revisions/%d", ctx.Repo.RepoLink, reviewID, revisionID), http.StatusSeeOther)
}

func BranchroomSubmitReview(ctx *context.Context) {
	ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 128*1024)
	if ctx.Req.ParseForm() != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	reviewID, revisionID := ctx.PathParamInt64("reviewID"), ctx.PathParamInt64("revisionID")
	err := branchroom.SubmitReviewResponse(ctx, ctx.Repo.Repository.ID, ctx.Doer.ID, reviewID, revisionID,
		branchroom_model.ReviewVerdict(ctx.Req.PostForm.Get("verdict")), ctx.Req.PostForm.Get("body"))
	if err != nil {
		branchroomReviewNotFound(ctx)
		return
	}
	ctx.Redirect(fmt.Sprintf("%s/-/branchroom/reviews/%d/revisions/%d", ctx.Repo.RepoLink, reviewID, revisionID), http.StatusSeeOther)
}

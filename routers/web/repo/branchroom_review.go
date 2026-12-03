// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"

	branchroom_model "gitea.dev/models/branchroom"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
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

func branchroomReviewError(ctx *context.Context, err error, returnURL string) {
	if !errors.Is(err, util.ErrNotExist) {
		log.Error("Branchroom review request failed: %v", err)
	}
	if returnURL != "" && errors.Is(err, util.ErrInvalidArgument) {
		if message, ok := util.ErrorTranslateHTML(err, ctx.Locale); ok {
			ctx.Flash.Error(message)
			ctx.Redirect(returnURL)
			return
		}
	}
	branchroomReviewNotFound(ctx)
}

func branchroomReviewRequest(ctx *context.Context) branchroom.ReviewRequest {
	return branchroom.ReviewRequest{
		RepoID: ctx.Repo.Repository.ID, UserID: ctx.Doer.ID, RouteKey: ctx.PathParam("workspaceKey"),
		ReviewID: ctx.PathParamInt64("reviewID"), RevisionID: ctx.PathParamInt64("revisionID"),
	}
}

func branchroomReviewURL(ctx *context.Context, request branchroom.ReviewRequest) string {
	return fmt.Sprintf("%s/-/branchroom/reviews/workspaces/%s/%d", ctx.Repo.RepoLink, request.RouteKey, request.ReviewID)
}

func BranchroomReviews(ctx *context.Context) {
	workspaces, err := branchroom.ListReviewWorkspaces(ctx, ctx.Repo.Repository.ID, ctx.Doer.ID)
	if err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.branchroom.reviews")
	ctx.Data["ReviewWorkspaces"] = workspaces
	ctx.HTML(http.StatusOK, "repo/branchroom/reviews")
}

func BranchroomReview(ctx *context.Context) {
	request := branchroomReviewRequest(ctx)
	if ctx.PathParam("revisionID") != "" && request.RevisionID <= 0 {
		branchroomReviewNotFound(ctx)
		return
	}
	view, err := branchroom.ReadReview(ctx, request)
	if err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	ids := make([]int64, 0, len(view.Responses))
	for _, response := range view.Responses {
		ids = append(ids, response.AuthorID)
	}
	authors, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.branchroom.reviews")
	ctx.Data["ReviewView"] = view
	ctx.Data["ReviewURL"] = branchroomReviewURL(ctx, request)
	ctx.Data["ReviewAuthors"] = authors
	ctx.HTML(http.StatusOK, "repo/branchroom/review")
}

func BranchroomCreateReview(ctx *context.Context) {
	ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 32*1024)
	if err := ctx.Req.ParseForm(); err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	request := branchroomReviewRequest(ctx)
	reviewID, err := branchroom.CreateReview(ctx, request, ctx.Req.PostForm.Get("title"), ctx.Req.PostForm.Get("branch"))
	if err != nil {
		branchroomReviewError(ctx, err, ctx.Repo.RepoLink+"/-/branchroom/reviews")
		return
	}
	request.ReviewID = reviewID
	ctx.Redirect(branchroomReviewURL(ctx, request))
}

func BranchroomAddReviewRevision(ctx *context.Context) {
	request := branchroomReviewRequest(ctx)
	reviewURL := branchroomReviewURL(ctx, request)
	revisionID, err := branchroom.AddReviewRevision(ctx, request)
	if err != nil {
		branchroomReviewError(ctx, err, reviewURL)
		return
	}
	ctx.Redirect(fmt.Sprintf("%s/revisions/%d", reviewURL, revisionID))
}

func BranchroomSubmitReview(ctx *context.Context) {
	ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 256*1024)
	if err := ctx.Req.ParseForm(); err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	request := branchroomReviewRequest(ctx)
	revisionURL := fmt.Sprintf("%s/revisions/%d", branchroomReviewURL(ctx, request), request.RevisionID)
	err := branchroom.SubmitReviewResponse(ctx, request, branchroom_model.ReviewVerdict(ctx.Req.PostForm.Get("verdict")), ctx.Req.PostForm.Get("body"))
	if err != nil {
		branchroomReviewError(ctx, err, revisionURL)
		return
	}
	ctx.Redirect(revisionURL)
}

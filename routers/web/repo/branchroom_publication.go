// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"net/http"

	user_model "gitea.dev/models/user"
	"gitea.dev/services/branchroom"
	"gitea.dev/services/context"
)

func branchroomRevisionURL(ctx *context.Context, request branchroom.ReviewRequest) string {
	return fmt.Sprintf("%s/revisions/%d", branchroomReviewURL(ctx, request), request.RevisionID)
}

func branchroomPublicationURL(ctx *context.Context, request branchroom.ReviewRequest, publicationID int64) string {
	return fmt.Sprintf("%s/publications/%d", branchroomRevisionURL(ctx, request), publicationID)
}

func BranchroomPreparePublication(ctx *context.Context) {
	ctx.Req.Body = http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4*1024)
	if err := ctx.Req.ParseForm(); err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	request := branchroomReviewRequest(ctx)
	publicationID, err := branchroom.PreparePublication(ctx, request, ctx.Req.PostForm.Get("target"))
	if err != nil {
		branchroomReviewError(ctx, err, branchroomRevisionURL(ctx, request))
		return
	}
	ctx.Redirect(branchroomPublicationURL(ctx, request, publicationID))
}

func BranchroomPublication(ctx *context.Context) {
	request := branchroomReviewRequest(ctx)
	publicationID := ctx.PathParamInt64("publicationID")
	view, err := branchroom.ReadPublication(ctx, request, publicationID)
	if err != nil {
		branchroomReviewError(ctx, err, branchroomRevisionURL(ctx, request))
		return
	}
	actors, err := user_model.GetUsersMapByIDs(ctx, []int64{view.Publication.ApproverID, view.Publication.PublisherID})
	if err != nil {
		branchroomReviewError(ctx, err, "")
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.branchroom.publication")
	ctx.Data["PublicationView"] = view
	ctx.Data["PublicationURL"] = branchroomPublicationURL(ctx, request, publicationID)
	ctx.Data["RevisionURL"] = branchroomRevisionURL(ctx, request)
	ctx.Data["PublicationActors"] = actors
	ctx.HTML(http.StatusOK, "repo/branchroom/publication")
}

func BranchroomApprovePublication(ctx *context.Context) {
	request := branchroomReviewRequest(ctx)
	publicationID := ctx.PathParamInt64("publicationID")
	location := branchroomPublicationURL(ctx, request, publicationID)
	if err := branchroom.ApprovePublication(ctx, request, publicationID); err != nil {
		branchroomReviewError(ctx, err, location)
		return
	}
	ctx.Redirect(location)
}

func BranchroomPublish(ctx *context.Context) {
	request := branchroomReviewRequest(ctx)
	publicationID := ctx.PathParamInt64("publicationID")
	location := branchroomPublicationURL(ctx, request, publicationID)
	if err := branchroom.PublishReview(ctx, request, publicationID, ctx.Doer); err != nil {
		branchroomReviewError(ctx, err, location)
		return
	}
	ctx.Redirect(location)
}

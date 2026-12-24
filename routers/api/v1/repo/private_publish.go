// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strings"

	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	"gitea.dev/services/privatearea"
)

func getPublishing(ctx *context.APIContext) *privatearea.Publishing {
	publishing, err := privatearea.GetPublishing(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParamInt64("index"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return nil
	}
	return publishing
}

// writePublishing looks again, because preparing and publishing change what there is to see
func writePublishing(ctx *context.APIContext, status int) {
	publishing := getPublishing(ctx)
	if ctx.Written() {
		return
	}
	message, err := publishing.SuggestedMessage(ctx)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	publication := &api.PrivatePublication{
		Repository: publishing.Parent.FullName(), Branch: publishing.Pull.BaseBranch, Message: message, CanPublish: publishing.CanPublish,
		Checks:        convert.ToCommitStatuses(ctx, publishing.Checks),
		MissingChecks: util.SliceNilAsEmpty(publishing.Missing),
		Needs:         util.SliceNilAsEmpty(publishing.Needs),
		Blocker:       strings.TrimPrefix(publishing.Problem, privatearea.ProblemPrefix),
	}
	if candidate := publishing.Candidate; candidate != nil {
		publication.CommitID, publication.HeadCommitID, publication.BaseCommitID = candidate.CandidateSHA, candidate.HeadSHA, candidate.TargetSHA
		if candidate.PublishedUnix != 0 {
			publication.Published = candidate.PublishedUnix.AsTimePtr()
		}
	}
	ctx.JSON(status, publication)
}

// GetPrivatePublication shows the public commit prepared from a private pull request
func GetPrivatePublication(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pulls/{index}/publication repository repoGetPrivatePublication
	// ---
	// summary: Get the public commit prepared from a private pull request, and its tests
	// description: The repository is the one that private-areas lists for the area. Everything else answers 404.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: index
	//   in: path
	//   description: index of the private pull request
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PrivatePublication"
	//   default:
	//     "$ref": "#/responses/error"
	writePublishing(ctx, http.StatusOK)
}

// PreparePrivatePublication makes the public commit of a private pull request
func PreparePrivatePublication(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pulls/{index}/publication repository repoPreparePrivatePublication
	// ---
	// summary: Make the public commit of a private pull request and test it, without publishing it
	// description: Replaces a commit that was prepared before.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: index
	//   in: path
	//   description: index of the private pull request
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/PreparePrivatePublicationOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/PrivatePublication"
	//   default:
	//     "$ref": "#/responses/error"
	publishing := getPublishing(ctx)
	if ctx.Written() {
		return
	}
	message := web.GetForm[*api.PreparePrivatePublicationOption](ctx).Message
	if strings.TrimSpace(message) == "" {
		var err error
		if message, err = publishing.SuggestedMessage(ctx); err != nil {
			ctx.APIErrorAuto(err)
			return
		}
	}
	if err := publishing.Prepare(ctx, ctx.Doer, message); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	writePublishing(ctx, http.StatusCreated)
}

// PublishPrivatePublication puts exactly the prepared commit on the public branch
func PublishPrivatePublication(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pulls/{index}/publication/publish repository repoPublishPrivatePublication
	// ---
	// summary: Publish exactly the prepared commit of a private pull request
	// description: Needs the publish role and permission to push to the public branch. All checks have to pass first.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: index
	//   in: path
	//   description: index of the private pull request
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/PublishPrivatePublicationOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PrivatePublication"
	//   default:
	//     "$ref": "#/responses/error"
	publishing := getPublishing(ctx)
	if ctx.Written() {
		return
	}
	if err := publishing.Publish(ctx, ctx.Doer, web.GetForm[*api.PublishPrivatePublicationOption](ctx).CommitID); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	writePublishing(ctx, http.StatusOK)
}

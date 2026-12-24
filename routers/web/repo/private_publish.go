// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/privatearea"
)

const tplPrivatePublish templates.TplName = "repo/private/publish"

func getPublishing(ctx *context.Context) *privatearea.Publishing {
	publishing, err := privatearea.GetPublishing(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParamInt64("index"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound()
		return nil
	} else if err != nil {
		ctx.ServerErrorAuto(err)
		return nil
	}
	return publishing
}

// PrivatePublish shows the commit everyone will see, its tests, and who may let it out.
func PrivatePublish(ctx *context.Context) {
	publishing := getPublishing(ctx)
	if ctx.Written() {
		return
	}
	message, err := publishing.SuggestedMessage(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.private.publish")
	ctx.Data["Publishing"] = publishing
	ctx.Data["PublishMessage"] = message
	if !publishing.CanPublish {
		publishers, err := publishing.Publishers(ctx)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		ctx.Data["Publishers"] = strings.Join(publishers, ", ")
	}
	ctx.Data["PublishLink"] = publishLink(ctx)
	ctx.HTML(http.StatusOK, tplPrivatePublish)
}

// privatePublishLink is empty for a pull request that merges the ordinary way.
func privatePublishLink(ctx *context.Context, issue *issues_model.Issue) (string, error) {
	area, err := issue.Repo.PrivateArea(ctx)
	if err != nil || area == nil || area.Kind != branchroom_model.AreaKindBranch || issue.PullRequest == nil || issue.PullRequest.BaseBranch != issue.Repo.DefaultBranch {
		return "", err
	}
	return issue.Repo.Link() + "/-/publish/" + strconv.FormatInt(issue.Index, 10), nil
}

func publishLink(ctx *context.Context) string {
	return ctx.Repo.RepoLink + "/-/publish/" + strconv.FormatInt(ctx.PathParamInt64("index"), 10)
}

func finishPublishPost(ctx *context.Context, err error, successKey string) {
	switch {
	case err == nil:
		ctx.Flash.Success(ctx.Tr(successKey))
	case errors.Is(err, util.ErrInvalidArgument):
		msg, _ := util.ErrorUnwrapForHTML(err, ctx.Locale)
		ctx.Flash.Error(msg)
	case errors.Is(err, util.ErrNotExist), errors.Is(err, util.ErrPermissionDenied):
		ctx.NotFound()
		return
	default:
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Redirect(publishLink(ctx))
}

func PrivatePublishPrepare(ctx *context.Context) {
	if publishing := getPublishing(ctx); !ctx.Written() {
		finishPublishPost(ctx, publishing.Prepare(ctx, ctx.Doer, ctx.FormString("message")), "repo.private.publish_prepared")
	}
}

func PrivatePublishPost(ctx *context.Context) {
	if publishing := getPublishing(ctx); !ctx.Written() {
		finishPublishPost(ctx, publishing.Publish(ctx, ctx.Doer, ctx.FormString("commit_id")), "repo.private.published")
	}
}

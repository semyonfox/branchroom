// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
	"gitea.dev/services/githubsync"
	pull_service "gitea.dev/services/pull"
)

// mergeOnGitHub takes over the merge request when people work through GitHub, and reports whether it did
func mergeOnGitHub(ctx *context.APIContext, pr *issues_model.PullRequest, form *forms.MergePullRequestForm) bool {
	mode, err := repo_model.GetGitHubSyncMode(ctx, pr.BaseRepoID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return true
	}
	if mode != repo_model.GitHubSyncWork {
		return false
	}
	if form.ForceMerge || form.MergeWhenChecksSucceed || (form.DeleteBranchAfterMerge != nil && *form.DeleteBranchAfterMerge) {
		ctx.APIErrorAuto(util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_merge.option"))
		return true
	}
	style := repo_model.MergeStyle(form.Do)
	if style == "" {
		style = util.IfZero(ctx.Repo.Repository.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig().DefaultMergeStyle, repo_model.MergeStyleMerge)
	}
	merge, err := githubsync.RequestMerge(ctx, ctx.Doer, ctx.Repo.Permission, pr, githubsync.MergeOptions{
		Method: style, HeadSHA: form.HeadCommitID, Title: form.MergeTitleField, Message: form.MergeMessageField, Below: form.MergeBelow,
	})
	switch {
	case errors.Is(err, pull_service.ErrNoPermissionToMerge):
		ctx.APIError(http.StatusMethodNotAllowed, "User not allowed to merge PR")
	case errors.Is(err, githubsync.ErrMergeHead):
		ctx.APIError(http.StatusConflict, "head out of date")
	case err != nil:
		ctx.APIErrorAuto(err)
	case !merge.Waiting():
		ctx.APIError(http.StatusConflict, "GitHub did not merge it: "+merge.Message)
	default:
		ctx.JSON(http.StatusAccepted, &api.PullRequestMergeRequested{State: string(merge.State), Message: "GitHub was asked to merge, the pull request is merged once GitHub has done it"})
	}
	return true
}

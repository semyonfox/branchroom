// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"slices"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
)

func GetPullRequestReadiness(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pulls/{index}/readiness repository repoGetPullRequestReadiness
	// ---
	// summary: Get whether a pull request can merge and everything that blocks it
	// description: Send the last fingerprint as If-None-Match to get 304 when nothing changed.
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
	//   description: index of the pull request
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PullRequestReadiness"
	//   "304":
	//     description: unchanged since the fingerprint sent in If-None-Match
	//   default:
	//     "$ref": "#/responses/error"

	pr, err := issues_model.GetPullRequestByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if err != nil {
		if issues_model.IsErrPullRequestNotExist(err) {
			ctx.APIErrorNotFound()
		} else {
			ctx.APIErrorInternal(err)
		}
		return
	}
	pull_service.StartPullRequestCheckOnView(ctx, pr)

	r, err := pull_service.GetReadiness(ctx, pr)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}

	etag := `"` + r.Fingerprint + `"`
	ctx.Resp.Header().Set("ETag", etag)
	if ctx.Req.Header.Get("If-None-Match") == etag {
		ctx.Status(http.StatusNotModified)
		return
	}

	line, err := pull_service.GetStatusLine(ctx, ctx.Doer, pr, r)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	blockers := make([]string, len(r.Blockers))
	for i, b := range r.Blockers {
		blockers[i] = string(b)
	}
	approvers, err := findPullApprovers(ctx, pr, r)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, &api.PullRequestReadiness{
		HeadSHA:        r.HeadSHA,
		Base:           pr.BaseBranch,
		Draft:          r.Draft,
		Mergeable:      r.Mergeable,
		ReviewDecision: string(r.ReviewDecision),
		ChecksState:    string(r.ChecksState),
		RequiredChecks: util.SliceNilAsEmpty(r.RequiredChecks),
		Checks:         convert.ToCommitStatuses(ctx, r.Statuses),
		Blockers:       blockers,
		Approvers:      approvers,
		StatusLine:     line.English(),
		Ready:          len(blockers) == 0,
		After:          r.After,
		Fingerprint:    r.Fingerprint,
	})
}

func findPullApprovers(ctx *context.APIContext, pr *issues_model.PullRequest, r *pull_service.Readiness) ([]*api.PullRequestApprover, error) {
	missing := pull_service.MissingReviews{
		Approvals:  slices.Contains(r.Blockers, pull_service.BlockerApprovals),
		CodeOwners: slices.Contains(r.Blockers, pull_service.BlockerCodeOwners),
		Paths:      slices.Contains(r.Blockers, pull_service.BlockerPathReviews),
	}
	approvers := []*api.PullRequestApprover{}
	if !ctx.IsSigned || missing == (pull_service.MissingReviews{}) {
		return approvers, nil
	}
	rulesRepo, err := pr.BaseRepo.RulesRepo(ctx)
	if err != nil {
		return nil, err
	}
	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, rulesRepo.ID, pr.BaseBranch)
	if err != nil || pb == nil {
		return approvers, err
	}
	canChoose := issue_service.CanDoerChangeReviewRequests(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, pr.Issue.PosterID)
	found, err := pull_service.SuggestApprovers(ctx, pb, pr, ctx.Doer, canChoose, r.HeadSHA, missing)
	if err != nil {
		return nil, err
	}
	for _, approver := range found {
		if approver.Team != nil {
			approvers = append(approvers, &api.PullRequestApprover{Name: approver.Team.Name, Team: true, Requested: approver.Requested})
		} else {
			approvers = append(approvers, &api.PullRequestApprover{Name: approver.User.Name, Requested: approver.Requested})
		}
	}
	return approvers, nil
}

// parsePullFilters reads the checks and review list filters, answering 422 for unknown values
func parsePullFilters(ctx *context.APIContext) (issues_model.PullChecksFilter, issues_model.PullReviewFilter, bool) {
	checksStr, reviewStr := ctx.FormTrim("checks"), ctx.FormTrim("review")
	checks, review := issues_model.ParsePullChecksFilter(checksStr), issues_model.ParsePullReviewFilter(reviewStr)
	if checksStr != "" && checks == "" {
		ctx.APIError(http.StatusUnprocessableEntity, "checks must be success, failure or pending")
		return "", "", false
	}
	if reviewStr != "" && review == "" {
		ctx.APIError(http.StatusUnprocessableEntity, "review must be approved, changes_requested or review_required")
		return "", "", false
	}
	return checks, review, true
}

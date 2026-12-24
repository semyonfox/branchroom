// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	"gitea.dev/services/findings"
)

func toAPIFindings(ctx *context.APIContext, found []*branchroom_model.Finding) ([]*api.Finding, error) {
	users := make(map[int64]*api.User)
	loadUser := func(id int64) (*api.User, error) {
		if id == 0 {
			return nil, nil //nolint:nilnil // nobody dismissed it
		}
		if u, ok := users[id]; ok {
			return u, nil
		}
		_, u, err := user_model.GetPossibleUserByID(ctx, id)
		if err != nil {
			return nil, err
		}
		users[id] = convert.ToUserWithAccessMode(ctx, u, perm.AccessModeNone)
		return users[id], nil
	}
	out := make([]*api.Finding, 0, len(found))
	for _, f := range found {
		reporter, err := loadUser(f.Scan.ReporterID)
		if err != nil {
			return nil, err
		}
		dismissedBy, err := loadUser(f.DismissedBy)
		if err != nil {
			return nil, err
		}
		out = append(out, &api.Finding{
			ID: f.ID, Source: f.Scan.Source, State: api.FindingState(f.State), Severity: api.FindingSeverity(f.Severity), Rule: f.Rule, Message: f.Message,
			Path: f.Path, Line: f.Line, EndLine: f.EndLine, CommitSHA: f.Scan.HeadSHA, OnTargetBranch: f.OnBase,
			Reporter: reporter, DismissedBy: dismissedBy, Created: f.CreatedUnix.AsTime(),
		})
	}
	return out, nil
}

func respondFindings(ctx *context.APIContext, ref string) {
	_, found, err := findings.ForRef(ctx, ctx.Repo.Repository.ID, ref)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	out, err := toAPIFindings(ctx, found)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, out)
}

func pullFindingsRef(ctx *context.APIContext) string {
	pr, err := issues_model.GetPullRequestByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if err != nil {
		if issues_model.IsErrPullRequestNotExist(err) {
			ctx.APIErrorNotFound()
		} else {
			ctx.APIErrorInternal(err)
		}
		return ""
	}
	return pr.GetGitHeadRefName()
}

// ListPullFindings lists the findings on a pull request
func ListPullFindings(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pulls/{index}/findings repository repoListPullFindings
	// ---
	// summary: List the open and dismissed findings on a pull request, the most severe first
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the pull request
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/FindingList"
	//   default:
	//     "$ref": "#/responses/error"
	if ref := pullFindingsRef(ctx); ref != "" {
		respondFindings(ctx, ref)
	}
}

// ListFindings lists the findings on a branch
func ListFindings(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/findings repository repoListFindings
	// ---
	// summary: List the open and dismissed findings on a branch, the most severe first
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: ref
	//   description: branch name or full ref, the default branch if empty
	//   in: query
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/FindingList"
	//   default:
	//     "$ref": "#/responses/error"
	ref := ctx.FormTrim("ref")
	if ref == "" {
		ref = ctx.Repo.Repository.DefaultBranch
	}
	if !git.RefName(ref).IsBranch() && !git.RefName(ref).IsTag() && !git.RefName(ref).IsPull() {
		ref = git.BranchPrefix + ref
	}
	respondFindings(ctx, ref)
}

// ReplacePullFindings takes everything one source found on a pull request
func ReplacePullFindings(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/pulls/{index}/findings repository repoReplacePullFindings
	// ---
	// summary: Report everything a bot or tool found on a pull request
	// description: |
	//   Replaces the previous report of the same account and source. Findings that are left out count as fixed,
	//   dismissed ones stay dismissed. The result is shown on the changed lines and as the check scan/<source>.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: index
	//   description: index of the pull request
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/ReplaceFindingsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FindingList"
	//   default:
	//     "$ref": "#/responses/error"
	ref := pullFindingsRef(ctx)
	if ref == "" {
		return
	}
	form := web.GetForm[*api.ReplaceFindingsOption](ctx)
	report := &findings.Report{Ref: ref, HeadSHA: form.CommitSHA, Source: form.Source}
	for _, f := range form.Findings {
		report.Findings = append(report.Findings, &findings.Reported{
			Path: f.Path, Line: f.Line, EndLine: f.EndLine, Severity: branchroom_model.FindingSeverity(f.Severity),
			Rule: f.Rule, Message: f.Message, Fingerprint: f.Fingerprint,
		})
	}
	if replaceFindings(ctx, report) == 0 {
		return
	}
	respondFindings(ctx, ref)
}

// replaceFindings returns 0 after an error response
func replaceFindings(ctx *context.APIContext, report *findings.Report) int64 {
	gitRepo, err := git.OpenRepositoryFromContext(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return 0
	}
	defer gitRepo.Close()
	id, err := findings.Replace(ctx, ctx.Repo.Repository, gitRepo, ctx.Doer, report)
	if err != nil {
		ctx.APIErrorAuto(err)
		return 0
	}
	if report.Truncated {
		ctx.RespHeader().Set("X-Cearta-Truncated", "true")
	}
	return id
}

// EditFinding dismisses a finding or opens it again
func EditFinding(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/findings/{id} repository repoEditFinding
	// ---
	// summary: Dismiss a finding as a false alarm or open it again
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: id
	//   description: id of the finding
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/EditFindingOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Finding"
	//   default:
	//     "$ref": "#/responses/error"
	form := web.GetForm[*api.EditFindingOption](ctx)
	f, err := findings.SetDismissed(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParamInt64("id"), form.State == api.FindingStateDismissed)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	out, err := toAPIFindings(ctx, []*branchroom_model.Finding{f})
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, out[0])
}

// UploadSARIF takes a SARIF file the way GitHub's API does
func UploadSARIF(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/code-scanning/sarifs repository repoUploadSARIF
	// ---
	// summary: Upload the results of a code scanning tool
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/UploadSARIFOption"
	// responses:
	//   "202":
	//     "$ref": "#/responses/SARIFUpload"
	//   default:
	//     "$ref": "#/responses/error"
	form := web.GetForm[*api.UploadSARIFOption](ctx)
	uploadSARIF(ctx, form.Ref, form.CommitSHA, form.SARIF, form.CheckoutURI)
}

// UploadSARIFFromAction takes a SARIF file from github/codeql-action, GitHub doesn't document this route
func UploadSARIFFromAction(ctx *context.APIContext) {
	form := web.GetForm[*api.UploadSARIFActionOption](ctx)
	uploadSARIF(ctx, form.Ref, form.CommitOID, form.SARIF, form.CheckoutURI)
}

func uploadSARIF(ctx *context.APIContext, ref, sha, encoded, checkoutURI string) {
	ref, err := findings.NormalizeRef(ref)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	data, err := findings.DecodeSARIF(encoded)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	reports, err := findings.ParseSARIF(data, ref, sha, checkoutURI)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	gitRepo, err := git.OpenRepositoryFromContext(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	defer gitRepo.Close()
	var id int64
	for _, report := range reports {
		// an older run that finishes last is not the workflow's fault, so its results are dropped without an error
		if id, err = findings.Replace(ctx, ctx.Repo.Repository, gitRepo, ctx.Doer, report); err != nil && !errors.Is(err, findings.ErrOutdated) {
			ctx.APIErrorAuto(err)
			return
		}
		if report.Truncated {
			ctx.RespHeader().Set("X-Cearta-Truncated", "true")
		}
	}
	ctx.JSON(http.StatusAccepted, &api.SARIFUpload{
		ID:  strconv.FormatInt(id, 10),
		URL: fmt.Sprintf("%sapi/v1/repos/%s/code-scanning/sarifs/%d", setting.AppURL, ctx.Repo.Repository.FullName(), id),
	})
}

// GetSARIFUpload says how an upload went
func GetSARIFUpload(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/code-scanning/sarifs/{id} repository repoGetSARIFUpload
	// ---
	// summary: Get the state of a SARIF upload
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   description: owner of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   description: name of the repo
	//   in: path
	//   type: string
	//   required: true
	// - name: id
	//   description: id of the upload
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/SARIFUploadStatus"
	//   default:
	//     "$ref": "#/responses/error"
	scan, err := branchroom_model.GetScan(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if scan == nil {
		ctx.APIErrorNotFound()
		return
	}
	ctx.JSON(http.StatusOK, &api.SARIFUploadStatus{ProcessingStatus: "complete", Errors: []string{}})
}

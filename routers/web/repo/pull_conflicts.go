// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
)

const tplPullConflicts templates.TplName = "repo/pulls/conflicts"

type conflictEditorFile struct {
	Path     string                `json:"path"`
	Segments []git.ConflictSegment `json:"segments"`
	Config   CodeEditorConfig      `json:"config"`
}

type resolveConflictsRequest struct {
	HeadCommitID string `json:"headCommitID"`
	BaseCommitID string `json:"baseCommitID"`
	Files        []struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	} `json:"files"`
}

func canResolveConflicts(ctx *context.Context, issue *issues_model.Issue) (bool, error) {
	pull := issue.PullRequest
	if !ctx.IsSigned || issue.IsClosed || pull.HasMerged || pull.HeadRepo == nil || !pull.HeadRepo.CanContentChange() || !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		return false, nil
	}
	allowed, err := pull_service.CheckUserAllowedToUpdate(ctx, pull, ctx.Doer, ctx.Repo.Permission)
	return allowed.MergeAllowed, err
}

// getConflictingPull loads the pull request whose conflicts the doer may resolve
func getConflictingPull(ctx *context.Context) (*issues_model.Issue, bool) {
	issue, ok := getPullInfo(ctx)
	if !ok {
		return nil, false
	}
	allowed, err := canResolveConflicts(ctx, issue)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return nil, false
	}
	if !allowed {
		ctx.NotFound()
		return nil, false
	}
	return issue, true
}

func conflictReasons(ctx *context.Context, conflicts *pull_service.Conflicts) (reasons []template.HTML) {
	for _, file := range conflicts.Refused {
		if file.Path == "" {
			reasons = append(reasons, ctx.Locale.Tr("repo.pulls.conflicts.refused_directory"))
		} else {
			reasons = append(reasons, ctx.Locale.Tr("repo.pulls.conflicts.refused_"+string(file.Refusal), file.Path))
		}
	}
	return reasons
}

func (prInfo *pullRequestViewInfo) prepareMergeBoxConflicts(ctx *context.Context) {
	pull := prInfo.issue.PullRequest
	if !pull.IsFilesConflicted() || prInfo.IsPullRequestBroken || ctx.Repo.Repository.IsArchived {
		return
	}
	allowed, err := canResolveConflicts(ctx, prInfo.issue)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if !allowed {
		return
	}
	conflicts, err := pull_service.GetConflicts(ctx, pull)
	if err != nil {
		log.Error("GetConflicts %-v: %v", pull, err) // the box still explains how to do it locally
	} else if conflicts == nil {
		return
	} else if len(conflicts.Refused) > 0 {
		prInfo.MergeBoxData.ConflictReasons = conflictReasons(ctx, conflicts)
	} else {
		prInfo.MergeBoxData.ConflictsLink = prInfo.issue.Link() + "/conflicts"
		prInfo.MergeBoxData.MergeSection.SectionDetails = nil // it says to merge manually
	}
}

// ViewPullConflicts shows the page to resolve the conflicts of a pull request in the browser
func ViewPullConflicts(ctx *context.Context) {
	issue, ok := getConflictingPull(ctx)
	if !ok {
		return
	}
	conflicts, err := pull_service.GetConflicts(ctx, issue.PullRequest)
	if errors.Is(err, pull_service.ErrConflictsMoved) {
		ctx.Flash.Info(ctx.Tr("repo.pulls.conflicts.syncing"))
		ctx.Redirect(issue.Link())
		return
	} else if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if conflicts == nil {
		ctx.Flash.Info(ctx.Tr("repo.pulls.conflicts.none"))
		ctx.Redirect(issue.Link())
		return
	}

	(&pullRequestViewInfo{issue: issue}).setTemplateDataMergeTarget(ctx)
	ctx.Data["Title"] = ctx.Tr("repo.pulls.conflicts.title")
	ctx.Data["PageIsPullList"] = true
	ctx.Data["Conflicts"] = conflicts
	ctx.Data["ConflictReasons"] = conflictReasons(ctx, conflicts)
	if len(conflicts.Refused) == 0 {
		files := make([]conflictEditorFile, 0, len(conflicts.Files))
		for _, file := range conflicts.Files {
			files = append(files, conflictEditorFile{Path: file.Path, Segments: file.Segments, Config: getCodeEditorConfigByEditorconfig(ctx, file.Path)})
		}
		ctx.Data["ConflictEditorFiles"] = files
	}
	ctx.HTML(http.StatusOK, tplPullConflicts)
}

// ResolvePullConflicts commits the merge with the files the user resolved
func ResolvePullConflicts(ctx *context.Context) {
	issue, ok := getConflictingPull(ctx)
	if !ok {
		return
	}
	// JSON escapes can make the files larger than they are
	body := http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4*setting.UI.MaxDisplayFileSize+64*1024)
	var req resolveConflictsRequest
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		ctx.JSONErrorAuto(pull_service.ErrConflictsIncomplete)
		return
	}
	pull := issue.PullRequest
	opts := pull_service.ResolveConflictsOptions{
		HeadCommitID: req.HeadCommitID,
		BaseCommitID: req.BaseCommitID,
		Files:        make(map[string]string, len(req.Files)),
		Message:      fmt.Sprintf("Merge branch '%s' into %s", pull.BaseBranch, pull.HeadBranch),
	}
	for _, file := range req.Files {
		opts.Files[file.Path] = file.Content
	}
	err := pull_service.ResolveConflicts(pull, ctx.Doer, opts)
	if errors.Is(err, pull_service.ErrConflictsMoved) {
		ctx.JSONError(ctx.Tr("repo.pulls.conflicts.moved", issue.Link()+"/conflicts"))
		return
	} else if err != nil {
		editorHandleFileOperationError(ctx, pull.HeadBranch, err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.pulls.conflicts.resolved", pull.BaseBranch, pull.HeadBranch))
	ctx.JSONRedirect(issue.Link())
}

func prepareCompareConflicts(ctx *context.Context, cpi *comparePageInfoType) {
	if ctx.Data["CanCreatePullRequest"] != true || ctx.Data["HasPullRequest"] == true || cpi.nothingToCompare {
		return
	}
	ci := cpi.compareInfo
	conflicted, files, err := pull_service.ConflictedFilesBetween(ctx, ci.HeadRepo, ci.BaseCommitID, ci.HeadCommitID)
	if err != nil {
		log.Error("ConflictedFilesBetween: %v", err) // the pull request runs the check again
		return
	}
	ctx.Data["CompareHasConflicts"] = conflicted
	ctx.Data["CompareConflictedFiles"] = files
}

type pullApprover struct {
	Name      string
	Link      string // empty for a team
	Requested bool
	AskURL    string // empty if the viewer can't ask
}

func (prInfo *pullRequestViewInfo) prepareMergeBoxApprovers(ctx *context.Context, missing pull_service.MissingReviews) {
	if !ctx.IsSigned || missing == (pull_service.MissingReviews{}) {
		return
	}
	issue, repo := prInfo.issue, ctx.Repo.Repository
	canChoose := issue_service.CanDoerChangeReviewRequests(ctx, ctx.Doer, ctx.Repo.Permission, repo, issue.PosterID)
	approvers, err := pull_service.SuggestApprovers(ctx, prInfo.ProtectedBranchRule, issue.PullRequest, ctx.Doer, canChoose, prInfo.CompareInfo.HeadCommitID, missing)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	for _, approver := range approvers {
		item := pullApprover{Requested: approver.Requested}
		var itemID int64
		if approver.Team != nil {
			item.Name, itemID = repo.OwnerName+"/"+approver.Team.Name, -approver.Team.ID // the endpoint takes teams as negative IDs
		} else {
			item.Name, item.Link, itemID = approver.User.GetDisplayName(), approver.User.HomeLink(), approver.User.ID
		}
		if canChoose && !approver.Requested && itemID != ctx.Doer.ID {
			item.AskURL = fmt.Sprintf("%s/issues/request_review?action=attach&issue_ids=%d&id=%d", ctx.Repo.RepoLink, issue.ID, itemID)
		}
		prInfo.MergeBoxData.Approvers = append(prInfo.MergeBoxData.Approvers, item)
	}
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	"fmt"
	"path/filepath"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	branchroom_service "gitea.dev/services/branchroom"
	pull_service "gitea.dev/services/pull"
)

// publishesPrivateWork reports whether this push is a private pull request on its way out. It must meet the branch rule as a
// merge would, and is refused otherwise, even for people who may push.
func publishesPrivateWork(ctx *preReceiveContext, branchName, oldCommitID, newCommitID string) (bool, error) {
	if !setting.Branchroom.PrivateAreas || ctx.IsWiki || ctx.PullRequestID != 0 {
		return false, nil
	}
	publication, err := branchroom_service.PublicationInFlight(ctx, ctx.Repo.ID, ctx.Doer.ID, branchName, newCommitID)
	if err != nil || publication == nil {
		return false, err
	}
	pr, err := issues_model.GetPullRequestByID(ctx, publication.PullID)
	if err != nil {
		return false, fmt.Errorf("publishesPrivateWork: %w", err)
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return false, err
	}
	needs, err := pull_service.PublicationNeeds(ctx, ctx.Repo, pr, ctx.Doer, publication.HeadSHA, publication.TargetSHA, newCommitID)
	if err != nil {
		return false, err
	}
	_, _, problem, err := pull_service.PublicationChecks(ctx, ctx.Repo, pr.BaseRepoID, branchName, newCommitID)
	if err != nil {
		return false, err
	}
	area, err := branchroom_model.GetAreaByHiddenRepoID(ctx, pr.BaseRepoID)
	if err != nil {
		return false, fmt.Errorf("publishesPrivateWork: %w", err)
	}
	role, err := branchroom_model.GetAreaRole(ctx, area.ScopeID, ctx.Doer.ID, timeutil.TimeStampNow())
	if err != nil {
		return false, fmt.Errorf("publishesPrivateWork: %w", err)
	}
	// the default branch may have changed since the commit was made, the needs of that one say nothing about this
	if len(needs) > 0 || problem != "" || ctx.Repo.IsArchived || pr.Issue.IsClosed || role != branchroom_model.AreaRolePublish || branchName != ctx.Repo.DefaultBranch || pr.BaseBranch != branchName || publication.TargetSHA != oldCommitID {
		return false, util.NewPermissionDeniedErrorf("Something changed while this was being published. Look at the private pull request again.")
	}
	return true, nil
}

func checkPrivateArea(ctx *preReceiveContext, oldCommitID, newCommitID string, refFullName git.RefName) error {
	if ctx.IsWiki || git.IsEmptyObjectID(newCommitID) {
		return nil
	}
	if refFullName.IsBranch() {
		if err := branchroom_service.CheckPrivateBranchName(ctx, ctx.Repo, refFullName.BranchName(), git.IsEmptyObjectID(oldCommitID)); err != nil {
			return err
		}
	} else if ctx.Repo.IsPrivateArea() && (refFullName.IsTag() || refFullName.IsFor()) {
		if err := branchroom_service.CheckPrivateBranchName(ctx, ctx.Repo, refFullName.String(), true); err != nil {
			return err
		}
	}
	objectDirs := []string{filepath.Join(gitrepo.RepoLocalPath(ctx.Repo), "objects")}
	if ctx.GitObjectDirectory != "" {
		objectDirs = append(objectDirs, ctx.GitObjectDirectory) // the quarantined objects of this push
	}
	return branchroom_service.CheckPrivatePush(ctx, ctx.Doer, ctx.Repo, refFullName.String(), newCommitID, objectDirs)
}

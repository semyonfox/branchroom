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
	branchroom_service "gitea.dev/services/branchroom"
	pull_service "gitea.dev/services/pull"
)

// publishesPrivateWork reports whether this push is a private pull request that meets the branch rule as a merge would
func publishesPrivateWork(ctx *preReceiveContext, branchName, oldCommitID, newCommitID string) (bool, error) {
	if !setting.Branchroom.PrivateAreas || ctx.IsWiki || ctx.PullRequestID != 0 {
		return false, nil
	}
	publication, err := branchroom_model.GetAreaPublicationInFlight(ctx, ctx.Repo.ID, ctx.Doer.ID, branchName, newCommitID)
	if err != nil || publication == nil || publication.TargetSHA != oldCommitID {
		return false, err
	}
	pr, err := issues_model.GetPullRequestByID(ctx, publication.PullID)
	if err != nil {
		return false, fmt.Errorf("publishesPrivateWork: %w", err)
	}
	if pr.BaseBranch != branchName { // the default branch changed since the commit was made, its rule says nothing about this one
		return false, nil
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return false, err
	}
	needs, err := pull_service.PublicationNeeds(ctx, ctx.Repo, pr, ctx.Doer, publication.HeadSHA, publication.TargetSHA, newCommitID)
	return err == nil && len(needs) == 0, err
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

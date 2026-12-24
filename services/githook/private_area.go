// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	"path/filepath"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	branchroom_service "gitea.dev/services/branchroom"
)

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

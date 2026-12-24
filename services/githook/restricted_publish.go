// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	"fmt"
	"path/filepath"

	audit_model "gitea.dev/models/audit"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	branchroom_service "gitea.dev/services/branchroom"
)

// checkRestrictedPublish refuses commits that already exist in a restricted workspace of the repository or of a repository it was forked from.
// Ordinary Write would otherwise let a contractor copy embargoed work into the public repository under any ref,
// or into a fork, from which a pull request copies it into the base repository without running its hooks.
// Admins of the repository holding the workspace may publish, and both outcomes are audited.
func checkRestrictedPublish(ctx *preReceiveContext, newCommitID string, refFullName git.RefName) error {
	repo := ctx.Repo
	objectDirs := []string{filepath.Join(gitrepo.RepoLocalPath(repo), "objects")}
	if ctx.GitObjectDirectory != "" {
		objectDirs = append(objectDirs, ctx.GitObjectDirectory) // the quarantined objects of this push
	}
	sources, err := branchroom_service.FindRestrictedSources(ctx, repo, newCommitID, objectDirs)
	if err != nil {
		return fmt.Errorf("Unable to check restricted workspaces for %s in %s: %v", refFullName, repo.FullName(), err)
	}
	for _, source := range sources {
		permission := ctx.Permission
		if source.Repo.ID != repo.ID {
			permission, err = access_model.GetDoerRepoPermission(ctx, source.Repo, ctx.Doer)
			if err != nil {
				return fmt.Errorf("Unable to check repository permission for %s: %v", source.Repo.FullName(), err)
			}
		}
		allowed := permission.IsAdmin()
		if err := branchroom_service.RecordPublicPushOfRestrictedWork(ctx, source.Scope, ctx.Doer, refFullName.String(), allowed); err != nil {
			log.Error("record restricted publish decision for %s: %v", source.Repo.FullName(), err)
		}
		audit.RecordAs(ctx, ctx.Doer, util.Iif(allowed, audit_model.RepositoryRestrictedPublished, audit_model.RepositoryRestrictedRefused), source.Repo,
			"ref", refFullName.String(), "workspace", source.Scope.Name)
		if allowed {
			continue
		}
		if source.Repo.ID == repo.ID {
			return util.NewPermissionDeniedErrorf("This push carries commits from the restricted workspace %q. Only repository administrators can publish restricted work. Push to the restricted clone URL instead.", source.Scope.Name)
		}
		return util.NewPermissionDeniedErrorf("This push carries commits from a restricted workspace in a base repository. Only administrators of that repository can publish restricted work.")
	}
	return nil
}

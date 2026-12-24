// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"fmt"

	branchroom_model "gitea.dev/models/branchroom"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/util"
	branchroom_service "gitea.dev/services/branchroom"
)

var errPrivateAreaStays = util.NewPermissionDeniedErrorf("a private area can't be copied, moved or made public")

// deletePrivateAreas removes the hidden repositories first, so a failure never leaves one without its public repository.
func deletePrivateAreas(ctx context.Context, repoID int64) error {
	areas, err := branchroom_model.FindAreasByRepoID(ctx, repoID)
	if err != nil {
		return err
	}
	if len(areas) == 0 {
		return nil
	}
	parent, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return err
	}
	if err := branchroom_service.CheckRepositoryWorkspaceRetention(ctx, repoID); err != nil {
		return err
	}
	// check every mapping first, each deletion commits separately
	for _, area := range areas {
		hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
		if err != nil {
			return err
		}
		scope, err := branchroom_model.GetScopeByID(ctx, area.ScopeID)
		if err != nil {
			return err
		}
		if parent.IsPrivateArea() || !hidden.IsPrivateArea() || scope.RepoID != hidden.ID {
			return fmt.Errorf("deletePrivateAreas: inconsistent repository mapping for area %d", area.ID)
		}
		if err := branchroom_service.CheckRepositoryWorkspaceRetention(ctx, hidden.ID); err != nil {
			return err
		}
	}
	for _, area := range areas {
		if err := DeleteRepositoryDirectly(ctx, area.HiddenRepoID); err != nil {
			return fmt.Errorf("deletePrivateAreas: %w", err)
		}
	}
	return nil
}

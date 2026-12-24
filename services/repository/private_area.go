// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"fmt"

	branchroom_model "gitea.dev/models/branchroom"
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
	if len(areas) > 0 {
		if err := branchroom_service.CheckRepositoryWorkspaceRetention(ctx, repoID); err != nil {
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

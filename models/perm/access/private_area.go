// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package access

import (
	"context"
	"errors"

	branchroom_model "gitea.dev/models/branchroom"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// privateAreaPermission ignores ownership, teams and collaborators: only a live grant and read access to
// the public repository's code open a hidden repository, and only site administrators may administer one.
func privateAreaPermission(ctx context.Context, repo *repo_model.Repository, user *user_model.User, perm Permission) (Permission, error) {
	if user == nil || user.ID <= 0 {
		return perm, nil
	}
	if user.IsAdmin {
		perm.AccessMode = perm_model.AccessModeOwner
		return perm, nil
	}
	if !setting.Branchroom.PrivateAreas {
		return perm, nil
	}
	area, err := branchroom_model.GetAreaByHiddenRepoID(ctx, repo.ID)
	if errors.Is(err, util.ErrNotExist) {
		return perm, nil
	} else if err != nil {
		return perm, err
	}
	role, err := branchroom_model.GetAreaRole(ctx, area.ScopeID, user.ID, timeutil.TimeStampNow())
	if err != nil || role == "" {
		return perm, err
	}
	parent, err := repo_model.GetRepositoryByID(ctx, area.RepoID)
	if err != nil {
		return perm, err
	}
	parentPerm, err := GetIndividualUserRepoPermission(ctx, parent, user)
	if err != nil || !parentPerm.CanRead(unit.TypeCode) {
		return perm, err
	}
	perm.isCollaborator = true
	perm.AccessMode = perm_model.AccessModeRead
	if role.CanWrite() {
		perm.AccessMode = perm_model.AccessModeWrite
	}
	return perm, nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package packages

import (
	"context"

	packages_model "gitea.dev/models/packages"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
)

// SetPackageClosed decides whether a package linked to a private repository is closed to people who can't read it
func SetPackageClosed(ctx context.Context, pkg *packages_model.Package, closed bool, doer *user_model.User) error {
	state, err := packages_model.GetVisibilityState(ctx, pkg)
	if err != nil {
		return err
	}
	if state == packages_model.VisibilityOwner {
		return util.ErrInvalidArgument
	}
	if !canDoerManagePackage(ctx, pkg, doer) {
		return util.ErrPermissionDenied
	}
	return packages_model.SetPackageClosed(ctx, pkg, closed)
}

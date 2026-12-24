// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package packages

import (
	"context"

	packages_model "gitea.dev/models/packages"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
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
	return auditVisibility(ctx, pkg, doer, func() error {
		return packages_model.SetPackageClosed(ctx, pkg, closed)
	})
}

// auditVisibility records a change that opens or closes the package, linking it to a repository can do that too
func auditVisibility(ctx context.Context, pkg *packages_model.Package, doer *user_model.User, change func() error) error {
	before, err := packages_model.GetVisibilityState(ctx, pkg)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	after, err := packages_model.GetVisibilityState(ctx, pkg)
	closed := after == packages_model.VisibilityClosed
	if err != nil || closed == (before == packages_model.VisibilityClosed) {
		return err
	}
	audit.RecordScopedByID(audit.WithDoer(ctx, doer), pkg.OwnerID, 0, audit.PackageVisibility, "package", pkg.Name, "visibility", util.Iif(closed, "closed", "open"))
	return nil
}

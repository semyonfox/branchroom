// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package context

import (
	"cmp"
	"net/http"
	"strings"

	"gitea.dev/models/organization"
	packages_model "gitea.dev/models/packages"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
)

// Package contains owner, access mode and optional the package descriptor
type Package struct {
	Owner      *user_model.User
	AccessMode perm.AccessMode
	Descriptor *packages_model.PackageDescriptor
}

type packageAssignmentCtx struct {
	*Base
	Doer        *user_model.User
	ContextUser *user_model.User
}

// PackageAssignment returns a middleware to handle Context.Package assignment
func PackageAssignment() func(ctx *Context) {
	return PackageAssignmentForType("")
}

// PackageAssignmentForType supplies the authorization type for native registry routes.
func PackageAssignmentForType(packageType packages_model.Type) func(ctx *Context) {
	return func(ctx *Context) {
		paCtx := &packageAssignmentCtx{Base: ctx.Base, Doer: ctx.Doer, ContextUser: ctx.ContextUser}
		ctx.Package = packageAssignment(paCtx, packageType, ctx.ServerErrorAuto)
	}
}

// PackageAssignmentAPI returns a middleware to handle Context.Package assignment
func PackageAssignmentAPI() func(ctx *APIContext) {
	return func(ctx *APIContext) {
		paCtx := &packageAssignmentCtx{Base: ctx.Base, Doer: ctx.Doer, ContextUser: ctx.ContextUser}
		ctx.Package = packageAssignment(paCtx, "", ctx.APIErrorAuto)
	}
}

func packageAssignment(ctx *packageAssignmentCtx, packageType packages_model.Type, errCb func(error)) *Package {
	accessMode, visibilityOnly, err := determineAccessMode(ctx.Base, ctx.ContextUser, ctx.Doer)
	if err != nil {
		errCb(err)
		return nil
	}

	pkg := &Package{Owner: ctx.ContextUser}
	limitedToken := len(user_model.GetDoerRepositoryIDs(ctx.Doer)) > 0
	if accessMode < perm.AccessModeRead && !limitedToken {
		return pkg
	}
	if err := hideClosedPackages(ctx); err != nil {
		errCb(err)
		return nil
	}
	routeType, name, version := packages_model.Type(ctx.PathParam("type")), ctx.PathParam("name"), ctx.PathParam("version")
	if limitedToken {
		routeType, name, version = nativeRoutePackage(ctx, routeType, name, version)
	}
	packageType = cmp.Or(packageType, routeType)
	var descriptor *packages_model.PackageDescriptor
	if routeType != "" && name != "" {
		descriptor, err = loadPackageDescriptor(ctx, routeType, name, version)
		if err != nil {
			errCb(err)
			return pkg
		}
		packageType = descriptor.Package.Type // the "all" route type matches any type
	}
	// a token limited to repositories only reaches packages linked to one of them
	if limitedToken && (accessMode < perm.AccessModeRead || descriptor == nil || !user_model.DoerTokenAllowsRepositoryID(ctx.Doer, descriptor.Package.RepoID)) {
		errCb(util.NewNotExistErrorf("package not found"))
		return nil
	}
	// terraform state can contain credentials, owner visibility or a public-only token must not grant access to it
	if packageType == packages_model.TypeTerraformState && (visibilityOnly || user_model.IsPublicOnlyDoer(ctx.Doer)) {
		return pkg
	}
	pkg.AccessMode, pkg.Descriptor = accessMode, descriptor
	return pkg
}

// hideClosedPackages applies the access rules of private repositories to the packages linked to them
func hideClosedPackages(ctx *packageAssignmentCtx) error {
	var jobRepoIDs []int64
	if taskID, ok := user_model.GetActionsUserTaskID(ctx.Doer); ok {
		ids, err := packages_model.GetClosedPackageRepoIDs(ctx, ctx.ContextUser.ID)
		if err != nil {
			return err
		}
		for _, id := range ids {
			repo, err := repo_model.GetRepositoryByID(ctx, id)
			if err != nil {
				return err
			}
			permission, err := access_model.GetActionsUserRepoPermission(ctx, repo, ctx.Doer, taskID)
			if err != nil {
				return err
			}
			if permission.CanRead(unit.TypePackages) || permission.CanRead(unit.TypeCode) {
				jobRepoIDs = append(jobRepoIDs, id)
			}
		}
	}
	packages_model.HidePackagesFrom(ctx, ctx.Doer, jobRepoIDs)
	return nil
}

// nativeRoutePackage names the package of a registry route, which has no generic path parameters for it
func nativeRoutePackage(ctx *packageAssignmentCtx, packageType packages_model.Type, name, version string) (packages_model.Type, string, string) {
	if packageType == "" {
		path := strings.TrimPrefix(ctx.Req.URL.Path, setting.AppSubURL)
		if rest, ok := strings.CutPrefix(path, "/api/packages/"+ctx.PathParam("username")+"/"); ok {
			routeType, _, _ := strings.Cut(rest, "/")
			packageType = packages_model.Type(routeType)
		}
		if strings.HasPrefix(path, "/v2/") {
			packageType, name = packages_model.TypeContainer, ctx.PathParam("image")
		}
		name = cmp.Or(name, ctx.PathParam("packagename"), ctx.PathParam("package"))
	}
	return packageType, name, cmp.Or(version, ctx.PathParam("packageversion"))
}

func loadPackageDescriptor(ctx *packageAssignmentCtx, packageType packages_model.Type, name, version string) (*packages_model.PackageDescriptor, error) {
	if version != "" {
		pv, err := packages_model.GetVersionByNameAndVersion(ctx, ctx.ContextUser.ID, packageType, name, version)
		if err != nil {
			return nil, err
		}
		return packages_model.GetPackageDescriptor(ctx, pv)
	}
	p, err := packages_model.GetPackageByName(ctx, ctx.ContextUser.ID, packageType, name)
	if err != nil {
		return nil, err
	}
	return &packages_model.PackageDescriptor{Package: p, Owner: ctx.ContextUser}, nil
}

func determineAccessMode(ctx *Base, pkgOwner, doer *user_model.User) (accessMode perm.AccessMode, visibilityOnly bool, err error) {
	if pkgOwner.ID <= 0 || !user_model.DoerTokenAllowsOwner(doer, pkgOwner) { // System users own no packages.
		return perm.AccessModeNone, false, nil
	}
	if user_model.DoerIsSiteAdminFullAccess(doer) {
		return perm.AccessModeOwner, false, nil
	}

	signedIn := doer != nil && !doer.IsGhost()
	if setting.Service.RequireSignInViewStrict && !signedIn {
		return perm.AccessModeNone, false, nil
	}

	if signedIn && (!doer.IsActive || doer.ProhibitLogin) {
		return perm.AccessModeNone, false, nil
	}

	// TODO: ActionUser permission check
	if !pkgOwner.IsOrganization() {
		if signedIn && doer.ID == pkgOwner.ID {
			return perm.AccessModeOwner, false, nil
		}
		if pkgOwner.Visibility.IsPublic() || (signedIn && pkgOwner.Visibility.IsLimited() && !doer.IsRestricted) {
			return perm.AccessModeRead, true, nil
		}
		return perm.AccessModeNone, false, nil
	}

	if signedIn {
		accessMode, err = organization.OrgFromUser(pkgOwner).GetOrgUserMaxAuthorizeLevel(ctx, doer.ID)
		if err != nil {
			return accessMode, false, err
		}
		if accessMode < perm.AccessModeWrite {
			teams, err := organization.GetUserOrgTeams(ctx, pkgOwner.ID, doer.ID)
			if err != nil {
				return accessMode, false, err
			}
			for _, team := range teams {
				accessMode = max(accessMode, team.UnitAccessMode(ctx, unit.TypePackages))
			}
		}
	}
	if accessMode == perm.AccessModeNone && organization.HasOrgOrUserVisible(ctx, pkgOwner, doer) {
		return perm.AccessModeRead, true, nil
	}

	return accessMode, false, nil
}

// PackageContexter initializes a package context for a request.
func PackageContexter() func(next http.Handler) http.Handler {
	renderer := templates.PageRenderer()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
			base := NewBaseContext(resp, req)
			// FIXME: web Context is still needed when rendering 500 page in a package handler
			// It should be refactored to use new error handling mechanisms
			ctx := NewWebContext(base, renderer, nil)
			next.ServeHTTP(ctx.Resp, ctx.Req)
		})
	}
}

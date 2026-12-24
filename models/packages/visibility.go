// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package packages

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"

	"xorm.io/builder"
)

// PackageVisibility overrides who can see a package. Without a row a package linked to a private repository
// is closed to people who can't read that repository, and any other package follows its owner.
type PackageVisibility struct {
	PackageID int64 `xorm:"pk"`
	Closed    bool  `xorm:"NOT NULL DEFAULT false"` // true: linked to nothing and still closed, false: open although its repository is private
}

func init() {
	db.RegisterModel(new(PackageVisibility))
}

func (PackageVisibility) TableName() string { return "branchroom_package_visibility" }

type hiddenPackagesKey struct{}

type contextValueSetter interface {
	SetContextValue(k, v any)
}

// closedCond matches packages that need more than access to their owner
func closedCond() builder.Cond {
	rows := func(closed bool) *builder.Builder {
		return builder.Select("package_id").From("branchroom_package_visibility").Where(builder.Eq{"closed": closed})
	}
	return builder.In("package.repo_id", builder.Select("id").From("repository").Where(builder.Eq{"is_private": true})).
		And(builder.NotIn("package.id", rows(false))).
		Or(builder.In("package.id", rows(true)))
}

// visibleCond leaves out the closed packages the doer can neither manage nor read through the linked repository
func visibleCond(doer *user_model.User, readableRepoIDs []int64) builder.Cond {
	if user_model.DoerIsSiteAdminFullAccess(doer) {
		return builder.NewCond()
	}
	if doer.IsGhost() {
		doer = nil
	}
	readable := repo_model.UnitReadableRepositoryCondition(doer, unit.TypePackages).Or(repo_model.UnitReadableRepositoryCondition(doer, unit.TypeCode))
	allowed := builder.In("package.repo_id", builder.Select("`repository`.id").From("repository").Where(readable))
	if len(readableRepoIDs) > 0 {
		allowed = allowed.Or(builder.In("package.repo_id", readableRepoIDs))
	}
	if user_model.DoerCanViewPrivate(doer) {
		writeTeams := builder.Select("team_user.org_id").From("team_user").
			InnerJoin("team", "team.id = team_user.team_id").
			LeftJoin("team_unit", "team_unit.team_id = team.id").
			Where(builder.Eq{"team_user.uid": doer.ID}.And(
				builder.Gte{"team.authorize": int(perm.AccessModeWrite)}.
					Or(builder.Eq{"team_unit.type": unit.TypePackages}.And(builder.Gte{"team_unit.access_mode": int(perm.AccessModeWrite)})),
			))
		allowed = allowed.Or(builder.Eq{"package.owner_id": doer.ID}).Or(builder.In("package.owner_id", writeTeams))
	}
	hidden := builder.Select("package.id").From("package").Where(closedCond().And(builder.Not{allowed}))
	return builder.NotIn("package.id", hidden)
}

// HidePackagesFrom makes every package lookup of this request leave out the packages the doer can't read.
// readableRepoIDs are repositories the doer reads by other means than user access, like a job token.
func HidePackagesFrom(ctx contextValueSetter, doer *user_model.User, readableRepoIDs []int64) {
	ctx.SetContextValue(hiddenPackagesKey{}, visibleCond(doer, readableRepoIDs))
}

// VisibleCond is empty unless HidePackagesFrom was called for the request
func VisibleCond(ctx context.Context) builder.Cond {
	if cond, ok := ctx.Value(hiddenPackagesKey{}).(builder.Cond); ok {
		return cond
	}
	return builder.NewCond()
}

// VisibleToCond is VisibleCond for lookups that aren't about one owner
func VisibleToCond(doer *user_model.User) builder.Cond {
	return visibleCond(doer, nil)
}

func visibleFilesCond(ctx context.Context) builder.Cond {
	cond := VisibleCond(ctx)
	if !cond.IsValid() {
		return cond
	}
	return builder.In("package_file.version_id", builder.Select("package_version.id").From("package_version").
		InnerJoin("package", "package.id = package_version.package_id").Where(cond))
}

// HasHiddenPackages tells whether the owner has packages of the type that this request can't see
func HasHiddenPackages(ctx context.Context, ownerID int64, packageType Type) (bool, error) {
	cond := VisibleCond(ctx)
	if !cond.IsValid() {
		return false, nil
	}
	return db.GetEngine(ctx).Table("package").
		Where(builder.Eq{"package.owner_id": ownerID, "package.type": packageType}.And(builder.Not{cond})).
		Exist()
}

// GetClosedPackageRepoIDs returns the repositories that decide who can read the owner's closed packages
func GetClosedPackageRepoIDs(ctx context.Context, ownerID int64) (ids []int64, err error) {
	return ids, db.GetEngine(ctx).Table("package").Distinct("package.repo_id").
		Where(builder.Eq{"package.owner_id": ownerID}.And(builder.Neq{"package.repo_id": 0}, closedCond())).
		Find(&ids)
}

// VisibilityState is how a package's visibility differs from its owner's
type VisibilityState string

const (
	VisibilityOwner  VisibilityState = ""       // everyone who can see the owner
	VisibilityClosed VisibilityState = "closed" // people who can read the private repository or manage the owner's packages
	VisibilityOpen   VisibilityState = "open"   // everyone who can see the owner, although the repository is private
)

func GetVisibilityState(ctx context.Context, p *Package) (VisibilityState, error) {
	closed, err := db.GetEngine(ctx).Table("package").Where(builder.Eq{"package.id": p.ID}.And(closedCond())).Exist()
	if err != nil {
		return "", err
	}
	if closed {
		return VisibilityClosed, nil
	}
	open, err := db.GetEngine(ctx).Table("package").
		Where(builder.Eq{"package.id": p.ID}.And(builder.In("package.repo_id", builder.Select("id").From("repository").Where(builder.Eq{"is_private": true})))).Exist()
	if err != nil || !open {
		return VisibilityOwner, err
	}
	return VisibilityOpen, nil
}

// SetPackageClosed only changes packages that are or can be closed, the others follow their owner
func SetPackageClosed(ctx context.Context, p *Package, closed bool) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := deletePackageVisibility(ctx, p.ID); err != nil {
			return err
		}
		if closed == (p.RepoID != 0) {
			return nil // the default for this package
		}
		return db.Insert(ctx, &PackageVisibility{PackageID: p.ID, Closed: closed})
	})
}

func deletePackageVisibility(ctx context.Context, packageID int64) error {
	_, err := db.GetEngine(ctx).ID(packageID).Delete(new(PackageVisibility))
	return err
}

// KeepPackagesClosed is for a repository that is about to be deleted, afterwards nothing tells that it was private
func KeepPackagesClosed(ctx context.Context, repoID int64) error {
	return keepClosedWithoutRepository(ctx, builder.Eq{"package.repo_id": repoID})
}

// keepClosedWithoutRepository stops closed packages from opening up when their link goes away
func keepClosedWithoutRepository(ctx context.Context, cond builder.Cond) error {
	var ids []int64
	if err := db.GetEngine(ctx).Table("package").Cols("package.id").Where(cond.And(closedCond())).Find(&ids); err != nil {
		return err
	}
	for _, id := range ids {
		if err := deletePackageVisibility(ctx, id); err != nil {
			return err
		}
		if err := db.Insert(ctx, &PackageVisibility{PackageID: id, Closed: true}); err != nil {
			return err
		}
	}
	return nil
}

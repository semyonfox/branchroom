// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	branchroom_model "gitea.dev/models/branchroom"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// PrivateAreaOwner is the reserved account that owns the hidden repositories behind private areas.
const PrivateAreaOwner = "cearta-private"

// IsPrivateArea reports whether this is the hidden store of a private area.
func (repo *Repository) IsPrivateArea() bool {
	return repo.OwnerName == PrivateAreaOwner
}

// limitPrivateAreas narrows cond so that a hidden repository needs a live grant and access to its public repository.
func limitPrivateAreas(user *user_model.User, cond builder.Cond) builder.Cond {
	if user == nil || user.ID <= 0 || !setting.Branchroom.PrivateAreas {
		return cond.And(notPrivateAreaCond())
	}
	now := timeutil.TimeStampNow()
	granted := builder.Select("branchroom_area.hidden_repo_id").From("branchroom_area").
		InnerJoin("branchroom_grant", "branchroom_grant.scope_id = branchroom_area.scope_id").
		Where(builder.Eq{
			"branchroom_grant.subject_type": string(branchroom_model.SubjectTypeUser),
			"branchroom_grant.subject_id":   user.ID,
			"branchroom_grant.action":       string(branchroom_model.ActionReadSource),
			"branchroom_grant.revoked_unix": 0,
		}.And(
			builder.Lte{"branchroom_grant.not_before_unix": now},
			builder.Eq{"branchroom_grant.expires_unix": 0}.Or(builder.Gt{"branchroom_grant.expires_unix": now}),
			builder.In("branchroom_area.repo_id", builder.Select("id").From("repository").Where(cond.And(notPrivateAreaCond()))),
		))
	return cond.And(notPrivateAreaCond().Or(builder.In("`repository`.id", granted)))
}

func notPrivateAreaCond() builder.Cond {
	return builder.NotIn("`repository`.id", builder.Select("hidden_repo_id").From("branchroom_area"))
}

// PrivateAreaInfo is what the pages of a hidden repository show instead of its generated name.
type PrivateAreaInfo struct {
	*branchroom_model.Area
	Parent *Repository
}

// Publishes reports whether baseBranch is the copy of the public branch, which takes no merges.
func (area *PrivateAreaInfo) Publishes(baseBranch string) bool {
	return area.Kind == branchroom_model.AreaKindBranch && baseBranch == area.Parent.DefaultBranch
}

// PrivateArea returns nil for an ordinary repository.
func (repo *Repository) PrivateArea(ctx context.Context) (*PrivateAreaInfo, error) {
	if !repo.IsPrivateArea() {
		return nil, nil //nolint:nilnil // templates test for it
	}
	area, err := branchroom_model.GetAreaByHiddenRepoID(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	parent, err := GetRepositoryByID(ctx, area.RepoID)
	if err != nil {
		return nil, err
	}
	return &PrivateAreaInfo{Area: area, Parent: parent}, nil
}

// RulesRepo is the repository whose branch rules, people and teams decide what a review here counts for.
// A private area has none of its own, its work ends up in the public repository.
func (repo *Repository) RulesRepo(ctx context.Context) (*Repository, error) {
	area, err := repo.PrivateArea(ctx)
	if err != nil || area == nil {
		return repo, err
	}
	return area.Parent, nil
}

// ShownName is the full name, or for a private area the public repository and the name people gave the area.
func (repo *Repository) ShownName(ctx context.Context) (string, error) {
	area, err := repo.PrivateArea(ctx)
	if err != nil || area == nil {
		return repo.FullName(), err
	}
	return area.Parent.FullName() + " / " + area.Name, nil
}

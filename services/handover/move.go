// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package handover gives the repositories of someone who is gone to someone who carries on
package handover

import (
	"context"
	"errors"
	"fmt"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	packages_model "gitea.dev/models/packages"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	repo_service "gitea.dev/services/repository"

	"xorm.io/builder"
)

var ErrInvalidReceiver = util.NewInvalidArgumentErrorf("repositories can only go to an active person or an organisation with an active owner")

// SoleOrganization has nobody else in its owners team
type SoleOrganization struct {
	*organization.Organization
	NumRepos int64
}

// Holdings is everything that disappears when an account is purged
type Holdings struct {
	Repos         repo_model.RepositoryList
	Workspaces    map[int64]int
	Organizations []*SoleOrganization
	Packages      int64
}

func (h *Holdings) IsEmpty() bool {
	return len(h.Repos) == 0 && len(h.Organizations) == 0 && h.Packages == 0
}

func findRepos(ctx context.Context, ownerID int64) (repos repo_model.RepositoryList, err error) {
	err = db.GetEngine(ctx).Where("owner_id = ?", ownerID).OrderBy("lower_name").Find(&repos)
	return repos, err
}

func FindHoldings(ctx context.Context, u *user_model.User) (*Holdings, error) {
	repos, err := findRepos(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	h := &Holdings{Repos: repos}
	repoIDs := make([]int64, 0, len(repos))
	for _, repo := range repos {
		repoIDs = append(repoIDs, repo.ID)
	}
	if h.Workspaces, err = branchroom_model.CountLiveWorkspaces(ctx, repoIDs...); err != nil {
		return nil, err
	}
	if h.Organizations, err = findSoleOrganizations(ctx, u); err != nil {
		return nil, err
	}
	h.Packages, err = db.GetEngine(ctx).Where("owner_id = ?", u.ID).Count(new(packages_model.Package))
	return h, err
}

func findSoleOrganizations(ctx context.Context, u *user_model.User) (sole []*SoleOrganization, err error) {
	orgs, err := organization.GetUserOrganizations(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	for _, org := range orgs {
		owners, err := org.GetOwnerTeam(ctx)
		if err != nil {
			return nil, fmt.Errorf("findSoleOrganizations %s: %w", org.Name, err)
		}
		if isOwner, err := organization.IsTeamMember(ctx, org.ID, owners.ID, u.ID); err != nil {
			return nil, err
		} else if !isOwner || owners.NumMembers > 1 {
			continue
		}
		count, err := repo_model.CountRepositories(ctx, repo_model.CountRepositoryOptions{OwnerID: org.ID})
		if err != nil {
			return nil, err
		}
		sole = append(sole, &SoleOrganization{org, count})
	}
	return sole, nil
}

func usableAccountCond() builder.Cond {
	return builder.Eq{"`user`.is_active": true, "`user`.prohibit_login": false, "`user`.type": user_model.UserTypeIndividual}
}

// CountUsableOwners counts the people in the owners team who can still sign in, leaving out exceptID
func CountUsableOwners(ctx context.Context, orgID, exceptID int64) (int64, error) {
	owners, err := organization.GetOwnerTeam(ctx, orgID)
	if err != nil {
		return 0, err
	}
	return db.GetEngine(ctx).Table("team_user").Join("INNER", "`user`", "`user`.id = team_user.uid").
		Where("team_user.team_id = ?", owners.ID).And("team_user.uid <> ?", exceptID).And(usableAccountCond()).Count()
}

// CanReceive reports whether someone other than the old owner answers for what u is given
func CanReceive(ctx context.Context, u, from *user_model.User) (bool, error) {
	if u.ID == from.ID {
		return false, nil
	}
	if u.IsOrganization() {
		count, err := CountUsableOwners(ctx, u.ID, from.ID)
		return count > 0, err
	}
	return u.IsIndividual() && u.IsActive && !u.ProhibitLogin, nil
}

// Reason is why a repository stayed. Its value ends a locale key
type Reason string

const (
	ReasonPrivate   Reason = "private"
	ReasonWorkspace Reason = "workspace"
	ReasonNameTaken Reason = "name_taken"
	ReasonBusy      Reason = "busy"
	ReasonFailed    Reason = "failed"
)

type LeftRepository struct {
	Repo   *repo_model.Repository
	Reason Reason
}

type MoveOptions struct {
	IncludePrivate   bool
	RetireWorkspaces bool
	// Check runs before every repository, an error stops the rest
	Check func(ctx context.Context) error
}

// MoveRepositories transfers the repositories of one account to another as the administrator doer. It can be repeated for what is left
func MoveRepositories(ctx context.Context, doer, from, to *user_model.User, opts MoveOptions) (moved int, left []LeftRepository, err error) {
	if !doer.IsAdmin {
		return 0, nil, util.ErrPermissionDenied
	}
	if ok, err := CanReceive(ctx, to, from); err != nil {
		return 0, nil, err
	} else if !ok {
		return 0, nil, ErrInvalidReceiver
	}
	repos, err := findRepos(ctx, from.ID)
	if err != nil {
		return 0, nil, err
	}
	for _, listed := range repos {
		if opts.Check != nil {
			if err := opts.Check(ctx); err != nil {
				return moved, left, err
			}
		}
		// earlier transfers took time, so what the list says may be out of date
		repo, err := repo_model.GetRepositoryByID(ctx, listed.ID)
		if errors.Is(err, util.ErrNotExist) || err == nil && repo.OwnerID != from.ID {
			continue
		} else if err != nil {
			return moved, left, err
		}
		reason, err := moveRepository(ctx, doer, from, to, repo, opts)
		if err != nil {
			return moved, left, err
		}
		if reason == "" {
			moved++
		} else {
			left = append(left, LeftRepository{listed, reason})
		}
	}
	return moved, left, nil
}

func moveRepository(ctx context.Context, doer, from, to *user_model.User, repo *repo_model.Repository, opts MoveOptions) (Reason, error) {
	if !opts.IncludePrivate && IsPrivate(from, repo) {
		return ReasonPrivate, nil
	}
	if !opts.RetireWorkspaces {
		workspaces, err := branchroom_model.CountLiveWorkspaces(ctx, repo.ID)
		if err != nil {
			return "", err
		}
		if len(workspaces) > 0 {
			return ReasonWorkspace, nil
		}
	}
	repo.Owner = from
	err := repo_service.StartRepositoryTransfer(ctx, doer, to, repo, nil)
	switch {
	case err == nil:
		return "", nil
	case repo_model.IsErrRepoAlreadyExist(err):
		return ReasonNameTaken, nil
	case repo_model.IsErrRepoTransferInProgress(err):
		return ReasonBusy, nil
	}
	log.Error("MoveRepositories %s/%s to %s: %v", from.Name, repo.Name, to.Name, err)
	return ReasonFailed, nil
}

// IsPrivate also counts a public repository that only signed-in people or members can see
func IsPrivate(owner *user_model.User, repo *repo_model.Repository) bool {
	return repo.IsPrivate || owner.Visibility != structs.VisibleTypePublic
}

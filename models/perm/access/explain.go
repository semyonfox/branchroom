// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package access

import (
	"context"

	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
)

// ReasonKind names one thing that gives a person access to a repository, or that keeps them out
type ReasonKind string

const (
	ReasonSiteAdmin    ReasonKind = "site_admin"
	ReasonOwner        ReasonKind = "owner"
	ReasonOwnerTeam    ReasonKind = "owner_team"
	ReasonTeam         ReasonKind = "team"
	ReasonCollaborator ReasonKind = "collaborator"
	ReasonPublic       ReasonKind = "public"
	ReasonPublicUnit   ReasonKind = "public_unit" // only some units are open to everyone
	ReasonUnknown      ReasonKind = "unknown"     // the reasons found do not add up to the real access

	ReasonNotGiven    ReasonKind = "not_given"
	ReasonRestricted  ReasonKind = "restricted"
	ReasonOwnerHidden ReasonKind = "owner_hidden"
)

type AccessReason struct { //nolint:revive // export stutter
	Kind     ReasonKind
	Mode     perm_model.AccessMode
	TeamName string
}

type UnitAccess struct {
	Unit *repo_model.RepoUnit
	Mode perm_model.AccessMode
}

// AccessExplanation is the access a person really has and what it comes from
type AccessExplanation struct { //nolint:revive // export stutter
	Mode         perm_model.AccessMode // the highest mode on any unit
	Units        []UnitAccess
	Reasons      []AccessReason
	CannotSignIn bool
}

// ExplainUserRepoPermission explains the decision of GetIndividualUserRepoPermission, a nil user is a visitor who isn't signed in.
// It never works out the access itself, so a mistake here shows up as an unknown reason and not as a wrong answer.
func ExplainUserRepoPermission(ctx context.Context, repo *repo_model.Repository, user *user_model.User) (*AccessExplanation, error) {
	perm, err := GetIndividualUserRepoPermission(ctx, repo, user)
	if err != nil {
		return nil, err
	}
	explained := &AccessExplanation{Mode: perm.AccessMode, CannotSignIn: user != nil && (!user.IsActive || user.ProhibitLogin)}
	publicUnitMode := perm_model.AccessModeNone
	for _, u := range perm.units {
		mode := perm.UnitAccessMode(u.Type)
		if mode >= perm_model.AccessModeRead {
			explained.Units = append(explained.Units, UnitAccess{Unit: u, Mode: mode})
		}
		explained.Mode = max(explained.Mode, mode)
		publicUnitMode = max(publicUnitMode, perm.anonymousAccessMode[u.Type], perm.everyoneAccessMode[u.Type])
	}

	add := func(kind ReasonKind, mode perm_model.AccessMode, teamName string) {
		if mode > perm_model.AccessModeNone {
			explained.Reasons = append(explained.Reasons, AccessReason{Kind: kind, Mode: mode, TeamName: teamName})
		}
	}
	ownerVisible := organization.HasOrgOrUserVisible(ctx, repo.Owner, user)
	if user != nil {
		if user.IsAdmin {
			add(ReasonSiteAdmin, perm_model.AccessModeOwner, "")
		}
		if user.ID == repo.OwnerID {
			add(ReasonOwner, perm_model.AccessModeOwner, "")
		}
		teams, err := organization.GetUserRepoTeams(ctx, repo.OwnerID, user.ID, repo.ID)
		if err != nil {
			return nil, err
		}
		for _, team := range teams {
			if team.IsOwnerTeam() {
				add(ReasonOwnerTeam, perm_model.AccessModeOwner, team.Name)
				continue
			}
			mode := team.AccessMode
			for _, u := range repo.Units {
				unitMode, _ := team.UnitAccessModeEx(ctx, u.Type)
				mode = max(mode, unitMode)
			}
			add(ReasonTeam, mode, team.Name)
		}
		collaboration, err := repo_model.GetCollaboration(ctx, repo.ID, user.ID)
		if err != nil {
			return nil, err
		}
		if collaboration != nil {
			add(ReasonCollaborator, collaboration.Mode, "")
		}
	}
	// a restricted account counts as a member of the public only where visitors can read too
	openToUser := !repo.IsPrivate && (user == nil || !user.IsRestricted || (repo.Owner.Visibility == structs.VisibleTypePublic && !setting.Service.RequireSignInViewStrict))
	if explained.Mode >= perm_model.AccessModeRead && ownerVisible && openToUser {
		add(ReasonPublic, perm_model.AccessModeRead, "")
	}
	add(ReasonPublicUnit, publicUnitMode, "")

	if explained.Mode == perm_model.AccessModeNone {
		kind := ReasonNotGiven
		if !ownerVisible {
			kind = ReasonOwnerHidden
		} else if !repo.IsPrivate && !openToUser {
			kind = ReasonRestricted
		}
		explained.Reasons = []AccessReason{{Kind: kind}}
		return explained, nil
	}
	accounted := perm_model.AccessModeNone
	for _, reason := range explained.Reasons {
		accounted = max(accounted, reason.Mode)
	}
	if accounted != explained.Mode {
		explained.Reasons = append(explained.Reasons, AccessReason{Kind: ReasonUnknown, Mode: explained.Mode})
	}
	return explained, nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gitea.dev/models/auth"
	user_model "gitea.dev/models/user"
	auth_module "gitea.dev/modules/auth"
	"gitea.dev/modules/container"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/services/audit"
	source_service "gitea.dev/services/auth/source"
	user_service "gitea.dev/services/user"

	"github.com/markbates/goth"
	"github.com/markbates/goth/providers/openidConnect"
	"golang.org/x/oauth2"
)

// the claim rules below decide access at sign-in and again at every sync, so both must use the same code

func claimValueToStringSet(claimValue any) container.Set[string] {
	var groups []string

	switch rawGroup := claimValue.(type) {
	case []string:
		groups = rawGroup
	case []any:
		for _, group := range rawGroup {
			groups = append(groups, fmt.Sprintf("%s", group))
		}
	default:
		str := fmt.Sprintf("%s", rawGroup)
		groups = strings.Split(str, ",")
	}
	return container.SetOf(groups...)
}

func (source *Source) claimedGroups(gothUser *goth.User) container.Set[string] {
	groupClaims, has := gothUser.RawData[source.GroupClaimName]
	if !has {
		return nil
	}
	return claimValueToStringSet(groupClaims)
}

func (source *Source) HasRequiredClaim(gothUser *goth.User) bool {
	if source.RequiredClaimName == "" {
		return true
	}
	claim, has := gothUser.RawData[source.RequiredClaimName]
	if !has {
		return false
	}
	return source.RequiredClaimValue == "" || claimValueToStringSet(claim).Contains(source.RequiredClaimValue)
}

func (source *Source) SyncGroupsToTeams(ctx context.Context, gothUser *goth.User, u *user_model.User) error {
	if source.GroupTeamMap == "" && !source.GroupTeamMapRemoval {
		return nil
	}
	groupTeamMapping, err := auth_module.UnmarshalGroupTeamMapping(source.GroupTeamMap)
	if err != nil {
		return err
	}
	return source_service.SyncGroupsToTeams(ctx, u, source.claimedGroups(gothUser), groupTeamMapping, source.GroupTeamMapRemoval)
}

func (source *Source) AdminAndRestricted(gothUser *goth.User) (isAdmin optional.Option[user_service.UpdateOptionField[bool]], isRestricted optional.Option[bool]) {
	groups := source.claimedGroups(gothUser)
	if source.AdminGroup != "" {
		isAdmin = user_service.UpdateOptionFieldFromSync(groups.Contains(source.AdminGroup))
	}
	if source.RestrictedGroup != "" {
		isRestricted = optional.Some(groups.Contains(source.RestrictedGroup))
	}
	return isAdmin, isRestricted
}

// accountOf finds the account an external login signs in to, created by this source or linked to it later
func (source *Source) accountOf(ctx context.Context, u *user_model.ExternalLoginUser) (*user_model.User, bool, error) {
	user, has, err := user_model.GetIndividualUserByLoginSource(ctx, auth.OAuth2, u.LoginSourceID, u.ExternalID)
	if err != nil || has {
		return user, has, err
	}
	user, err = user_model.GetUserByID(ctx, u.UserID)
	if user_model.IsErrUserNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return user, user.IsIndividual(), nil
}

// keepLastAdmin stops an expired provider session from locking everyone out of the site
func (source *Source) keepLastAdmin(ctx context.Context, user *user_model.User) bool {
	if !user.IsAdmin || user_model.CountUsers(ctx, &user_model.CountUserFilter{IsAdmin: optional.Some(true), IsActive: optional.Some(true)}) > 1 {
		return false
	}
	log.Warn("SyncExternalUsers[%s] keeps user %d active, it is the last administrator", source.AuthSource.Name, user.ID)
	return true
}

// refreshAccess reads the user's current claims and applies them like a sign-in does. An error leaves the
// access as it was, a successful answer without the group or the required claim takes it away
func (source *Source) refreshAccess(ctx context.Context, provider goth.Provider, user *user_model.User, token *oauth2.Token) (denied bool, err error) {
	oidc, ok := provider.(*openidConnect.Provider)
	if !ok {
		return false, nil // only OpenID Connect sources have claim rules
	}
	if source.RequiredClaimName == "" && source.GroupTeamMap == "" && !source.GroupTeamMapRemoval && source.AdminGroup == "" && source.RestrictedGroup == "" {
		return false, nil
	}
	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		return false, errors.New("the provider sent no ID token with the refreshed token, groups are only read at sign-in")
	}
	gothUser, err := oidc.FetchUser(&openidConnect.Session{AccessToken: token.AccessToken, ExpiresAt: token.Expiry, IDToken: idToken})
	if err != nil {
		return false, err
	}
	if !source.HasRequiredClaim(&gothUser) {
		return true, nil
	}
	if isAdmin, isRestricted := source.AdminAndRestricted(&gothUser); isAdmin.Has() || isRestricted.Has() {
		if err := user_service.UpdateUser(audit.WithDoer(ctx, user_model.NewAuthSourceUser()), user, &user_service.UpdateOptions{IsAdmin: isAdmin, IsRestricted: isRestricted}); err != nil {
			return false, err
		}
	}
	return false, source.SyncGroupsToTeams(ctx, &gothUser, user)
}

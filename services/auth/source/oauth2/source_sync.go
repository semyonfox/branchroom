// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/services/audit"
	user_service "gitea.dev/services/user"

	"github.com/markbates/goth"
	"golang.org/x/oauth2"
)

// Sync causes this OAuth2 source to synchronize its users with the db.
func (source *Source) Sync(ctx context.Context, updateExisting bool) error {
	log.Trace("Doing: SyncExternalUsers[%s] %d", source.AuthSource.Name, source.AuthSource.ID)

	if !updateExisting {
		log.Info("SyncExternalUsers[%s] not running since updateExisting is false", source.AuthSource.Name)
		return nil
	}

	provider, err := createProvider(source.AuthSource.Name, source)
	if err != nil {
		return err
	}

	if !provider.RefreshTokenAvailable() {
		log.Trace("SyncExternalUsers[%s] provider doesn't support refresh tokens, can't synchronize", source.AuthSource.Name)
		return nil
	}

	// every session is asked again, also when its token has time left, so a removal shows up within one sync
	opts := user_model.FindExternalUserOptions{
		HasRefreshToken: true,
		LoginSourceID:   source.AuthSource.ID,
	}
	var failed int
	var firstErr error
	if err := db.IterateByColumn(ctx, "external_id", opts.ToConds(), func(ctx context.Context, u *user_model.ExternalLoginUser) error {
		if err := source.refresh(ctx, provider, u); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Error("SyncExternalUsers[%s] user %d: %v", source.AuthSource.Name, u.UserID, err)
			failed++
			firstErr = cmp.Or(firstErr, err)
		}
		return nil
	}); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%s: %d accounts could not be checked and keep their access, first error: %w", source.AuthSource.Name, failed, firstErr)
	}
	return nil
}

func (source *Source) refresh(ctx context.Context, provider goth.Provider, u *user_model.ExternalLoginUser) error {
	log.Trace("Syncing login_source_id=%d external_id=%s expiration=%s", u.LoginSourceID, u.ExternalID, u.ExpiresAt)

	shouldDisable := false

	token, err := provider.RefreshToken(u.RefreshToken)
	if err != nil {
		if err, ok := err.(*oauth2.RetrieveError); ok && err.ErrorCode == "invalid_grant" {
			// this signals that the token is not valid and the user should be disabled
			shouldDisable = true
		} else {
			return err
		}
	}

	user, hasUser, err := source.accountOf(ctx, u)
	if err != nil {
		return err
	}

	var accessErr error
	if !shouldDisable && hasUser && !user.ProhibitLogin { // a blocked account must not get its groups or admin rights back
		shouldDisable, accessErr = source.refreshAccess(ctx, provider, user, token)
	}

	// If the grant is no longer valid, disable the user and
	// delete local tokens. If the OAuth2 provider still
	// recognizes them as a valid user, they will be able to login
	// via their provider and reactivate their account.
	if shouldDisable {
		return db.WithTx(ctx, func(ctx context.Context) error {
			if hasUser && user.IsActive && !source.keepLastAdmin(ctx, user) {
				log.Info("SyncExternalUsers[%s] disabling user %d", source.AuthSource.Name, user.ID)
				opts := &user_service.UpdateOptions{IsActive: optional.Some(false)}
				if err := user_service.UpdateUser(audit.WithDoer(ctx, user_model.NewAuthSourceUser()), user, opts); err != nil {
					return err
				}

				// HINT: OAUTH-AUTO-SYNC-USER-ACTIVATION
				// Deleting all stored tokens marks the user as disabled by this sync, so an OAuth2 sign-in reactivates them.
				// An already inactive user (e.g. disabled by an admin) must not get this mark.
				u.AccessToken = ""
				u.ExpiresAt = time.Time{}
			}

			// Delete the refresh token, since it is invalid. This also prevents us from checking this in subsequent runs.
			u.RefreshToken = ""

			return user_model.UpdateExternalUserByExternalID(ctx, u)
		})
	}

	// Otherwise, update the tokens
	u.AccessToken = token.AccessToken
	u.ExpiresAt = token.Expiry

	// Some providers only update access tokens provide a new
	// refresh token, so avoid updating it if it's empty
	if token.RefreshToken != "" {
		u.RefreshToken = token.RefreshToken
	}

	err = user_model.UpdateExternalUserByExternalID(ctx, u)

	return errors.Join(accessErr, err)
}

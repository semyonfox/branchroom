// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	auth_model "gitea.dev/models/auth"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/session"
	websocket_service "gitea.dev/services/websocket"
)

// SessionAccountStamp changes when EndAllSessions runs, every sign-in stores it in the session
func SessionAccountStamp(u *user_model.User) string {
	sum := sha256.Sum256([]byte("session:" + u.Rands))
	return hex.EncodeToString(sum[:16])
}

// sessionStillValid rejects a session from before EndAllSessions. Rands also changes with email activation,
// so a different stamp only counts for an account whose sessions were ended.
func sessionStillValid(ctx context.Context, sess SessionStore, u *user_model.User) (bool, error) {
	if valid, err := stampStillValid(ctx, sess.Get(session.KeyAccountStamp), u); err != nil || !valid {
		return false, err
	}
	impersonatorID := ImpersonatorUserID(sess)
	if impersonatorID == 0 {
		return true, nil
	}
	// an administrator who left must not stay signed in as someone else
	impersonator, err := user_model.GetUserByID(ctx, impersonatorID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("sessionStillValid: %w", err)
	}
	if !impersonator.IsAdmin || !impersonator.IsActive || impersonator.ProhibitLogin {
		return false, nil
	}
	data, _ := sess.Get(session.KeyImpersonatorData).(map[string]any)
	return stampStillValid(ctx, data[session.KeyAccountStamp], impersonator)
}

func stampStillValid(ctx context.Context, stamp any, u *user_model.User) (bool, error) {
	if stamp == SessionAccountStamp(u) {
		return true, nil
	}
	ended, err := user_model.GetUserSetting(ctx, u.ID, user_model.SettingsKeySessionsEnded)
	if err != nil {
		return false, fmt.Errorf("stampStillValid: %w", err)
	}
	return ended == "", nil
}

// EndAllSessions ends every browser session and remembered sign-in of the account. The session stores can't be searched
// by user, so old sessions are refused when they are next used. Outstanding password reset links stop working too.
func EndAllSessions(ctx context.Context, u *user_model.User) error {
	var err error
	if u.Rands, err = user_model.GetUserSalt(); err != nil {
		return fmt.Errorf("EndAllSessions: %w", err)
	}
	if err := user_model.SetUserSetting(ctx, u.ID, user_model.SettingsKeySessionsEnded, "true"); err != nil {
		return fmt.Errorf("EndAllSessions: %w", err)
	}
	if err := user_model.UpdateUserCols(ctx, u, "rands"); err != nil {
		return fmt.Errorf("EndAllSessions: %w", err)
	}
	if err := auth_model.DeleteAuthTokensByUserID(ctx, u.ID); err != nil {
		return fmt.Errorf("EndAllSessions: %w", err)
	}
	websocket_service.PublishLogout(u.ID, "") // open tabs of every session
	return nil
}

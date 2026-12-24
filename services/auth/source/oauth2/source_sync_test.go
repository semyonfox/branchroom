// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"testing"
	"time"

	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/auth"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
)

func TestSource(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()

	source := &Source{
		Provider: "fake",
		ConfigBase: auth.ConfigBase{
			AuthSource: &auth.Source{
				ID:            12,
				Type:          auth.OAuth2,
				Name:          "fake",
				IsActive:      true,
				IsSyncEnabled: true,
			},
		},
	}

	user := &user_model.User{
		LoginName:   "external",
		LoginType:   auth.OAuth2,
		LoginSource: source.AuthSource.ID,
		Name:        "test",
		Email:       "external@example.com",
	}

	err := user_model.CreateUser(t.Context(), user, &user_model.Meta{}, &user_model.CreateUserOverwriteOptions{})
	assert.NoError(t, err)

	e := &user_model.ExternalLoginUser{
		ExternalID:    "external",
		UserID:        user.ID,
		LoginSourceID: user.LoginSource,
		RefreshToken:  "valid",
	}
	err = user_model.LinkExternalToUser(t.Context(), user, e)
	assert.NoError(t, err)

	provider, err := createProvider(source.AuthSource.Name, source)
	assert.NoError(t, err)

	t.Run("refresh", func(t *testing.T) {
		t.Run("valid", func(t *testing.T) {
			err := source.refresh(t.Context(), provider, e)
			assert.NoError(t, err)

			e, ok, err := user_model.GetExternalLogin(t.Context(), e.LoginSourceID, e.ExternalID)
			assert.NoError(t, err)
			assert.True(t, ok)
			assert.Equal(t, "refresh", e.RefreshToken)
			assert.Equal(t, "token", e.AccessToken)

			u, err := user_model.GetUserByID(t.Context(), user.ID)
			assert.NoError(t, err)
			assert.True(t, u.IsActive)
		})

		t.Run("expired", func(t *testing.T) {
			for range 2 {
				assert.NoError(t, source.refresh(t.Context(), provider, &user_model.ExternalLoginUser{
					ExternalID:    "external",
					UserID:        user.ID,
					LoginSourceID: user.LoginSource,
					RefreshToken:  "expired",
				}))
			}
			unittest.AssertCount(t, &audit_model.Event{Action: audit_model.UserActive, ScopeID: user.ID, ActorID: user_model.AuthSourceUserID}, 1)

			e, ok, err := user_model.GetExternalLogin(t.Context(), e.LoginSourceID, e.ExternalID)
			assert.NoError(t, err)
			assert.True(t, ok)
			assert.Empty(t, e.RefreshToken)
			assert.Empty(t, e.AccessToken)

			u, err := user_model.GetUserByID(t.Context(), user.ID)
			assert.NoError(t, err)
			assert.False(t, u.IsActive)
		})

		t.Run("expired for inactive user", func(t *testing.T) {
			// the user is already inactive, so the access token stays and an OAuth2 sign-in won't reactivate them
			e.AccessToken, e.RefreshToken = "token", "expired"
			assert.NoError(t, source.refresh(t.Context(), provider, e))

			e, ok, err := user_model.GetExternalLogin(t.Context(), e.LoginSourceID, e.ExternalID)
			assert.NoError(t, err)
			assert.True(t, ok)
			assert.Empty(t, e.RefreshToken)
			assert.Equal(t, "token", e.AccessToken)
		})
	})

	t.Run("one failing account does not stop the rest", func(t *testing.T) {
		link := func(userID int64, externalID, refreshToken string) {
			assert.NoError(t, user_model.LinkExternalToUser(t.Context(), &user_model.User{ID: userID}, &user_model.ExternalLoginUser{
				ExternalID: externalID, UserID: userID, LoginSourceID: source.AuthSource.ID,
				AccessToken: "token", RefreshToken: refreshToken, ExpiresAt: time.Now().Add(time.Hour),
			}))
		}
		link(4, "a-unreachable", "unreachable")
		link(5, "b-linked", "expired") // a local account that was linked to the provider later

		assert.ErrorContains(t, source.Sync(t.Context(), true), "1 accounts could not be checked")
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}).IsActive)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}).IsActive)
	})
}

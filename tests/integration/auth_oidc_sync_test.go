// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/organization"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changes at the provider have to reach a person who never signs in again
func TestOIDCSyncAppliesClaims(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	defer test.MockVariableValue(&setting.OAuth2Client.EnableAutoRegistration, true)()
	defer test.MockVariableValue(&setting.OAuth2Client.Username, setting.OAuth2UsernameEmail)()

	groups, broken := []string{"staff", "writers"}, false
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims := map[string]any{
			"iss": srv.URL, "aud": "test-client-id", "exp": time.Now().Add(time.Hour).Unix(),
			"sub": "sync-sub", "email": "oidc-sync@example.com", "name": "oidc-sync", "groups": groups,
		}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize",
				"token_endpoint": srv.URL + "/token", "userinfo_endpoint": srv.URL + "/userinfo",
			})
		case "/token":
			if broken {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			payload, _ := json.Marshal(claims)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access", "token_type": "Bearer", "refresh_token": "refresh", "expires_in": 3600,
				"id_token": base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig",
			})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(claims)
		}
	}))
	defer srv.Close()

	cfg := newOIDCSource(srv, false, false)
	cfg.GroupTeamMap, cfg.GroupTeamMapRemoval = `{"writers":{"org3":["team1"]}}`, true
	cfg.RequiredClaimName, cfg.RequiredClaimValue = "groups", "staff"
	addOAuth2Source(t, "oidc-sync", cfg)
	source := unittest.AssertExistsAndLoadBean(t, &auth_model.Source{Name: "oidc-sync"})
	source.IsSyncEnabled = true
	require.NoError(t, auth_model.UpdateSource(t.Context(), source))

	doOIDCSignIn(t, "oidc-sync")
	link, linked, err := user_model.GetExternalLogin(t.Context(), source.ID, "sync-sub")
	require.NoError(t, err)
	require.True(t, linked)
	inTeam := func() bool {
		member, err := organization.IsTeamMember(t.Context(), 3, 2, link.UserID)
		require.NoError(t, err)
		return member
	}
	active := func() bool {
		return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: link.UserID}).IsActive
	}
	require.True(t, inTeam())

	groups, broken = []string{"staff"}, true
	assert.Error(t, auth_service.SyncExternalUsers(t.Context(), true))
	assert.True(t, inTeam(), "a provider that is down changes nothing")
	assert.True(t, active())

	broken = false
	require.NoError(t, auth_service.SyncExternalUsers(t.Context(), true))
	assert.False(t, inTeam(), "a group taken away at the provider goes at the next sync")
	assert.True(t, active())

	block := func(prohibit bool) {
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: link.UserID})
		user.ProhibitLogin = prohibit
		require.NoError(t, user_model.UpdateUserCols(t.Context(), user, "prohibit_login"))
	}
	groups = []string{"staff", "writers"}
	block(true)
	require.NoError(t, auth_service.SyncExternalUsers(t.Context(), true))
	assert.False(t, inTeam(), "a blocked account must not get its teams back from a sync")
	doOIDCSignIn(t, "oidc-sync")
	assert.False(t, inTeam(), "or from trying to sign in")
	block(false)

	groups = []string{"writers"}
	require.NoError(t, auth_service.SyncExternalUsers(t.Context(), true))
	assert.False(t, active(), "the required claim is gone")
}

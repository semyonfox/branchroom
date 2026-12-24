// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

func TestAdminHealthAndSetup(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	admin, other := loginUser(t, "user1"), loginUser(t, "user2")

	for _, path := range []string{"/-/admin/health", "/-/admin/health/rows", "/-/admin/setup"} {
		other.MakeRequest(t, NewRequest(t, "GET", path), http.StatusForbidden)
	}
	other.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/setup/skip", map[string]string{"step": "owner"}), http.StatusForbidden)

	health := func(key string) string {
		doc := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/health/rows"), http.StatusOK).Body)
		return doc.Find(`[data-health="`+key+`"]`).AttrOr("data-state", "")
	}
	assert.Equal(t, "ok", health("database"))
	assert.Equal(t, "unknown", health("backup"), "a backup that never reported is not fine")
	defer test.MockVariableValue(&setting.Mirror.Enabled, false)()
	defer test.MockVariableValue(&setting.Actions.Enabled, false)()
	assert.Equal(t, "off", health("runners"))
	admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/health"), http.StatusOK)

	step := func(key string) string {
		doc := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/setup"), http.StatusOK).Body)
		return doc.Find(`[data-setup-step="`+key+`"]`).AttrOr("data-state", "")
	}
	skip := func(values map[string]string, status int) {
		admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/setup/skip", values), status)
	}
	assert.Equal(t, "done", step("repository"))
	assert.Equal(t, "open", step("owner"))
	skip(map[string]string{"step": "nothing"}, http.StatusNotFound)
	skip(map[string]string{"step": "owner"}, http.StatusSeeOther)
	assert.Equal(t, "skipped", step("owner"))
	skip(map[string]string{"step": "owner", "undo": "true"}, http.StatusSeeOther)
	assert.Equal(t, "open", step("owner"))

	assert.NoError(t, auth_model.NewTwoFactor(t.Context(), &auth_model.TwoFactor{UID: 1, Secret: "x"}))
	assert.Equal(t, "done", step("owner"))
}

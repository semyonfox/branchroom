// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepositoryVisibilityChange(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	session := loginUser(t, "user2")

	t.Run("MakePrivateRequiresCorrectName", func(t *testing.T) {
		// Wrong name should be rejected with a JSON error
		req := NewRequestWithValues(t, "POST", "/user2/repo1/settings", map[string]string{
			"action":            "visibility",
			"private":           "true",
			"confirm_repo_name": "wrong-name",
		})
		resp := session.MakeRequest(t, req, http.StatusBadRequest)
		assert.NotEmpty(t, test.ParseJSONError(resp.Body.Bytes()).ErrorMessage)

		repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		assert.False(t, repo1.IsPrivate)

		// Correct full name (owner/repo) should succeed with a JSON redirect
		req = NewRequestWithValues(t, "POST", "/user2/repo1/settings", map[string]string{
			"action":            "visibility",
			"private":           "true",
			"confirm_repo_name": "user2/repo1",
		})
		resp = session.MakeRequest(t, req, http.StatusOK)
		assert.NotNil(t, test.ParseJSONRedirect(resp.Body.Bytes()).Redirect)

		repo1 = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		assert.True(t, repo1.IsPrivate)
	})

	t.Run("MakePublicDoesNotRequireName", func(t *testing.T) {
		req := NewRequestWithValues(t, "POST", "/user2/repo2/settings", map[string]string{
			"action":  "visibility",
			"private": "false",
		})
		resp := session.MakeRequest(t, req, http.StatusOK)
		assert.NotNil(t, test.ParseJSONRedirect(resp.Body.Bytes()).Redirect)

		repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
		assert.False(t, repo2.IsPrivate)
	})
}

func TestPrivateOnlyRepository(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Repository.ForcePrivate, true)()
	defer test.MockVariableValue(&setting.Repository.PrivateOnly, true)()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	require.True(t, admin.IsAdmin)
	repo, err := repo_service.CreateRepository(t.Context(), admin, admin, repo_service.CreateRepoOptions{
		Name: "internal-only", AutoInit: true, Readme: "Default",
	})
	require.NoError(t, err)
	require.True(t, repo.IsPrivate)

	session := loginUser(t, admin.Name)
	path := "/" + repo.FullName()
	settings := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path+"/settings"), http.StatusOK).Body)
	assert.Empty(t, settings.Find("[data-modal='#visibility-repo-modal']").Nodes)
	assert.Empty(t, settings.Find("a[href$='/settings/public_access']").Nodes)
	session.MakeRequest(t, NewRequest(t, "GET", path+"/settings/public_access"), http.StatusNotFound)
	session.MakeRequest(t, NewRequest(t, "POST", path+"/settings/public_access"), http.StatusNotFound)
	req := NewRequestWithValues(t, "POST", path+"/settings", map[string]string{"action": "visibility", "private": "false"})
	session.MakeRequest(t, req, http.StatusBadRequest)
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)
	edit := func() *RequestWrapper {
		return NewRequestWithJSON(t, "PATCH", "/api/v1/repos"+path, map[string]bool{"private": false}).AddTokenAuth(token)
	}
	MakeRequest(t, edit(), http.StatusUnprocessableEntity)
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID}).IsPrivate)
	MakeRequest(t, NewRequest(t, "GET", path+"/branches"), http.StatusNotFound)

	// FORCE_PRIVATE alone still allows the site administrator to publish
	setting.Repository.PrivateOnly = false
	MakeRequest(t, edit(), http.StatusOK)
	assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID}).IsPrivate)
}

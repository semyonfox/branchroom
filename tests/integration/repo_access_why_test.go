// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/perm"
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

func TestRepoAccessWhy(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Branchroom.Enabled, true)()

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // private
	for name, mode := range map[string]perm.AccessMode{"user4": perm.AccessModeAdmin, "user5": perm.AccessModeWrite} {
		require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: name}), mode))
	}
	scope := &branchroom_model.Scope{Kind: branchroom_model.ScopeKindRepository, RepoID: repo.ID, Name: "hidden-area", State: branchroom_model.ScopeStateActive, OwnerType: branchroom_model.ScopeOwnerTypeUser, OwnerID: 2, CreatedByID: 2}
	require.NoError(t, branchroom_model.InsertScope(t.Context(), scope))
	require.NoError(t, branchroom_model.InsertGrant(t.Context(), &branchroom_model.Grant{ScopeID: scope.ID, SubjectType: branchroom_model.SubjectTypeUser, SubjectID: 5, Action: branchroom_model.ActionDiscover, CreatedByID: 2}))

	const page = "/user2/repo2/settings/collaboration/why?user="
	owner, admin := loginUser(t, "user2"), loginUser(t, "user4")
	get := func(session *TestSession, name string) string {
		return session.MakeRequest(t, NewRequest(t, "GET", page+name), http.StatusOK).Body.String()
	}
	assert.Contains(t, get(owner, "user5"), `data-reason="collaborator"`)
	assert.Contains(t, get(owner, "user5"), scope.Name)

	// a repository administrator is not told that a private area exists
	adminView := get(admin, "user5")
	assert.Contains(t, adminView, `data-reason="collaborator"`)
	assert.NotContains(t, adminView, scope.Name)
	assert.NotContains(t, adminView, "Private areas")
	assert.Contains(t, get(owner, "user8"), `data-reason="not_given"`)

	// an account the viewer can't see looks like one that doesn't exist
	status := func(name string) string {
		return NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", page+name), http.StatusOK).Body).Find(`[role="status"]`).Text()
	}
	assert.NotEmpty(t, status("nobody-here"))
	assert.Equal(t, status("nobody-here"), status("user31"))

	loginUser(t, "user5").MakeRequest(t, NewRequest(t, "GET", page+"user2"), http.StatusNotFound)
}

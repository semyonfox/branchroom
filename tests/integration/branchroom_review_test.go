// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	activities_model "gitea.dev/models/activities"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	webhook_model "gitea.dev/models/webhook"
	"gitea.dev/modules/branchroom"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	branchroom_service "gitea.dev/services/branchroom"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBranchroomRestrictedReview(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Branchroom, setting.BranchroomConfig{
			Enabled: true, RestrictedRepoRootPath: branchroomTestRoot(t),
		})()

		repository, err := repo_model.GetRepositoryByID(t.Context(), 1)
		require.NoError(t, err)
		base, err := git.GetBranchCommitID(t.Context(), repository.CodeStorageRepo(), repository.DefaultBranch)
		require.NoError(t, err)
		actor := branchroom_service.Actor{Type: branchroom_model.ActorTypeUser, ID: repository.OwnerID}
		scope, err := branchroom_service.CreateRepositoryScope(t.Context(), branchroom_service.CreateRepositoryScopeRequest{
			RepoID: repository.ID, Actor: actor, Name: "review workspace", Surface: branchroom_model.SurfaceSystem,
		})
		require.NoError(t, err)
		workspace, err := branchroom_service.CreateRepositoryWorkspace(t.Context(), branchroom_service.CreateRepositoryWorkspaceRequest{
			RepoID: repository.ID, ScopeID: scope.ID, Actor: actor, PublicBaseSHA: base, Surface: branchroom_model.SurfaceSystem,
		})
		require.NoError(t, err)
		store, err := branchroom.RestrictedRepository(workspace.StoreID)
		require.NoError(t, err)
		const ref = "refs/heads/branchroom/review"
		require.NoError(t, git.ForceFastImport(t.Context(), store, []git.FastImportCommit{{
			Ref: ref, Parent: base, Files: []git.FastImportFile{{Path: "private-review.txt", Content: "<private-diff-sentinel>\n"}},
		}}))
		initialSHA := branchroomObjectID(t, store, ref)

		const root = "/user2/repo1"
		const list = root + "/-/branchroom/reviews"
		const title = "private review title sentinel"
		const comment = "<private comment sentinel>"
		create := list + "/workspaces/" + workspace.RouteKey
		reviewer := loginUser(t, "user4")
		ungranted := loginUser(t, "user5")
		owner := loginUser(t, "user2")
		admin := loginUser(t, "user1")
		scopeID := strconv.FormatInt(scope.ID, 10)
		owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, root+"/settings/branchroom/access", map[string]string{
			"username": "user4", "scope_id": scopeID, "access": "read_source", "review": "true",
		}), http.StatusSeeOther)

		counts := func() []int64 {
			t.Helper()
			engine := db.GetEngine(t.Context())
			issues, err := engine.Count(new(issues_model.Issue))
			require.NoError(t, err)
			comments, err := engine.Count(new(issues_model.Comment))
			require.NoError(t, err)
			notifications, err := engine.Count(new(activities_model.Notification))
			require.NoError(t, err)
			actions, err := engine.Count(new(activities_model.Action))
			require.NoError(t, err)
			hookTasks, err := engine.Count(new(webhook_model.HookTask))
			require.NoError(t, err)
			return []int64{issues, comments, notifications, actions, hookTasks}
		}
		before := counts()
		auditBefore, err := db.GetEngine(t.Context()).Count(new(branchroom_model.AuditEvent))
		require.NoError(t, err)
		empty := reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, list), http.StatusOK)
		assert.Contains(t, empty.Body.String(), "No reviews yet.")
		auditAfter, err := db.GetEngine(t.Context()).Count(new(branchroom_model.AuditEvent))
		require.NoError(t, err)
		assert.Equal(t, auditBefore, auditAfter)

		page := reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, create, map[string]string{
			"title": title, "branch": "branchroom/review",
		}), http.StatusSeeOther).Header().Get("Location")
		require.True(t, strings.HasPrefix(page, list+"/"), page)
		detail := reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, page), http.StatusOK)
		assert.Contains(t, detail.Body.String(), title)
		assert.Contains(t, detail.Body.String(), "&lt;private-diff-sentinel&gt;")
		assert.NotContains(t, detail.Body.String(), root+"/src/commit/"+initialSHA)
		doc := NewHTMLParser(t, detail.Body)
		submit, exists := doc.Find("form[action$='/responses']").Attr("action")
		require.True(t, exists)
		firstRevision := strings.TrimSuffix(submit, "/responses")

		reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, submit, map[string]string{
			"verdict": "request_changes", "body": comment,
		}), http.StatusSeeOther)
		detail = reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusOK)
		assert.Contains(t, detail.Body.String(), "Changes requested")
		assert.Contains(t, detail.Body.String(), "&lt;private comment sentinel&gt;")

		require.NoError(t, git.ForceFastImport(t.Context(), store, []git.FastImportCommit{{
			Ref: ref, Parent: initialSHA, Files: []git.FastImportFile{{Path: "second.txt", Content: "second revision\n"}},
		}}))
		latest := reviewer.MakeRequest(t, NewRequest(t, http.MethodPost, page+"/revisions"), http.StatusSeeOther).Header().Get("Location")
		require.NotEqual(t, firstRevision, latest)
		detail = reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, latest), http.StatusOK)
		assert.Contains(t, detail.Body.String(), "Awaiting a verdict")
		assert.Contains(t, detail.Body.String(), "second revision")
		assert.NotContains(t, detail.Body.String(), comment)
		detail = reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusOK)
		assert.NotContains(t, detail.Body.String(), "second revision")
		assert.Equal(t, before, counts())

		assertDenied := func(t *testing.T, session *TestSession) {
			t.Helper()
			makeRequest := MakeRequest
			if session != nil {
				makeRequest = session.MakeRequest
			}
			for _, endpoint := range []struct{ method, path string }{
				{http.MethodGet, list},
				{http.MethodGet, page},
				{http.MethodGet, firstRevision},
				{http.MethodGet, list + "/999999"},
				{http.MethodPost, create},
				{http.MethodPost, page + "/revisions"},
				{http.MethodPost, submit},
			} {
				req := NewRequestWithValues(t, endpoint.method, endpoint.path, map[string]string{
					"title": title, "branch": "branchroom/review", "verdict": "approve",
				})
				res := makeRequest(t, req, http.StatusNotFound)
				assert.Equal(t, "Not found", res.Body.String())
				assertBranchroomSourceHandoffPrivacy(t, res)
			}
		}

		t.Run("anonymous", func(t *testing.T) { assertDenied(t, nil) })
		t.Run("ungranted", func(t *testing.T) { assertDenied(t, ungranted) })
		t.Run("impersonated", func(t *testing.T) {
			admin.MakeRequest(t, NewRequest(t, http.MethodPost, "/-/admin/users/4/impersonate"), http.StatusOK)
			assertDenied(t, admin)
		})
		reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, submit, map[string]string{
			"verdict": "approve",
		}).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusNotFound)

		t.Run("revoked", func(t *testing.T) {
			owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, root+"/settings/branchroom/access", map[string]string{
				"username": "user4", "scope_id": scopeID, "access": "read_source",
			}), http.StatusSeeOther)
			reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusOK)
			reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, submit, map[string]string{
				"verdict": "approve",
			}), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, http.MethodPost, fmt.Sprintf("%s/settings/branchroom/scopes/%d/people/4/revoke", root, scope.ID)), http.StatusSeeOther)
			assertDenied(t, reviewer)
		})
		assert.Equal(t, before, counts())
		_, err = branchroom_service.PurgeWorkspace(t.Context(), branchroom_service.PurgeWorkspaceRequest{
			RepoID: repository.ID, ScopeID: scope.ID, Actor: actor, Surface: branchroom_model.SurfaceSystem,
		})
		require.NoError(t, err)
		for _, table := range []string{"branchroom_review", "branchroom_review_revision", "branchroom_review_response"} {
			remaining, err := db.GetEngine(t.Context()).Table(table).Count()
			require.NoError(t, err)
			assert.Zero(t, remaining, table)
		}
	})
}

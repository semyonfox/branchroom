// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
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
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/secretscan"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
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

		for _, invalid := range []map[string]string{
			{"title": "", "branch": "branchroom/review"},
			{"title": strings.Repeat("x", 256), "branch": "branchroom/review"},
			{"title": title, "branch": "main"},
		} {
			response := reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, create, invalid), http.StatusSeeOther)
			assert.Equal(t, list, response.Header().Get("Location"))
		}
		page := reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, create, map[string]string{
			"title": title, "branch": "branchroom/review",
		}), http.StatusSeeOther).Header().Get("Location")
		require.True(t, strings.HasPrefix(page, create+"/"), page)
		countDecisions := func() int64 {
			count, err := db.GetEngine(t.Context()).Where("scope_id = ?", scope.ID).Count(new(branchroom_model.Decision))
			require.NoError(t, err)
			return count
		}
		decisionsBefore := countDecisions()
		unknownKey, err := branchroom_model.NewWorkspaceRouteKey()
		require.NoError(t, err)
		for _, wrongRoute := range []string{
			strings.Replace(page, root, "/user2/utf8", 1),
			strings.Replace(page, workspace.RouteKey, unknownKey, 1),
		} {
			res := reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, wrongRoute), http.StatusNotFound)
			assert.Equal(t, "Not found", res.Body.String())
			assertBranchroomSourceHandoffPrivacy(t, res)
		}
		assert.Equal(t, decisionsBefore, countDecisions())

		detail := reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, page), http.StatusOK)
		assertBranchroomSourceHandoffPrivacy(t, detail)
		assert.Equal(t, decisionsBefore+1, countDecisions())
		assert.Contains(t, detail.Body.String(), title)
		assert.NotContains(t, detail.Body.String(), root+"/src/commit/"+initialSHA)
		doc := NewHTMLParser(t, detail.Body)
		assert.Contains(t, doc.Find("pre code").Text(), "\n+<private-diff-sentinel>\n")
		submit, exists := doc.Find("form[action$='/responses']").Attr("action")
		require.True(t, exists)
		firstRevision := strings.TrimSuffix(submit, "/responses")

		assertDecision := func(t *testing.T, action branchroom_model.Action, result branchroom_model.DecisionResult) {
			t.Helper()
			decision := new(branchroom_model.Decision)
			found, err := db.GetEngine(t.Context()).Where("scope_id = ?", scope.ID).Desc("id").Get(decision)
			require.NoError(t, err)
			require.True(t, found)
			assert.Equal(t, action, decision.Action)
			assert.Equal(t, result, decision.Result)
			assert.JSONEq(t, fmt.Sprintf(`{"review_id":%s,"revision_id":%s}`, path.Base(page), path.Base(firstRevision)), decision.Details)
		}
		assertDecision(t, branchroom_model.ActionReadSource, branchroom_model.DecisionResultAllow)

		invalidComment := reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, submit, map[string]string{
			"verdict": "comment", "body": strings.Repeat("\U0001f600", 8193),
		}), http.StatusSeeOther)
		assert.Equal(t, firstRevision, invalidComment.Header().Get("Location"))
		detail = reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusOK)
		assert.Contains(t, detail.Body.String(), "Enter a comment of up to 16,384 characters")
		reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, submit, map[string]string{
			"verdict": "request_changes", "body": comment,
		}), http.StatusSeeOther)
		assertDecision(t, branchroom_model.ActionWriteReview, branchroom_model.DecisionResultAllow)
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

		revisionID, err := strconv.ParseInt(path.Base(firstRevision), 10, 64)
		require.NoError(t, err)
		_, err = db.GetEngine(t.Context()).ID(revisionID).Cols("commit_sha").
			Update(&branchroom_model.ReviewRevision{CommitSHA: strings.Repeat("f", len(initialSHA))})
		require.NoError(t, err)
		pruned := reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusNotFound)
		assert.Equal(t, "Not found", pruned.Body.String())
		_, err = db.GetEngine(t.Context()).ID(revisionID).Cols("commit_sha").
			Update(&branchroom_model.ReviewRevision{CommitSHA: initialSHA})
		require.NoError(t, err)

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
				{http.MethodGet, create + "/999999"},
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
			discoverGrant, err := branchroom_model.GetActiveDirectUserGrantAt(t.Context(), scope.ID, 4, branchroom_model.ActionDiscover, timeutil.TimeStampNow())
			require.NoError(t, err)
			require.NoError(t, branchroom_service.RevokeRepositoryDiscoveryGrant(t.Context(), branchroom_service.RevokeRepositoryDiscoveryGrantRequest{
				RepoID: repository.ID, ScopeID: scope.ID, GrantID: discoverGrant.ID, Actor: actor, Surface: branchroom_model.SurfaceSystem,
			}))
			reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, list), http.StatusNotFound)
			reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, root+"/-/branchroom"), http.StatusNotFound)
			reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusOK)
			reviewer.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, submit, map[string]string{
				"verdict": "approve",
			}), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, http.MethodPost, fmt.Sprintf("%s/settings/branchroom/scopes/%d/people/4/revoke", root, scope.ID)), http.StatusSeeOther)
			decisionsBefore := countDecisions()
			res := reviewer.MakeRequest(t, NewRequest(t, http.MethodGet, firstRevision), http.StatusNotFound)
			assert.Equal(t, "Not found", res.Body.String())
			assert.Equal(t, decisionsBefore+1, countDecisions())
			assertDecision(t, branchroom_model.ActionReadSource, branchroom_model.DecisionResultDeny)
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

func TestBranchroomPublication(t *testing.T) {
	defer test.MockVariableValue(&setting.AppURL, "http://127.0.0.1:0/")()
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		restrictedRoot := branchroomTestRoot(t)
		setting.AppURL = strings.TrimSuffix(u.String(), "/") + "/"
		defer test.MockVariableValue(&setting.CustomConf, branchroomReceiveHookTestConfig(t, u, restrictedRoot))()
		defer test.MockVariableValue(&setting.Branchroom, setting.BranchroomConfig{
			Enabled: true, RestrictedRepoRootPath: restrictedRoot,
		})()

		repository, err := repo_model.GetRepositoryByID(t.Context(), 1)
		require.NoError(t, err)
		public := repository.CodeStorageRepo()
		require.NoError(t, git.CreateDelegateHooks(t.Context(), public))
		base, err := git.GetBranchCommitID(t.Context(), public, repository.DefaultBranch)
		require.NoError(t, err)
		const pointerText = "version https://git-lfs.github.com/spec/v1\noid sha256:"
		publicPointer := pointerText + strings.Repeat("a", 64) + "\nsize 100\n"
		defaultRef := git.BranchPrefix + repository.DefaultBranch
		require.NoError(t, git.ForceFastImport(t.Context(), public, []git.FastImportCommit{{
			Ref: defaultRef, Parent: base, Files: []git.FastImportFile{
				{Path: ".gitattributes", Content: "release.txt -diff\n"},
				{Path: "existing-lfs.txt", Content: publicPointer},
			},
		}}))
		addGitlink := func(repository gitrepo.RepositoryFacade, ref, parent, target, file string) string {
			t.Helper()
			commands := fmt.Sprintf("commit %s\ncommitter Branchroom fixture <fixture@example.org> 0 +0000\ndata 0\nfrom %s\nM 160000 %s %s\n\ndone\n", ref, parent, target, file)
			_, _, err := gitcmd.NewCommand("fast-import", "--force", "--done").WithRepo(repository).WithStdinBytes(commands).RunStdString(t.Context())
			require.Nil(t, err)
			return branchroomObjectID(t, repository, ref)
		}
		base = addGitlink(public, defaultRef, branchroomObjectID(t, public, defaultRef), base, "existing-submodule")
		for _, branch := range []string{"release", "old-target", "blocked-release"} {
			require.NoError(t, git.UpdateRef(t.Context(), public, git.BranchPrefix+branch, base))
		}
		actor := branchroom_service.Actor{Type: branchroom_model.ActorTypeUser, ID: repository.OwnerID}
		scope, err := branchroom_service.CreateRepositoryScope(t.Context(), branchroom_service.CreateRepositoryScopeRequest{
			RepoID: repository.ID, Actor: actor, Name: "release workspace", Surface: branchroom_model.SurfaceSystem,
		})
		require.NoError(t, err)
		workspace, err := branchroom_service.CreateRepositoryWorkspace(t.Context(), branchroom_service.CreateRepositoryWorkspaceRequest{
			RepoID: repository.ID, ScopeID: scope.ID, Actor: actor, PublicBaseSHA: base, Surface: branchroom_model.SurfaceSystem,
		})
		require.NoError(t, err)
		restricted, err := branchroom.RestrictedRepository(workspace.StoreID)
		require.NoError(t, err)
		const sourceRef = "refs/heads/branchroom/release"
		advanceSource := func(parent, content string) string {
			t.Helper()
			require.NoError(t, git.ForceFastImport(t.Context(), restricted, []git.FastImportCommit{{
				Ref: sourceRef, Parent: parent, Files: []git.FastImportFile{{Path: "release.txt", Content: content + "\n"}},
			}}))
			return branchroomObjectID(t, restricted, sourceRef)
		}
		privateFirst := advanceSource(base, "private draft omitted from release")
		omittedBlob := branchroomObjectID(t, restricted, sourceRef+":release.txt")
		source := advanceSource(privateFirst, "public release sentinel")

		const root = "/user2/repo1"
		owner := loginUser(t, "user2")
		setAccess := func(publish, review string) {
			t.Helper()
			owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, root+"/settings/branchroom/access", map[string]string{
				"username": "user2", "scope_id": strconv.FormatInt(scope.ID, 10), "access": "read_source", "review": review, "publish": publish,
			}), http.StatusSeeOther)
		}
		setAccess("true", "true")
		create := root + "/-/branchroom/reviews/workspaces/" + workspace.RouteKey
		review := owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, create, map[string]string{
			"title": "Review for publication", "branch": "branchroom/release",
		}), http.StatusSeeOther).Header().Get("Location")
		require.True(t, strings.HasPrefix(review, create+"/"), review)
		newRevision := func() string {
			t.Helper()
			location := owner.MakeRequest(t, NewRequest(t, http.MethodPost, review+"/revisions"), http.StatusSeeOther).Header().Get("Location")
			require.True(t, strings.HasPrefix(location, review+"/revisions/"), location)
			return location
		}
		revision := newRevision()
		post := func(location string) {
			t.Helper()
			response := owner.MakeRequest(t, NewRequest(t, http.MethodPost, location), http.StatusSeeOther)
			require.Equal(t, path.Dir(location), response.Header().Get("Location"))
		}
		get := func(location string) *HTMLDoc {
			t.Helper()
			response := owner.MakeRequest(t, NewRequest(t, http.MethodGet, location), http.StatusOK)
			assertBranchroomSourceHandoffPrivacy(t, response)
			return NewHTMLParser(t, response.Body)
		}
		requestPreview := func(revision, target string) string {
			t.Helper()
			return owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, revision+"/publications", map[string]string{
				"target": target,
			}), http.StatusSeeOther).Header().Get("Location")
		}
		prepare := func(revision, target string) string {
			t.Helper()
			location := requestPreview(revision, target)
			require.True(t, strings.HasPrefix(location, revision+"/publications/"), location)
			return location
		}
		refusePreview := func(revision, target, reason string) {
			t.Helper()
			require.Equal(t, revision, requestPreview(revision, target))
			assert.Contains(t, get(revision).Find(".ui.message").Text(), reason)
		}
		load := func(location string) *branchroom_model.Publication {
			t.Helper()
			id, err := strconv.ParseInt(path.Base(location), 10, 64)
			require.NoError(t, err)
			proposal := new(branchroom_model.Publication)
			found, err := db.GetEngine(t.Context()).ID(id).Get(proposal)
			require.NoError(t, err)
			require.True(t, found)
			return proposal
		}

		owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, revision+"/responses", map[string]string{
			"verdict": "approve",
		}), http.StatusSeeOther)
		release := prepare(revision, "release")
		preview := get(release)
		assert.Contains(t, preview.Find("pre code").Text(), "\n+public release sentinel\n")
		assert.NotContains(t, preview.Find("pre code").Text(), "private draft omitted")
		assert.Contains(t, preview.Find("main, [role=main]").Text(), "Current review status: Approved")
		setAccess("true", "")
		assert.Contains(t, get(release).Find("main, [role=main]").Text(), "Current review status: Awaiting a verdict")

		assert.Contains(t, get(revision).Find("[role=main]").Text(), "Awaiting a verdict")

		for _, denied := range []struct {
			session  *TestSession
			location string
		}{
			{loginUser(t, "user4"), release},
			{owner, strings.Replace(release, root, "/user2/utf8", 1)},
		} {
			response := denied.session.MakeRequest(t, NewRequest(t, http.MethodGet, denied.location), http.StatusNotFound)
			assert.Equal(t, "Not found", response.Body.String())
			assertBranchroomSourceHandoffPrivacy(t, response)
		}
		post(release + "/approve")
		approval := new(branchroom_model.Decision)
		found, err := db.GetEngine(t.Context()).Where("scope_id = ? AND reason_code = ?", scope.ID, "publication_approved").Get(approval)
		require.NoError(t, err)
		require.True(t, found)
		proposal := load(release)
		assert.JSONEq(t, fmt.Sprintf(`{"review_id":%s,"revision_id":%s,"publication_id":%d,"source_sha":%q,"target_sha":%q,"candidate_sha":%q}`,
			path.Base(review), path.Base(revision), proposal.ID, source, base, proposal.CandidateSHA), approval.Details)
		assert.Contains(t, get(release).Find("main, [role=main]").Text(), "Approved for publication")
		for _, flags := range []repo_model.Repository{{IsArchived: true}, {IsMirror: true}} {
			_, err := db.GetEngine(t.Context()).ID(repository.ID).Cols("is_archived", "is_mirror").Update(&flags)
			require.NoError(t, err)
			refusePreview(revision, "release", "Archived repositories and pull mirrors cannot publish changes")
			post(release + "/publish")
			assert.Contains(t, get(release).Find(".ui.message").Text(), "Archived repositories and pull mirrors cannot publish changes")
			assert.Zero(t, load(release).PublishedUnix)
		}
		_, err = db.GetEngine(t.Context()).ID(repository.ID).Cols("is_archived", "is_mirror").Update(&repo_model.Repository{})
		require.NoError(t, err)
		post(release + "/publish")
		releaseRef := "refs/heads/release"
		published := load(release)
		require.Positive(t, published.PublishedUnix)
		assert.Equal(t, published.CandidateSHA, branchroomObjectID(t, public, releaseRef))
		assert.Equal(t, branchroomObjectID(t, restricted, source+"^{tree}"), branchroomObjectID(t, public, releaseRef+"^{tree}"))
		parents, _, gitErr := gitcmd.NewCommand("show", "-s", "--format=%P").AddDynamicArguments(releaseRef).WithRepo(public).RunStdString(t.Context())
		require.Nil(t, gitErr)
		assert.Equal(t, base, strings.TrimSpace(parents))
		shallow, _, gitErr := gitcmd.NewCommand("rev-parse", "--is-shallow-repository").WithRepo(public).RunStdString(t.Context())
		require.Nil(t, gitErr)
		assert.Equal(t, "false", strings.TrimSpace(shallow))
		for _, oid := range []string{privateFirst, source, omittedBlob} {
			info, _, gitErr := gitcmd.NewCommand("cat-file", "--batch-check").WithStdinBytes(oid + "\n").WithRepo(public).RunStdString(t.Context())
			require.Nil(t, gitErr)
			assert.Equal(t, oid+" missing", strings.TrimSpace(info))
		}

		countPushes := func() int64 {
			t.Helper()
			count, err := db.GetEngine(t.Context()).Where("scope_id = ? AND reason_code = ?", scope.ID, "publication_push_started").Count(new(branchroom_model.Decision))
			require.NoError(t, err)
			return count
		}
		require.EqualValues(t, 1, countPushes())
		post(release + "/publish")
		assert.Equal(t, published.PublishedUnix, load(release).PublishedUnix)
		_, err = db.GetEngine(t.Context()).ID(published.ID).Cols("published_unix").Update(&branchroom_model.Publication{})
		require.NoError(t, err)
		require.Zero(t, load(release).PublishedUnix)
		assert.Contains(t, get(release).Find("main, [role=main]").Text(), "The commit has landed")
		post(release + "/publish")
		assert.Positive(t, load(release).PublishedUnix)
		assert.EqualValues(t, 1, countPushes())
		assert.Equal(t, published.CandidateSHA, branchroomObjectID(t, public, releaseRef))

		_, err = db.GetEngine(t.Context()).ID(published.ID).Cols("published_unix").Update(&branchroom_model.Publication{})
		require.NoError(t, err)
		setAccess("", "")
		setAccess("true", "")
		post(release + "/publish")
		assert.Positive(t, load(release).PublishedUnix)
		assert.Zero(t, load(release).PublisherID)
		assert.Contains(t, get(release).Find("[role=main]").Text(), "Landed by another push")
		assert.EqualValues(t, 1, countPushes())

		assertStale := func(location, ref, expectedHead string) {
			t.Helper()
			post(location + "/publish")
			assert.Contains(t, get(location).Find("main, [role=main]").Text(), "This preview is out of date")
			assert.Zero(t, load(location).PublishedUnix)
			assert.Equal(t, expectedHead, branchroomObjectID(t, public, ref))
			assert.EqualValues(t, 1, countPushes())
		}
		staleTarget := prepare(revision, "old-target")
		post(staleTarget + "/approve")
		const movedTarget = "refs/heads/old-target"
		require.NoError(t, git.ForceFastImport(t.Context(), public, []git.FastImportCommit{{
			Ref: movedTarget, Parent: base, Files: []git.FastImportFile{{Path: "public-update.txt", Content: "target update\n"}},
		}}))
		assertStale(staleTarget, movedTarget, branchroomObjectID(t, public, movedTarget))
		refusePreview(revision, "old-target", "Merge the public target into the restricted branch")
		staleSource := prepare(revision, "blocked-release")
		post(staleSource + "/approve")
		source = advanceSource(source, "public release updated")
		const blockedTarget = "refs/heads/blocked-release"
		assertStale(staleSource, blockedTarget, base)

		setAccess("true", "true")
		revision = newRevision()
		staleGrant := prepare(revision, "blocked-release")
		post(staleGrant + "/approve")
		setAccess("", "true")
		denied := owner.MakeRequest(t, NewRequest(t, http.MethodPost, staleGrant+"/publish"), http.StatusNotFound)
		assert.Equal(t, "Not found", denied.Body.String())
		setAccess("true", "true")
		assertStale(staleGrant, blockedTarget, base)

		pointer := advanceSource(source, strings.Replace(publicPointer, "\noid ", "\next-0-fixture sha256:"+strings.Repeat("b", 64)+"\noid ", 1))
		refusePreview(newRevision(), "blocked-release", `Git LFS pointer: "release.txt"`)
		binarySHA := advanceSource(pointer, "binary\x00change")
		refusePreview(newRevision(), "blocked-release", `binary changes: "release.txt"`)
		oversized := advanceSource(binarySHA, strings.Repeat("large diff line\n", 40*1024))
		refusePreview(newRevision(), "blocked-release", "exceeds the preview limit")
		addGitlink(restricted, sourceRef, oversized, privateFirst, "existing-submodule")
		refusePreview(newRevision(), "blocked-release", `add or change a submodule commit: "existing-submodule"`)
		require.NoError(t, git.UpdateRef(t.Context(), restricted, sourceRef, source))

		scanner, err := secretscan.NewScanner(map[string]string{"publication fixture": `brfixture_[a-z]{32}`})
		require.NoError(t, err)
		defer test.MockVariableValue(&setting.SecretScanning.PushProtection, true)()
		defer test.MockVariableValue(&setting.SecretScanningScanner, scanner)()
		require.NoError(t, git.ForceFastImport(t.Context(), restricted, []git.FastImportCommit{{
			Ref: sourceRef, Parent: source, Files: []git.FastImportFile{{Path: "scanner-fixture.txt", Content: "brfixture_" + strings.Repeat("a", 32) + "\n"}},
		}}))
		blocked := prepare(newRevision(), "blocked-release")
		post(blocked + "/approve")
		post(blocked + "/publish")
		message := get(blocked).Find("main, [role=main]").Text()
		assert.Contains(t, message, "Publication blocked by the public push checks")
		assert.Contains(t, message, "publication fixture")
		assert.Equal(t, base, branchroomObjectID(t, public, blockedTarget))
		assert.Zero(t, load(blocked).PublishedUnix)
	})
}

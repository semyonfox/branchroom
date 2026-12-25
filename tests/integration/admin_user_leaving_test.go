// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	actions_model "gitea.dev/models/actions"
	asymkey_model "gitea.dev/models/asymkey"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminUserLeaving(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()

	leaver := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user4"})
	admin := loginUser(t, "user1")
	const page = "/-/admin/users/4/leaving"
	setUser := func(opts api.EditUserOption) {
		admin.MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/admin/users/user4", opts).AddBasicAuth("user1"), http.StatusOK)
	}
	setUser(api.EditUserOption{Admin: new(true)})
	impersonating := loginUser(t, "user4")
	impersonating.MakeRequest(t, NewRequest(t, "POST", "/-/admin/users/5/impersonate"), http.StatusOK)
	impersonating.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)

	oldSession := emptyTestSession(t)
	oldSession.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/login", map[string]string{"user_name": "user4", "password": userPassword, "remember": "on"}), http.StatusSeeOther)
	remembered := oldSession.GetRawCookie(setting.CookieRememberName)
	require.NotNil(t, remembered)
	token := getTokenForLoggedInUser(t, oldSession, auth_model.AccessTokenScopeAll)
	oldSession.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusOK)

	ctx := t.Context()
	scope := &branchroom_model.Scope{Kind: branchroom_model.ScopeKindRepository, RepoID: 1, Name: "secret-area", State: branchroom_model.ScopeStateActive, OwnerType: branchroom_model.ScopeOwnerTypeUser, OwnerID: 2, CreatedByID: 2}
	require.NoError(t, branchroom_model.InsertScope(ctx, scope))
	grant := &branchroom_model.Grant{ScopeID: scope.ID, SubjectType: branchroom_model.SubjectTypeUser, SubjectID: leaver.ID, Action: branchroom_model.ActionDiscover, NotBeforeUnix: timeutil.TimeStampNow().Add(3600), CreatedByID: 2}
	require.NoError(t, branchroom_model.InsertGrant(ctx, grant))
	app := &auth_model.OAuth2Application{UID: 2, Name: "someone else's app", ClientID: "leaving-other"}
	own := &auth_model.OAuth2Application{UID: leaver.ID, Name: "own app", ClientID: "leaving-own"}
	require.NoError(t, db.Insert(ctx, app, own))
	env := &actions_model.ActionEnvironment{RepoID: 1, Name: "live", PullAccess: perm.AccessModeAdmin}
	require.NoError(t, actions_model.CreateEnvironment(ctx, env))
	_, envToken, err := actions_model.CreateEnvironmentToken(ctx, env, leaver.ID, "server", 0)
	require.NoError(t, err)
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pull_model.ScheduleAutoMerge(ctx, leaver, pr.ID, repo_model.MergeStyleMerge, "", false))
	require.NoError(t, db.Insert(ctx,
		&repo_model.GitHubSync{RepoID: 1, ConnectedByID: leaver.ID, Token: "sealed"},
		&auth_model.OAuth2Grant{UserID: leaver.ID, ApplicationID: app.ID},
		&repo_model.GitHubAccount{UserID: leaver.ID, RemoteID: 1, Login: "leaver", Token: "sealed"},
		&branchroom_model.ReportReader{RepoID: 1, UserID: leaver.ID},
		&auth_model.WebAuthnCredential{UserID: leaver.ID, Name: "passkey", LowerName: "passkey", CredentialID: []byte("leaving")},
		&asymkey_model.PublicKey{OwnerID: leaver.ID, Name: "laptop", Fingerprint: "SHA256:leaving", Content: "ssh-ed25519 AAAA", Mode: perm.AccessModeWrite, Type: asymkey_model.KeyTypeUser},
		&pull_model.MergeQueueEntry{RepoID: 1, BaseBranch: "master", PullID: 5, EnqueuerID: leaver.ID, HeadSHA: "x", State: pull_model.MergeQueueStateQueued},
	))
	bot := &user_model.User{Name: "leaving-bot", Email: "leaving-bot@example.com", Type: user_model.UserTypeBot}
	require.NoError(t, user_model.CreateUser(ctx, bot, &user_model.Meta{}))
	botToken := &auth_model.AccessToken{UID: bot.ID, Name: "sponsored", Scope: auth_model.AccessTokenScopeAll, AgentIdentity: &api.AgentIdentity{Agent: "Helper", Sponsor: "user4"}}
	require.NoError(t, auth_model.NewAccessToken(ctx, botToken))
	useBot := func(status int) {
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(botToken.Token), status)
	}
	useBot(http.StatusOK)

	counts := func() map[string]int {
		doc := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body)
		assert.Contains(t, doc.doc.Text(), "sponsored")
		assert.NotContains(t, doc.doc.Text(), scope.Name)
		left := map[string]int{}
		doc.Find("[data-access]").Each(func(_ int, s *goquery.Selection) {
			left[s.AttrOr("data-access", "")], _ = strconv.Atoi(s.AttrOr("data-count", "-1"))
		})
		return left
	}
	for kind, count := range counts() {
		if kind != "task_agents" { // only bots are agents
			assert.Positive(t, count, kind)
		}
	}

	loginUser(t, "user5").MakeRequest(t, NewRequest(t, "POST", page), http.StatusForbidden)
	admin.MakeRequest(t, NewRequest(t, "POST", "/-/admin/users/1/leaving"), http.StatusSeeOther)
	assert.NotEmpty(t, admin.GetCookieFlashMessage().ErrorMsg)
	assert.False(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}).ProhibitLogin)

	admin.MakeRequest(t, NewRequest(t, "POST", page), http.StatusSeeOther)
	flash := admin.GetCookieFlashMessage()
	assert.Empty(t, flash.ErrorMsg)
	assert.NotEmpty(t, flash.SuccessMsg)
	for kind, count := range counts() {
		assert.Zero(t, count, kind)
	}
	unittest.AssertCount(t, &audit_model.Event{Action: audit_model.UserOffboard, ActorID: 1, ScopeID: leaver.ID}, 1)
	assert.NotZero(t, unittest.AssertExistsAndLoadBean(t, &branchroom_model.Grant{ID: grant.ID}).RevokedUnix)
	unittest.AssertExistsAndLoadBean(t, &auth_model.OAuth2Application{ID: app.ID})
	_, _, err = actions_model.GetEnvironmentByToken(ctx, envToken)
	require.Error(t, err)
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusUnauthorized)

	useBot(http.StatusUnauthorized)
	responsible := fmt.Sprintf("/-/admin/users/%d/access_tokens/responsible?id=%d", bot.ID, botToken.ID)
	admin.MakeRequest(t, NewRequestWithValues(t, "POST", responsible, map[string]string{"sponsor": "user4"}), http.StatusBadRequest)
	admin.MakeRequest(t, NewRequestWithValues(t, "POST", responsible, map[string]string{"sponsor": "user5"}), http.StatusOK)
	useBot(http.StatusOK)

	// letting the account sign in again must not bring an old session back
	setUser(api.EditUserOption{ProhibitLogin: new(false)})
	assert.False(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: leaver.ID}).IsAdmin)
	impersonating.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusSeeOther)
	oldSession.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusSeeOther)
	copied := emptyTestSession(t)
	baseURL, _ := url.Parse(setting.AppURL)
	copied.jar.SetCookies(baseURL, []*http.Cookie{remembered})
	copied.MakeRequest(t, NewRequest(t, "GET", "/user/login"), http.StatusOK)
	loginUser(t, "user4").MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK)
}

func TestInactiveOwnerKeepsGitAccess(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		admin := loginUser(t, "user1")
		setOwner := func(opts api.EditUserOption) {
			admin.MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/admin/users/user5", opts).AddBasicAuth("user1"), http.StatusOK)
		}
		fetch := func(status int) {
			MakeRequest(t, NewRequest(t, "GET", "/user5/repo4.git/info/refs?service=git-upload-pack").AddBasicAuth("user2"), status)
			MakeRequest(t, NewRequestWithJSON(t, "POST", "/user5/repo4.git/info/lfs/objects/batch", lfs.BatchRequest{Operation: "download"}).
				SetHeader("Accept", lfs.AcceptHeader).AddBasicAuth("user2"), status)
			_, ssh := private.ServCommand(t.Context(), 1, "user5", "repo4", perm.AccessModeRead, "git-upload-pack", "")
			assert.Equal(t, status == http.StatusOK, ssh.Error == nil, "SSH: %v", ssh.Error)
		}
		setOwner(api.EditUserOption{Active: new(false)})
		fetch(http.StatusOK)
		setOwner(api.EditUserOption{GitBlocked: new(true)})
		fetch(http.StatusForbidden)
	})
}

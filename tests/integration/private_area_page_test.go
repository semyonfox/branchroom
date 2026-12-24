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

	actions_model "gitea.dev/models/actions"
	activities_model "gitea.dev/models/activities"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/metrics"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/privatearea"
	"gitea.dev/tests"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrivateAreaPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	owner, member, stranger := loginUser(t, "user2"), loginUser(t, "user4"), loginUser(t, "user5")
	get := func(session *TestSession, link string, status int) string {
		t.Helper()
		return session.MakeRequest(t, NewRequest(t, "GET", link), status).Body.String()
	}
	post := func(session *TestSession, link string, values map[string]string) string {
		t.Helper()
		resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", link, values), http.StatusSeeOther)
		return get(session, resp.Header().Get("Location"), http.StatusOK)
	}
	get(owner, "/user2/repo1/-/private", http.StatusNotFound)
	defer test.MockVariableValue(&setting.Branchroom.PrivateAreas, true)()
	assert.Contains(t, get(owner, "/user2/repo1/-/private", http.StatusOK), "Turn on a private area")
	get(stranger, "/user2/repo1/-/private", http.StatusNotFound)
	stranger.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/-/private", map[string]string{"name": "mine", "kind": "branch", "people": "user5", "role": "write"}), http.StatusNotFound)

	form := map[string]string{"name": "embargo", "kind": "branch", "people": "nobody-here", "role": "write"}
	assert.Contains(t, post(owner, "/user2/repo1/-/private", form), "no user called nobody-here")
	unittest.AssertNotExistsBean(t, &branchroom_model.Area{RepoID: 1})
	form["people"] = "user2, @user4"
	post(owner, "/user2/repo1/-/private", form)
	area := unittest.AssertExistsAndLoadBean(t, &branchroom_model.Area{RepoID: 1})
	hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
	assert.Contains(t, get(member, "/user2/repo1/issues", http.StatusOK), "embargo")
	assert.NotContains(t, get(stranger, "/user2/repo1/issues", http.StatusOK), "embargo")

	people := fmt.Sprintf("/user2/repo1/-/private/%d/people", area.ID)
	member.MakeRequest(t, NewRequestWithValues(t, "POST", people, map[string]string{"people": "user5", "role": "write"}), http.StatusNotFound)
	assert.Contains(t, post(owner, people, map[string]string{"people": "user5", "role": "read", "expires": "2001-01-01"}), "end date in the future")
	get(stranger, hidden.Link(), http.StatusNotFound)
	post(owner, people, map[string]string{"people": "user5", "role": "read"})
	get(stranger, hidden.Link()+"/issues", http.StatusOK)
	post(owner, people+"/remove", map[string]string{"user_id": "5"})
	get(stranger, hidden.Link()+"/issues", http.StatusNotFound)

	t.Run("Reports", func(t *testing.T) {
		get(stranger, "/user2/repo1/-/reports/new", http.StatusNotFound)
		post(owner, "/user2/repo1/-/private/readers", map[string]string{"people": "user4"})
		assert.Contains(t, get(stranger, "/user2/repo1/issues", http.StatusOK), "/user2/repo1/-/reports/new")
		report := map[string]string{"title": "Token in the logs", "content": "Run it twice", "version": "1.2"}
		assert.Contains(t, post(stranger, "/user2/repo1/-/reports", report), "Report sent")
		row := unittest.AssertExistsAndLoadBean(t, &branchroom_model.Report{RepoID: 1})
		link := "/user2/repo1/-/reports/" + row.PublicKey
		get(owner, link, http.StatusNotFound)
		assert.Contains(t, get(member, "/inbox?view=needs", http.StatusOK), link)
		assert.NotContains(t, get(owner, "/inbox?view=needs", http.StatusOK), link)
		assert.NotContains(t, get(stranger, "/inbox?view=needs", http.StatusOK), link)
		post(member, link+"/comment", map[string]string{"content": "Which version?"})
		assert.NotContains(t, get(member, "/inbox?view=needs", http.StatusOK), link)
		assert.Contains(t, get(stranger, "/inbox?view=needs", http.StatusOK), link)
		assert.NotContains(t, get(owner, "/user2/repo1/-/reports", http.StatusOK), row.Title)
		assert.Contains(t, get(member, "/user2/repo1/-/reports", http.StatusOK), row.Title)
		assert.Contains(t, get(member, link, http.StatusOK), "Run it twice")

		member.MakeRequest(t, NewRequestWithValues(t, "POST", link+"/accept", map[string]string{"area_id": strconv.FormatInt(area.ID, 10)}), http.StatusSeeOther)
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: hidden.ID})
		assert.Equal(t, row.Title, issue.Title)
		seen := get(stranger, link, http.StatusOK)
		assert.Contains(t, seen, "Accepted")
		assert.NotContains(t, seen, hidden.Name)
		assert.NotContains(t, seen, "embargo")
		assert.Contains(t, post(stranger, link+"/comment", map[string]string{"content": "More detail"}), "More detail")

		// a reader who runs the repository names who works on it
		post(owner, "/user2/repo1/-/private/readers", map[string]string{"people": "user2"})
		for range 4 {
			post(stranger, "/user2/repo1/-/reports", report)
		}
		next := unittest.AssertExistsAndLoadBean(t, &branchroom_model.Report{RepoID: 1, State: branchroom_model.ReportStateNew}, unittest.OrderBy("id"))
		owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/-/reports/"+next.PublicKey+"/accept", map[string]string{"people": "user2, user4"}), http.StatusSeeOther)
		next = unittest.AssertExistsAndLoadBean(t, &branchroom_model.Report{ID: next.ID, State: branchroom_model.ReportStateAccepted})
		started := unittest.AssertExistsAndLoadBean(t, &branchroom_model.Area{ID: next.AreaID})
		startedRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: started.HiddenRepoID})
		get(member, startedRepo.Link()+"/issues", http.StatusOK)
		get(stranger, startedRepo.Link()+"/issues", http.StatusNotFound)
		resp := stranger.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/-/reports", report), http.StatusOK)
		assert.Contains(t, resp.Body.String(), "Try again tomorrow")
	})

	remove := fmt.Sprintf("/user2/repo1/-/private/%d/delete", area.ID)
	assert.Contains(t, post(owner, remove, map[string]string{"confirm": "wrong"}), "embargo")
	assert.NotContains(t, post(owner, remove, map[string]string{"confirm": "embargo"}), "embargo")
	unittest.AssertNotExistsBean(t, &repo_model.Repository{ID: hidden.ID})
}

func TestPrivateAreaVisibility(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&setting.Metrics.EnabledIssueByRepository, true)()
		defer test.MockVariableValue(&setting.Metrics.EnabledIssueByLabel, true)()
		registry := prometheus.NewRegistry()
		registry.MustRegister(metrics.NewCollector())
		counts := func() map[string]float64 {
			families, err := registry.Gather()
			require.NoError(t, err)
			values := map[string]float64{}
			for _, family := range families {
				switch family.GetName() {
				case "gitea_repositories", "gitea_issues", "gitea_labels", "gitea_issues_by_label", "gitea_issues_by_repository":
					for _, sample := range family.Metric {
						key := family.GetName()
						for _, pair := range sample.Label {
							key += "/" + pair.GetValue()
						}
						values[key] = sample.Gauge.GetValue()
					}
				}
			}
			return values
		}
		before := counts()
		require.Positive(t, before["gitea_issues_by_label/label1"])
		require.Positive(t, before["gitea_issues_by_repository/user2/repo1"])
		require.Positive(t, before["gitea_labels"])
		parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		actions := parent.MustGetUnit(ctx, unit.TypeActions)
		actions.ActionsConfig().AddCollaborativeOwner(parent.OwnerID)
		require.NoError(t, repo_model.UpdateRepoUnitConfig(ctx, actions))
		_, area := newPrivateArea(t, privatearea.CreateOptions{Name: "visibility", Role: branchroom_model.AreaRoleWrite})
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})

		t.Run("ActionsSharing", func(t *testing.T) {
			other := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
			cfg := hidden.MustGetUnit(ctx, unit.TypeActions).ActionsConfig()
			assert.Empty(t, cfg.CollaborativeOwnerIDs)
			// stores created before sharing was removed can still have this setting
			cfg.AddCollaborativeOwner(other.OwnerID)
			allowed, err := access_model.CanReadWorkflowCrossRepo(ctx, hidden, &actions_model.ActionRun{RepoID: other.ID, Repo: other})
			require.NoError(t, err)
			assert.False(t, allowed)
			for _, source := range []*repo_model.Repository{other, hidden} {
				job := &actions_model.ActionRunJob{RepoID: source.ID}
				require.NoError(t, db.Insert(ctx, job))
				task := &actions_model.ActionTask{RepoID: source.ID, JobID: job.ID}
				task.GenerateAndFillToken()
				require.NoError(t, db.Insert(ctx, task))
				permission, err := access_model.GetActionsUserRepoPermission(ctx, hidden, user_model.NewActionsUser(), task.ID)
				require.NoError(t, err)
				assert.Equal(t, source.ID == hidden.ID, permission.CanRead(unit.TypeCode))
			}
		})

		t.Run("Artifacts", func(t *testing.T) {
			tests.PrepareArtifactsStorage(t)
			run := &actions_model.ActionRun{RepoID: hidden.ID, Index: 1}
			require.NoError(t, db.Insert(ctx, run))
			art := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionArtifact{ID: 23})
			art.ID, art.RepoID, art.RunID, art.RunAttemptID = 0, hidden.ID, run.ID, 0
			require.NoError(t, db.Insert(ctx, art))
			path := fmt.Sprintf("%s/actions/artifacts/%d", hidden.Link(), art.ID)
			resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos"+path+"/zip").AddBasicAuth("user4"), NoExpectedStatus)
			if assert.Equal(t, http.StatusOK, resp.Code) {
				assert.Equal(t, strings.Repeat("D", 1024), resp.Body.String())
			}
			preview := loginUser(t, "user4").MakeRequest(t, NewRequest(t, "GET", path+"/preview"), NoExpectedStatus)
			assert.Equal(t, http.StatusNotFound, preview.Code)
		})

		t.Run("Metrics", func(t *testing.T) {
			label := &issues_model.Label{RepoID: hidden.ID, Name: "private-label"}
			require.NoError(t, db.Insert(ctx, label))
			issue := &issues_model.Issue{RepoID: hidden.ID, Index: 100, PosterID: 4, Title: "private issue"}
			require.NoError(t, db.Insert(ctx, issue))
			require.NoError(t, db.Insert(ctx, &issues_model.IssueLabel{IssueID: issue.ID, LabelID: label.ID}))
			assert.Equal(t, before, counts())
			admin := activities_model.GetStatistic(ctx)
			assert.Equal(t, int64(before["gitea_repositories"])+1, admin.Counter.Repo)
			assert.Equal(t, int64(before["gitea_issues"])+1, admin.Counter.Issue)
		})

		t.Run("Stars", func(t *testing.T) {
			page := loginUser(t, "user4").MakeRequest(t, NewRequest(t, "GET", hidden.Link()), http.StatusOK)
			assert.Zero(t, NewHTMLParser(t, page.Body).Find(".forge-repo-star").Length())
			resp := MakeRequest(t, NewRequest(t, "PUT", "/api/v1/user/starred/"+hidden.FullName()).AddBasicAuth("user4"), NoExpectedStatus)
			assert.Equal(t, http.StatusForbidden, resp.Code)
			assert.False(t, repo_model.IsStaring(ctx, 4, hidden.ID))
		})

		t.Run("Notifications", func(t *testing.T) {
			admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
			reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 10})
			require.NoError(t, privatearea.SetPerson(ctx, parent, area, admin, reader, branchroom_model.AreaRoleRead, 0))
			issue := postAPI[structs.Issue](t, "user4", "/api/v1/repos/"+hidden.FullName()+"/issues", structs.CreateIssueOption{Title: "notification"}, http.StatusCreated)
			_, err := activities_model.CreateOrUpdateIssueNotifications(ctx, issue.ID, 0, 4, reader.ID)
			require.NoError(t, err)
			other := &activities_model.Notification{UserID: reader.ID, RepoID: parent.ID, IssueID: 1}
			require.NoError(t, db.Insert(ctx, other))
			n := &activities_model.Notification{UserID: reader.ID, RepoID: hidden.ID}
			unittest.AssertExistsAndLoadBean(t, n)
			require.NoError(t, privatearea.RemovePerson(ctx, area, admin, reader.ID))
			unittest.AssertNotExistsBean(t, n)
			unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{ID: other.ID})
		})

		t.Run("Archived", func(t *testing.T) {
			require.NoError(t, repo_model.SetArchiveRepoState(ctx, parent, true))
			defer func() { assert.NoError(t, repo_model.SetArchiveRepoState(ctx, parent, false)) }()
			httpStatus := func(name string) int {
				return MakeRequest(t, NewRequest(t, "GET", hidden.Link()+".git/info/refs?service=git-receive-pack").AddBasicAuth(name), NoExpectedStatus).Code
			}
			assert.Equal(t, http.StatusNotFound, httpStatus("user2"))
			assert.Equal(t, http.StatusForbidden, httpStatus("user4"))
			_, extra := private.ServCommand(ctx, 1, hidden.OwnerName, hidden.Name, perm.AccessModeWrite, "git-receive-pack", "")
			assert.Equal(t, http.StatusNotFound, extra.StatusCode)
		})

		t.Run("Holder", func(t *testing.T) {
			for _, suffix := range []string{"", "/repos", "/subscriptions", "/starred", "/activities/feeds"} {
				get := func(name string) string {
					resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/users/"+name+suffix).AddBasicAuth("user2"), NoExpectedStatus)
					assert.Equal(t, http.StatusNotFound, resp.Code, suffix)
					return resp.Body.String()
				}
				assert.Equal(t, get("absent-holder"), get(hidden.OwnerName), suffix)
			}
			MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/"+hidden.FullName()).AddBasicAuth("user4"), http.StatusOK)
		})

		t.Run("Topics", func(t *testing.T) {
			path := "/api/v1/repos/" + hidden.FullName() + "/topics"
			admin := loginUser(t, "user1")
			page := admin.MakeRequest(t, NewRequest(t, "GET", hidden.Link()), http.StatusOK)
			assert.Zero(t, NewHTMLParser(t, page.Body).Find("#manage_topic, #topic_edit").Length())
			admin.MakeRequest(t, NewRequestWithValues(t, "POST", hidden.Link()+"/topics", map[string]string{"topics": "private-topic"}), http.StatusForbidden)
			for _, req := range []*RequestWrapper{
				NewRequest(t, "PUT", path+"/private-topic"),
				NewRequestWithJSON(t, "PUT", path, structs.RepoTopicOptions{Topics: []string{"private-topic"}}),
			} {
				resp := MakeRequest(t, req.AddBasicAuth("user1"), NoExpectedStatus)
				assert.Equal(t, http.StatusForbidden, resp.Code)
			}
			unittest.AssertNotExistsBean(t, &repo_model.Topic{Name: "private-topic"})
		})
	})
}

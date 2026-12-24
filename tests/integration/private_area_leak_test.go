// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	activities_model "gitea.dev/models/activities"
	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	webhook_model "gitea.dev/models/webhook"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/mailer"
	"gitea.dev/services/mailer/sender"
	"gitea.dev/services/privatearea"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// one marker in everything private, looked for in everything people outside can open
func TestPrivateAreaLeaks(t *testing.T) {
	const marker = "zqxmarker"
	var mails []*sender.Message
	defer test.MockVariableValue(&mailer.SendAsync, func(messages ...*sender.Message) { mails = append(mails, messages...) })()
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		t.Cleanup(test.MockVariableValue(&setting.Branchroom.PrivateAreas, true))
		postAPI[structs.Repository](t, "user2", "/api/v1/orgs/org3/repos", structs.CreateRepoOption{Name: "open", AutoInit: true, DefaultBranch: "main"}, http.StatusCreated)
		parent := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "org3", Name: "open"})
		user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
		admin, orgOwner, member, unnamed, removed := user(1), user(2), user(4), user(8), user(10)
		for _, person := range []*user_model.User{member, unnamed, removed} {
			require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), parent, person, perm.AccessModeWrite))
		}
		everything := &webhook_module.HookEvent{SendEverything: true}
		for _, hook := range []*webhook_model.Webhook{{IsSystemWebhook: true}, {OwnerID: parent.OwnerID}, {RepoID: parent.ID}} {
			hook.URL, hook.ContentType, hook.IsActive, hook.HookEvent, hook.Type = "http://127.0.0.1:1/", webhook_model.ContentTypeJSON, true, everything, webhook_module.GITEA
			require.NoError(t, hook.UpdateEvent())
			require.NoError(t, webhook_model.CreateWebhook(t.Context(), hook))
		}
		publicIssue := postAPI[structs.Issue](t, "user2", "/api/v1/repos/org3/open/issues", structs.CreateIssueOption{Title: "public"}, http.StatusCreated)
		pages := []string{
			"/", "/org3", "/org3/open", "/org3/open/branches", "/org3/open/branches/list", "/org3/open/issues", "/org3/open/issues?q=overflow", "/org3/open/pulls", "/org3/open/pulls?state=all", "/org3/open/issues.md", "/org3/open/pulls.md",
			"/org3/open/issues/1", "/org3/open/issues/2", "/org3/open/pulls/2", "/org3/open/activity", "/org3/open/activity/contributors/data", "/org3/open/actions", "/org3/open/projects", "/org3/open/releases", "/org3/open/tags", "/org3/open/forks",
			"/org3/open/graph", "/org3/open/commits/branch/main", "/org3/open/search?q=overflow", "/org3/open/find/branch/main", "/org3/open/issues/search?q=overflow", "/org3/open/issues/suggestions?q=overflow", "/org3/open/compare/main...private/zqx",
			"/org3/open.rss", "/org3/open.atom", "/org3.rss", "/-/ownername.rss/user4", "/user4", "/user4?tab=activity", "/user4.rss", "/user10?tab=activity", "/-/ownername.atom/cearta-private",
			"/explore/repos?q=c", "/explore/repos?sort=newest", "/explore/users?q=cearta", "/explore/organizations?q=cearta", "/explore/code?q=overflow", "/issues", "/issues?type=all_open&q=overflow", "/pulls", "/pulls?type=all", "/issues/search?q=overflow",
			"/org/org3/issues", "/org/org3/pulls", "/org/org3/dashboard", "/org3/-/projects", "/org3/-/code?q=overflow", "/notifications", "/notifications?q=read", "/notifications/subscriptions", "/notifications/watching", "/inbox", "/repo/search?q=c&limit=50",
			"/user4/-/heatmap", "/user/settings/repos", "/org3/open/settings", "/org3/open/settings/branches", "/org3/open/settings/collaboration", "/org3/open/settings/lfs", "/org3/open/settings/actions/runners", "/org3/open/settings/actions/general", "/org3/open/-/private", "/org3/open/-/reports", "/org/org3/settings/actions/runners",
			"/org3/open/-/job_queue", "/org3/open/actions/job_queue", "/sitemap.xml", "/explore/repos/sitemap-1.xml", "/explore/users/sitemap-1.xml", "/org3/open/sitemap.xml",
			"/api/v1/repos/search?limit=50", "/api/v1/repos/issues/search?state=all&limit=50", "/api/v1/repos/issues/search?q=overflow", "/api/v1/repos/org3/open", "/api/v1/repos/org3/open/branches", "/api/v1/repos/org3/open/git/refs", "/api/v1/repos/org3/open/issues?state=all", "/api/v1/repos/org3/open/issues/1/timeline",
			"/api/v1/repos/org3/open/pulls?state=all", "/api/v1/repos/org3/open/actions/runs", "/api/v1/repos/org3/open/actions/tasks", "/api/v1/repos/org3/open/actions/artifacts", "/api/v1/repos/org3/open/activities/feeds", "/api/v1/repos/org3/open/private-areas", "/api/v1/repos/org3/open/notifications?all=true", "/api/v1/repos/org3/open/contributors",
			"/api/v1/orgs/org3/repos", "/api/v1/orgs/org3/activities/feeds", "/api/v1/orgs/org3/actions/runs", "/api/v1/orgs/org3/actions/runners", "/api/v1/notifications?all=true", "/api/v1/notifications/new", "/api/v1/user/repos", "/api/v1/user/inbox", "/api/v1/user/subscriptions", "/api/v1/user/issues", "/api/v1/users/search?q=cearta",
			"/api/v1/users/cearta-private", "/api/v1/users/cearta-private/repos", "/api/v1/users/user4/activities/feeds", "/api/v1/users/user4/heatmap", "/api/v1/users/user4/repos", "/api/v1/users/user4/subscriptions", "/api/v1/search/code?q=overflow", "/api/v1/topics/search?q=z",
			"/planning", "/planning?view=milestones", "/inbox?view=runs", "/inbox?tab=updates", "/org3/open/questions", "/org3/open/wiki?q=overflow", "/org3/open/settings/collaboration/why?user=user4", "/org3/open/settings/audit_logs", "/org/org3/settings/audit_logs",
		}
		type actor struct {
			name string
			user *user_model.User
		}
		outsiders := []actor{{"Anonymous", nil}, {"Stranger", user(5)}, {"UnnamedMember", unnamed}, {"OrganisationOwner", orgOwner}, {"Removed", removed}}
		sessions := map[string]*TestSession{"Member": loginUser(t, member.Name)}
		for _, a := range outsiders {
			if sessions[a.name] = emptyTestSession(t); a.user != nil {
				sessions[a.name] = loginUser(t, a.user.Name)
			}
		}
		open := func(name string, person *user_model.User, link string) (int, string) {
			req := NewRequest(t, "GET", link)
			if strings.HasPrefix(link, "/api/") {
				if person != nil {
					req.AddBasicAuth(person.Name)
				}
				resp := MakeRequest(t, req, NoExpectedStatus)
				return resp.Code, resp.Body.String()
			}
			resp := sessions[name].MakeRequest(t, req, NoExpectedStatus)
			return resp.Code, resp.Body.String()
		}

		area, err := privatearea.Create(t.Context(), parent, orgOwner, privatearea.CreateOptions{Name: marker, Role: branchroom_model.AreaRoleWrite, People: []*user_model.User{member, removed}})
		require.NoError(t, err)
		folder, err := privatearea.Create(t.Context(), parent, orgOwner, privatearea.CreateOptions{Name: marker + "folder", FolderPath: "docs/" + marker, Role: branchroom_model.AreaRoleWrite, People: []*user_model.User{member, removed}})
		require.NoError(t, err)
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
		hiddenFolder := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: folder.HiddenRepoID})

		// a runner anyone in the organisation controls must never be handed the private job
		orgToken, err := actions_model.NewRunnerToken(t.Context(), parent.OwnerID, 0)
		require.NoError(t, err)
		holderToken, err := actions_model.NewRunnerToken(t.Context(), hidden.OwnerID, 0)
		require.NoError(t, err)
		orgRunner, privateRunner := newMockRunner(), newMockRunner()
		orgRunner.doRegister(t, "org-runner", orgToken.Token, []string{"private-label"}, false)
		privateRunner.doRegister(t, marker+"-runner", holderToken.Token, []string{"private-label"}, false)

		remote := u.JoinPath("org3/open.git")
		remote.User = url.UserPassword(member.Name, userPassword)
		clone := filepath.Join(t.TempDir(), "member")
		requireGit(t, filepath.Dir(clone), "clone", remote.String(), clone)
		requireGit(t, clone, "config", "user.name", "Member")
		requireGit(t, clone, "config", "user.email", member.Email)
		requireGit(t, clone, "checkout", "-b", "private/"+marker)
		workflow := filepath.Join(clone, ".gitea", "workflows", marker+".yml")
		require.NoError(t, os.MkdirAll(filepath.Dir(workflow), 0o755))
		require.NoError(t, os.WriteFile(workflow, []byte("name: "+marker+"\non: push\njobs:\n  "+marker+":\n    runs-on: private-label\n    steps:\n      - run: echo "+marker+"\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(clone, marker+".txt"), []byte(marker+" overflow"), 0o600))
		requireGit(t, clone, "add", ".")
		requireGit(t, clone, "commit", "-m", marker+" overflow, closes org3/open#1")
		requireGit(t, clone, "push", "origin", "private/"+marker)
		secret := strings.TrimSpace(requireGit(t, clone, "rev-parse", "HEAD"))
		orgRunner.fetchNoTask(t)
		task := privateRunner.fetchTask(t)
		privateRunner.execTask(t, task, &mockTaskOutcome{result: runnerv1.Result_RESULT_FAILURE, logRows: []*runnerv1.LogRow{{Time: timestamppb.Now(), Content: marker}}})
		job := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RepoID: hidden.ID})

		api := "/api/v1/repos/" + hidden.FullName()
		body := marker + " overflow @user2 @user5 @user8 @user10 @org3/owners, see org3/open#1 and closes org3/open#1"
		issue := postAPI[structs.Issue](t, member.Name, api+"/issues", structs.CreateIssueOption{Title: marker, Body: body, Assignees: []string{removed.Name}}, http.StatusCreated)
		postAPI[structs.Comment](t, removed.Name, fmt.Sprintf("%s/issues/%d/comments", api, issue.Index), structs.CreateIssueCommentOption{Body: body}, http.StatusCreated)
		pull := postAPI[structs.PullRequest](t, member.Name, api+"/pulls", structs.CreatePullRequestOption{Head: "private/" + marker, Base: "main", Title: marker, Body: body}, http.StatusCreated)
		postAPI[structs.CommitStatus](t, member.Name, api+"/statuses/"+secret, structs.CreateStatusOption{State: commitstatus.CommitStatusSuccess, Context: marker, Description: marker}, http.StatusCreated)
		postAPI[structs.Issue](t, member.Name, "/api/v1/repos/"+hiddenFolder.FullName()+"/issues", structs.CreateIssueOption{Title: marker, Body: body}, http.StatusCreated)
		upload := new(bytes.Buffer)
		form := multipart.NewWriter(upload)
		part, err := form.CreateFormFile("attachment", marker+".txt")
		require.NoError(t, err)
		_, _ = part.Write([]byte(marker))
		contentType := form.FormDataContentType()
		require.NoError(t, form.Close())
		attachment := DecodeJSON(t, MakeRequest(t, NewRequestWithBody(t, "POST", fmt.Sprintf("%s/issues/%d/assets", api, issue.Index), upload).
			SetHeader("Content-Type", contentType).AddBasicAuth(member.Name), http.StatusCreated), &structs.Attachment{})

		t.Run("MemberSeesIt", func(t *testing.T) { // or everything below proves nothing
			for _, link := range []string{
				"/org3/open/issues", "/org3/open/pulls", "/org3/open/branches", "/org3/open", "/org3/open/-/private", "/api/v1/repos/org3/open/private-areas", "/api/v1/repos/issues/search?state=all&limit=50", "/issues/search?q=overflow",
				api + "/issues", api + "/pulls", api + "/actions/runs", hidden.Link() + "/raw/commit/" + secret + "/" + marker + ".txt", fmt.Sprintf("%s/actions/runs/%d/jobs/%d/logs", hidden.Link(), job.RunID, job.ID), "/attachments/" + attachment.UUID,
			} {
				status, body := open("Member", member, link)
				assert.Equal(t, http.StatusOK, status, link)
				assert.Contains(t, body, marker, link)
			}
		})
		require.NoError(t, db.Insert(t.Context(), &issues_model.Stopwatch{IssueID: issue.ID, UserID: removed.ID}))
		require.NoError(t, privatearea.RemovePerson(t.Context(), area, admin, removed.ID))
		require.NoError(t, privatearea.RemovePerson(t.Context(), folder, admin, removed.ID))
		// the public issue would count a private sub-issue for everyone
		postAPI[any](t, member.Name, "/api/v1/repos/org3/open/issues/1/sub_issues", structs.AddSubIssueOption{SubIssueIndex: issue.Index, Owner: hidden.OwnerName, Repo: hidden.Name}, http.StatusBadRequest)

		// anything the runner, notification and webhook queues still hold has to be out before looking
		require.NoError(t, queue.GetManager().FlushAll(t.Context(), 0))

		byID := []string{
			"/org3/open/commit/" + secret, "/org3/open/commit/" + secret + ".patch", "/org3/open/src/commit/" + secret, "/org3/open/raw/commit/" + secret + "/" + marker[:6] + ".txt", "/org3/open/archive/" + secret + ".zip", "/org3/open/compare/main..." + secret,
			"/api/v1/repos/org3/open/git/commits/" + secret, "/api/v1/repos/org3/open/commits/" + secret + "/status", "/api/v1/repos/org3/open/git/trees/" + secret, "/api/v1/repos/org3/open/archive/" + secret + ".zip", "/api/v1/repos/org3/open/statuses/" + secret,
			"/attachments/" + attachment.UUID, fmt.Sprintf("/api/v1/repositories/%d", hidden.ID), fmt.Sprintf("/api/v1/repositories/%d", hiddenFolder.ID), "/cearta-private", "/cearta-private?tab=activity",
			fmt.Sprintf("/org3/open/actions/runs/%d", job.RunID), fmt.Sprintf("/org3/open/actions/runs/%d/jobs/%d/logs", job.RunID, job.ID), fmt.Sprintf("/api/v1/repos/org3/open/actions/runs/%d", job.RunID), fmt.Sprintf("/api/v1/repos/org3/open/actions/jobs/%d/logs", job.ID),
		}
		direct := []string{
			"", "/issues", "/pulls", "/branches", "/actions", "/activity", "/settings", "/releases", "/fork", "/graph", "/commit/" + secret, "/archive/" + secret + ".zip", ".rss", ".git/info/refs?service=git-upload-pack", ".git/info/refs?service=git-receive-pack", "/-/private", "/-/reports",
			fmt.Sprintf("/issues/%d", issue.Index), fmt.Sprintf("/pulls/%d", pull.Index), fmt.Sprintf("/pulls/%d.diff", pull.Index), fmt.Sprintf("/-/publish/%d", pull.Index), fmt.Sprintf("/actions/runs/%d", job.RunID), fmt.Sprintf("/actions/runs/%d/jobs/%d/logs", job.RunID, job.ID), fmt.Sprintf("/actions/runs/%d/artifacts/log", job.RunID),
		}
		free := "/cearta-private/" + strings.Repeat("a", len(hidden.Name))
		for _, a := range outsiders {
			t.Run(a.name, func(t *testing.T) {
				look := func(link, answer string) {
					answer = strings.ToLower(answer)
					for _, private := range []string{marker, hidden.Name, hiddenFolder.Name} {
						if at := strings.Index(answer, private); at >= 0 {
							t.Errorf("%s shows %s: %q", link, private, answer[max(0, at-150):min(len(answer), at+150)])
						}
					}
				}
				for _, link := range slices.Concat(pages, byID) {
					status, answer := open(a.name, a.user, link)
					assert.Less(t, status, http.StatusInternalServerError, link)
					look(link, answer)
					if !strings.Contains(link, "cearta") {
						assert.NotContains(t, answer, "cearta-private", link)
					}
				}
				for _, prefix := range []string{"", "/api/v1/repos"} {
					for _, rest := range direct {
						status, answer := open(a.name, a.user, prefix+hidden.Link()+rest)
						freeStatus, freeAnswer := open(a.name, a.user, prefix+free+rest)
						assert.Equal(t, freeStatus, status, prefix+rest)
						assert.Equal(t, freeAnswer, strings.ReplaceAll(answer, hidden.Name, path.Base(free)), "%s%s must look like a repository that doesn't exist", prefix, rest)
					}
				}
				if a.user != nil {
					token := getUserToken(t, a.user.Name, auth_model.AccessTokenScopeAll)
					for tool, args := range map[string]map[string]any{
						"inbox": {}, "find_work": {"query": "state=all"}, "read_pr": {"owner": "cearta-private", "repo": hidden.Name, "index": pull.Index}, "get_job_logs": {"owner": "org3", "repo": "open", "job_id": job.ID},
						"compare": {"owner": "org3", "repo": "open", "base": "main", "head": secret},
					} {
						text, _ := callMCPTool(t, token, tool, args)
						assert.NotContains(t, text, marker, tool)
					}
				}
			})
		}
		t.Run("RemovedOverSSH", func(t *testing.T) {
			withKeyFile(t, "private-removed", func(keyFile string) {
				t.Run("AddKey", doAPICreateUserKey(NewAPITestContext(t, removed.Name, hidden.Name, auth_model.AccessTokenScopeWriteUser), "private-removed", keyFile))
				for _, command := range []string{"ls-remote", "push"} {
					try := func(repo string) string {
						out, err := gitIn(t, clone, command, createSSHUrl(repo+".git", u).String())
						require.Error(t, err)
						return strings.ReplaceAll(out, repo, "")
					}
					assert.Equal(t, try(free[1:]), try(hidden.FullName()), command)
				}
			})
		})
		t.Run("LeavesNothingBehind", func(t *testing.T) {
			var tasks []*webhook_model.HookTask
			require.NoError(t, db.GetEngine(t.Context()).Find(&tasks))
			require.NotEmpty(t, tasks, "the public issue should have reached the webhooks")
			for _, task := range tasks {
				assert.NotContains(t, task.PayloadContent, marker)
				assert.NotContains(t, task.PayloadContent, hidden.Name)
			}
			told := 0
			for _, mail := range mails {
				assert.NotContains(t, fmt.Sprint(mail.Subject, mail.Body, mail.Headers, mail.FromDisplayName), marker)
				if strings.Contains(mail.Body, hidden.Name) || strings.Contains(mail.Body, hiddenFolder.Name) {
					told++
					assert.True(t, strings.Contains(mail.To, member.Email) || strings.Contains(mail.To, removed.Email), mail.To)
				}
			}
			assert.Positive(t, told, "people in the area do get mail")
			assert.Equal(t, structs.StateOpen, DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/org3/open/issues/%d", publicIssue.Index)), http.StatusOK), &structs.Issue{}).State)
			unittest.AssertNotExistsBean(t, &issues_model.Comment{IssueID: publicIssue.ID})
			for _, a := range outsiders[1:4] {
				unittest.AssertNotExistsBean(t, &activities_model.Notification{UserID: a.user.ID, RepoID: hidden.ID})
			}
		})
	})
}

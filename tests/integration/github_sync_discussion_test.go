// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/queue"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/githubsync"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGitHubSyncDiscussions(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-all", repo_model.GitHubSyncAll)
	runGitHubSync(t, repo)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)

	// an issue here reaches GitHub with who wrote it and a marker, and is not copied back
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-all/issues", &api.CreateIssueOption{Title: "Written here", Body: "Body here for @user5, @octocat and `@user5`"}).AddTokenAuth(token), http.StatusCreated)
	runGitHubSync(t, repo)
	require.Len(t, f.issues, 1)
	remote := f.issues[1]
	assert.Equal(t, "Written here", remote.Title)
	assert.Contains(t, remote.Body, "for @\u2060user5, @octocat and `@user5`", "GitHub's user5 is somebody else")
	assert.Contains(t, remote.Body, "Written by user2 on Cearta")
	assert.Contains(t, remote.Body, "<!-- cearta-sync ")
	writes := f.writes
	runGitHubSync(t, repo)
	runGitHubSync(t, repo)
	assert.Equal(t, writes, f.writes, "an echo of our own write changes nothing")
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 1)
	local := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "Written here"})
	assert.Equal(t, "Body here for @user5, @octocat and `@user5`", local.Content, "the marker never shows here")

	// a comment on GitHub arrives, a comment here goes there
	f.edit(func(f *fakeGitHub) { f.addNote(1, "Reply on GitHub", fakeUser{"mona", 7}) })
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-all/issues/%d/comments", local.Index), &api.CreateIssueCommentOption{Body: "Reply here"}).AddTokenAuth(token), http.StatusCreated)
	runGitHubSync(t, repo)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: local.ID, Content: "Reply on GitHub", OriginalAuthor: "mona"})
	var mine *fakeNote
	for _, n := range f.notes {
		if strings.HasPrefix(n.Body, "Reply here") {
			mine = n
		}
	}
	require.NotNil(t, mine)
	runGitHubSync(t, repo)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: local.ID, Type: issues_model.CommentTypeComment}, 2)
	assert.Len(t, f.notes, 2)

	// both sides edit the same issue: the newer edit wins and the older one stays in the edit history here
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/gh-all/issues/%d", local.Index), &api.EditIssueOption{Body: new("Edited here")}).AddTokenAuth(token), http.StatusCreated)
	f.edit(func(f *fakeGitHub) {
		f.clock = time.Now().Truncate(time.Second).Add(time.Minute) // GitHub's edit is the later one
		f.issues[1].Body, f.issues[1].Updated = "Edited on GitHub", f.clock
	})
	runGitHubSync(t, repo)
	local = unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: local.ID})
	assert.Equal(t, "Edited on GitHub", local.Content)
	history, err := issues_model.FetchIssueContentHistoryList(ctx, local.ID, 0)
	require.NoError(t, err)
	assert.NotEmpty(t, history, "the edit made here is kept in the history")
	assert.Equal(t, "Edited on GitHub", f.issues[1].Body, "GitHub's newer edit is not overwritten")

	s := runGitHubSync(t, repo)
	pause := func(until timeutil.TimeStamp) {
		s.PausedUntil = until
		require.NoError(t, repo_model.UpdateGitHubSyncCols(ctx, s, "paused_until"))
	}
	// a crash after GitHub stored a comment but before it was recorded here does not send it twice
	sendOnce := func() {
		require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second))
		f.edit(func(f *fakeGitHub) {
			f.dropped = true
			f.clock = f.clock.Add(-time.Second) // the write lands in the same second as the previous update
		})
		pause(0)
		require.Contains(t, runGitHubSync(t, repo).LastError, "502")
	}
	pause(timeutil.TimeStampNow().Add(3600))
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-all/issues/%d/comments", local.Index), &api.CreateIssueCommentOption{Body: "Sent once"}).AddTokenAuth(token), http.StatusCreated)
	sendOnce()
	f.edit(func(f *fakeGitHub) {
		n := f.notes[f.nextID]
		copied := *n
		copied.ID, copied.User = 1000, mona
		copied.Body = strings.Replace(n.Body, "Sent once", "Another reply", 1)
		f.notes[copied.ID] = &copied
		n.Body = strings.Replace(n.Body, "Sent once", "Edited before retry", 1)
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	require.Len(t, f.notes, 4)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: local.ID, OriginalAuthor: mona.Login, Content: "Another reply"})
	assert.Contains(t, f.notes[f.nextID].Body, "Edited before retry")
	unittest.AssertCount(t, &issues_model.Comment{IssueID: local.ID, Content: "Edited before retry"}, 1)

	// an approval here becomes a comment on GitHub unless the token's own account made it, an agent's never approves
	head := f.commit("feature", f.revParse("refs/heads/main"), "feature.txt", "x")
	f.git("update-ref", "refs/pull/2/head", head)
	f.edit(func(f *fakeGitHub) {
		f.issues[2] = &fakeIssue{Number: 2, Title: "From GitHub", State: "open", User: fakeUser{"mona", 7}, Created: f.tick(), Head: "feature", Base: "main", HeadSHA: head}
		f.issues[2].Updated = f.clock
	})
	runGitHubSync(t, repo)
	pull := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "From GitHub"})
	pause(timeutil.TimeStampNow().Add(3600)) // the review would be sent before it is credited below
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-all/pulls/%d/reviews", pull.Index), &api.CreatePullReviewOptions{Event: api.ReviewStateApproved, Body: "Ship it"}).AddTokenAuth(token), http.StatusOK)
	review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pull.ID, Type: issues_model.ReviewTypeApprove})
	require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "review", TargetID: review.ID, Agent: "helper-bot"}))
	sendOnce()
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	require.Len(t, f.reviews[2], 1)
	assert.Equal(t, "COMMENTED", f.reviews[2][0].State)
	assert.Contains(t, f.reviews[2][0].Body, "Approved by the agent helper-bot for user2 on Cearta")
	runGitHubSync(t, repo)
	assert.Len(t, f.reviews[2], 1)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.ID}, 1) // our own review is not copied back

	f.commit("another", head, "another.txt", "y")
	require.Empty(t, runGitHubSync(t, repo).LastError)
	pause(timeutil.TimeStampNow().Add(3600))
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-all/pulls", &api.CreatePullRequestOption{
		Head: "another", Base: "main", Title: "Opened here",
	}).AddTokenAuth(token), http.StatusCreated)
	sendOnce()
	f.edit(func(f *fakeGitHub) { f.issues[3].Title = "Renamed before retry" })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	require.Len(t, f.issues, 3)
	assert.Equal(t, "Renamed before retry", f.issues[3].Title)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "Renamed before retry"})
	assert.Equal(t, "another", f.issues[3].Head)
	unittest.AssertCount(t, &issues_model.PullRequest{BaseRepoID: repo.ID}, 2)
	left, err := repo_model.FindPendingGitHubSyncItems(ctx, repo.ID)
	require.NoError(t, err)
	assert.Empty(t, left)
}

func testGitHubSyncEdits(t *testing.T) {
	repo, f, _ := newGitHubSyncRepo(t, "gh-edits", repo_model.GitHubSyncAll)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	edit := func(path string, body any, status int) {
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/gh-edits/issues/"+path, body).AddTokenAuth(token), status)
	}
	f.edit(func(f *fakeGitHub) {
		f.addIssue(1, "Old title", fakeUser{"mona", 7})
		f.addIssue(2, "Newer", fakeUser{"mona", 7})
	})
	runGitHubSync(t, repo)

	// a title changed there and a state changed here are two changes, neither takes the other back
	s, err := repo_model.GetGitHubSync(t.Context(), repo.ID)
	require.NoError(t, err)
	s.PausedUntil = timeutil.TimeStampNow().Add(3600) // both happen between two syncs
	require.NoError(t, repo_model.UpdateGitHubSyncCols(t.Context(), s, "paused_until"))
	f.edit(func(f *fakeGitHub) { f.issues[1].Title, f.issues[1].Updated = "Better title", f.tick() })
	edit("1", &api.EditIssueOption{State: new("closed")}, http.StatusCreated)
	s.PausedUntil = 0
	require.NoError(t, repo_model.UpdateGitHubSyncCols(t.Context(), s, "paused_until"))
	runGitHubSync(t, repo)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1})
	assert.Equal(t, []any{"Better title", "Better title", "closed", true}, []any{f.issues[1].Title, issue.Title, f.issues[1].State, issue.IsClosed})

	// an edited comment is sent although its issue did not change, and one deleted on GitHub holds nothing up
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-edits/issues/1/comments", &api.CreateIssueCommentOption{Body: "First words"}).AddTokenAuth(token), http.StatusCreated)
	runGitHubSync(t, repo)
	comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: issue.ID, Content: "First words"})
	_, err = db.GetEngine(t.Context()).Exec("UPDATE issue SET updated_unix = updated_unix - 1000 WHERE id = ?", issue.ID)
	require.NoError(t, err)
	edit("2", &api.EditIssueOption{Title: "Newest"}, http.StatusCreated)
	runGitHubSync(t, repo)
	edit(fmt.Sprintf("comments/%d", comment.ID), &api.EditIssueCommentOption{Body: "Second thoughts"}, http.StatusOK)
	runGitHubSync(t, repo)
	require.Len(t, f.notes, 1)
	for _, note := range f.notes {
		assert.Contains(t, note.Body, "Second thoughts")
	}
	f.edit(func(f *fakeGitHub) { clear(f.notes) })
	edit(fmt.Sprintf("comments/%d", comment.ID), &api.EditIssueCommentOption{Body: "Third"}, http.StatusOK)
	runGitHubSync(t, repo)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
}

func testGitHubSyncMoved(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-moved", repo_model.GitHubSyncAll)
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	comment := func(index int, body string) {
		MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-moved/issues/%d/comments", index), &api.CreateIssueCommentOption{Body: body}).AddTokenAuth(token), http.StatusCreated)
	}
	f.edit(func(f *fakeGitHub) {
		f.addIssue(1, "Transferred", fakeUser{"mona", 7})
		f.addIssue(2, "Deleted", fakeUser{"mona", 7})
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)

	// GitHub redirects a transferred issue to another repository, which may be public
	f.edit(func(f *fakeGitHub) { f.gone[1], f.gone[2] = http.StatusMovedPermanently, http.StatusGone })
	comment(1, "Only for the project")
	comment(2, "Too late")
	runGitHubSync(t, repo)
	assert.Empty(t, runGitHubSync(t, repo).LastError, "it is reported once")
	assert.Empty(t, f.posts, "nothing follows the issue to the other repository")
	assert.Empty(t, f.notes)
	pendingItems, err := repo_model.FindPendingGitHubSyncItems(ctx, repo.ID)
	require.NoError(t, err)
	assert.Empty(t, pendingItems)

	// a renamed repository stays the same one, also when it is connected again
	f.edit(func(f *fakeGitHub) {
		clear(f.gone)
		f.rename(f.owner, "gh-moved-on")
	})
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-moved/issues", &api.CreateIssueOption{Title: "Made here"}).AddTokenAuth(token), http.StatusCreated)
	s := runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, "octo/gh-moved-on", s.FullName())
	require.NoError(t, githubsync.Disconnect(ctx, repo))
	f.edit(func(f *fakeGitHub) { f.rename(f.owner, "gh-moved-twice") })
	_, err = githubsync.Connect(ctx, user, repo, githubsync.ConnectOptions{Repository: "octo/gh-moved-twice", Token: f.token, Mode: repo_model.GitHubSyncAll})
	require.NoError(t, err)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID}, 3)
	assert.Len(t, f.issues, 3)

	f.edit(func(f *fakeGitHub) { f.rename("newowner", f.name) })
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	assert.Equal(t, "newowner/gh-moved-twice", s.FullName())

	f.edit(func(f *fakeGitHub) { f.name = "missing" })
	assert.Contains(t, runGitHubSync(t, repo).LastError, githubsync.ErrNotFound.Error())
	f.edit(func(f *fakeGitHub) { f.name, f.archive = "gh-moved-twice", true })
	assert.Contains(t, runGitHubSync(t, repo).LastError, "archived")
	require.NoError(t, githubsync.SetMode(ctx, repo, repo_model.GitHubSyncFollow))
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	f.edit(func(f *fakeGitHub) { f.archive = false })
	require.NoError(t, githubsync.SetMode(ctx, repo, repo_model.GitHubSyncAll))
	runGitHubSync(t, repo)

	// another repository under the same name is a stranger
	f.edit(func(f *fakeGitHub) {
		f.id, f.issues = 99, map[int]*fakeIssue{}
		f.addIssue(1, "Something else", fakeUser{"mona", 7})
	})
	writes := f.writes
	comment(1, "For the old project")
	assert.Contains(t, runGitHubSync(t, repo).LastError, "another repository on GitHub has this name now")
	assert.Equal(t, writes, f.writes)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "Transferred"})

	// what is private here never goes to a public repository, also when only its owner is private
	f.edit(func(f *fakeGitHub) { f.id, f.private = 77, false })
	assert.Contains(t, runGitHubSync(t, repo).LastError, "the GitHub repository is public")
	assert.Equal(t, writes, f.writes)
	hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 40})
	require.False(t, hidden.IsPrivate)
	_, err = githubsync.Connect(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}), hidden, githubsync.ConnectOptions{Repository: f.owner + "/" + f.name, Token: f.token, Mode: repo_model.GitHubSyncAll})
	require.ErrorIs(t, err, githubsync.ErrVisibility)

	f.edit(func(f *fakeGitHub) { f.private = true })
	_, err = githubsync.Connect(ctx, user, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), githubsync.ConnectOptions{Repository: f.owner + "/" + f.name, Token: f.token, Mode: repo_model.GitHubSyncFollow})
	require.ErrorIs(t, err, githubsync.ErrPublicHere)

	// nor the other way round, also when the repository here is made public later
	repo.IsPrivate = false
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_private"))
	assert.Contains(t, runGitHubSync(t, repo).LastError, githubsync.ErrPublicHere.Error())
}

// anyone who can comment on GitHub can read a marker there and write their own
func testGitHubSyncUntrusted(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-untrusted", repo_model.GitHubSyncAll)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-untrusted/issues", &api.CreateIssueOption{Title: "Ours"}).AddTokenAuth(token), http.StatusCreated)
	s := runGitHubSync(t, repo)
	victim := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: 2}) // in another repository
	victimIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	mona := fakeUser{"mona", 7}
	var note *fakeNote
	f.edit(func(f *fakeGitHub) {
		note = f.addNote(1, fmt.Sprintf("mine\n\n<!-- cearta-sync %s comment %d -->", s.Marker, victim.ID), mona)
		f.issues[2] = &fakeIssue{Number: 2, Title: "forged", Body: fmt.Sprintf("mine\n\n<!-- cearta-sync %s issue %d -->", s.Marker, victimIssue.ID), State: "open", User: mona, Created: f.tick()}
		f.issues[2].Updated = f.clock
	})
	runGitHubSync(t, repo)
	f.edit(func(f *fakeGitHub) {
		note.Body = strings.Replace(note.Body, "mine", "overwritten", 1)
		f.issues[2].Body, f.issues[2].State = strings.Replace(f.issues[2].Body, "mine", "overwritten", 1), "closed"
		note.Updated = f.tick()
		f.issues[1].Updated, f.issues[2].Updated = f.clock, f.clock
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Equal(t, victim.Content, unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: victim.ID}).Content, "a forged marker reaches a comment in another repository")
	assert.Equal(t, victimIssue.Content, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: victimIssue.ID}).Content, "a forged marker reaches an issue in another repository")
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{OriginalAuthor: "mona", Content: "overwritten"})
	unittest.AssertCount(t, &issues_model.Issue{RepoID: repo.ID, Title: "forged", IsClosed: true}, 1)
	fresh := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
	assert.Equal(t, 1, fresh.NumClosedIssues)
	assert.Equal(t, 1, fresh.NumOpenIssues)

	require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second))
	found := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/gh-untrusted/issues?state=all&q=forged").AddTokenAuth(token), http.StatusOK), []*api.Issue{})
	assert.Len(t, found, 1, "an imported issue can be searched")

	// something deleted here does not stop the sync when GitHub edits it
	local := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{OriginalAuthor: "mona", Content: "overwritten"})
	require.NoError(t, issues_model.DeleteComment(ctx, local))
	f.edit(func(f *fakeGitHub) {
		note.Body, note.Updated = "edited after it was deleted here", f.tick()
		f.addNote(1, "after the deleted one", mona)
	})
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
	unittest.AssertCount(t, &issues_model.Comment{OriginalAuthor: "mona", Content: "after the deleted one"}, 1)
	forged := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Title: "forged"})
	require.NoError(t, issue_service.DeleteIssue(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), forged))
	f.edit(func(f *fakeGitHub) {
		f.issues[2].Title, f.issues[2].Updated = "edited after it was deleted here", f.tick()
	})
	s = runGitHubSync(t, repo)
	assert.Empty(t, s.LastError)
}

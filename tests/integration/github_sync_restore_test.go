// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/queue"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGitHubSyncRestore(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-restore", repo_model.GitHubSyncAll)
	head := f.commit("topic", f.revParse("refs/heads/main"), "feature.txt", "here")
	before := runGitHubSync(t, repo)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteRepository)
	post := func(path string, body any, status int) {
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/gh-restore/"+path, body).AddTokenAuth(token), status)
	}
	post("pulls", &api.CreatePullRequestOption{Head: "topic", Base: "main", Title: "Sent here", Body: "Please review"}, http.StatusCreated)
	post("issues/1/comments", &api.CreateIssueCommentOption{Body: "Same comment"}, http.StatusCreated)
	post("pulls/1/reviews", &api.CreatePullReviewOptions{
		Event: api.ReviewStateComment, Body: "Same review", CommitID: head,
		Comments: []api.CreatePullReviewComment{
			{Path: "feature.txt", Body: "Same line", NewLineNum: 1},
			{Path: "README.md", Body: "Outside the diff", NewLineNum: 1},
		},
	}, http.StatusOK)
	require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second))
	require.Empty(t, runGitHubSync(t, repo).LastError)
	require.Empty(t, runGitHubSync(t, repo).LastError)
	require.Len(t, f.issues, 1)
	require.Len(t, f.notes, 1)
	require.Len(t, f.reviews[1], 1)
	require.Len(t, f.lines, 1)
	writes := f.writes

	// restore the local work from before its first export
	var sent []*repo_model.GitHubSyncItem
	require.NoError(t, db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Find(&sent))
	require.Len(t, sent, 4)
	for _, item := range sent {
		require.NoError(t, repo_model.DeleteGitHubSyncItem(ctx, item))
	}
	f.edit(func(f *fakeGitHub) {
		f.issues[1].State, f.issues[1].Updated = "closed", f.tick()
		for _, note := range f.notes {
			copied := *note
			copied.ID, copied.User = 1000, mona // another author copied the marker and text
			f.notes[copied.ID] = &copied
			break
		}
	})
	require.NoError(t, repo_model.UpdateGitHubSyncCols(ctx, before, "cursor", "local_cursor"))
	tip := f.commit("main", "", "after.txt", "after backup")
	for range 2 {
		assert.Empty(t, runGitHubSync(t, repo).LastError)
	}
	assert.Equal(t, tip, localHead(t, repo, "main"))
	assert.Equal(t, writes, f.writes)
	assert.Len(t, f.issues, 1)
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 1}).IsClosed)
	assert.Len(t, f.notes, 2)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: importedPull(t, repo, 1).IssueID, OriginalAuthor: mona.Login, Content: "Same comment"}, 1)
	assert.Len(t, f.reviews[1], 1)
	assert.Len(t, f.lines, 1)
	unittest.AssertCount(t, &issues_model.PullRequest{BaseRepoID: repo.ID}, 1)
	for _, item := range sent {
		found, err := repo_model.GetGitHubSyncItemByRemote(ctx, repo.ID, item.Kind, item.RemoteID)
		require.NoError(t, err)
		require.NotNil(t, found)
		assert.Equal(t, item.LocalID, found.LocalID, item.Kind)
	}

	// the restored rows predate the mapping, but GitHub still has the exported version
	pull := importedPull(t, repo, 1)
	old := timeutil.TimeStampNow().Add(-3 * 3600)
	_, err := db.GetEngine(ctx).ID(pull.IssueID).Cols("name", "updated_unix").NoAutoTime().Update(&issues_model.Issue{Title: "Old title", UpdatedUnix: old})
	require.NoError(t, err)
	for _, item := range sent {
		switch item.Kind {
		case repo_model.GitHubItemComment, repo_model.GitHubItemCode:
			_, err = db.GetEngine(ctx).ID(item.LocalID).Cols("content", "updated_unix").NoAutoTime().Update(&issues_model.Comment{Content: "Old comment", UpdatedUnix: old})
		case repo_model.GitHubItemReview:
			_, err = db.GetEngine(ctx).ID(item.LocalID).Cols("content", "updated_unix").NoAutoTime().Update(&issues_model.Review{Content: "Old review", UpdatedUnix: old})
			require.NoError(t, err)
			_, err = db.GetEngine(ctx).Where("review_id = ? AND type = ?", item.LocalID, issues_model.CommentTypeReview).Cols("content", "updated_unix").NoAutoTime().Update(&issues_model.Comment{Content: "Old review", UpdatedUnix: old})
		}
		require.NoError(t, err)
	}
	require.NoError(t, repo_model.UpdateGitHubSyncCols(ctx, before, "cursor", "local_cursor"))
	require.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Equal(t, writes, f.writes)
	assert.Equal(t, "Sent here", f.issues[1].Title)
	assert.Equal(t, "Sent here", unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pull.IssueID}).Title)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: pull.IssueID, Content: "Old comment"}, 0)
	unittest.AssertCount(t, &issues_model.Review{IssueID: pull.IssueID, Content: "Same review"}, 1)

	// a genuine local edit after the mapping still goes out
	_, err = db.GetEngine(ctx).ID(pull.IssueID).Cols("name", "updated_unix").NoAutoTime().Update(&issues_model.Issue{Title: "After recovery", UpdatedUnix: timeutil.TimeStampNow().Add(1)})
	require.NoError(t, err)
	require.Empty(t, runGitHubSync(t, repo).LastError)
	assert.Equal(t, "After recovery", f.issues[1].Title)
	writes++
	assert.Equal(t, writes, f.writes)

	// number 2 was issued on both sites before the restored site next polled
	before = runGitHubSync(t, repo)
	before.PausedUntil = timeutil.TimeStampNow().Add(3600)
	require.NoError(t, repo_model.UpdateGitHubSyncCols(ctx, before, "paused_until"))
	post("issues", &api.CreateIssueOption{Title: "New local issue"}, http.StatusCreated)
	require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second))
	f.edit(func(f *fakeGitHub) {
		pull := f.addPull(2, "Missing from the backup", "later", "main", f.me)
		pull.Body = fmt.Sprintf("After backup\n\n<!-- cearta-sync %s issue 999999 -->", before.Marker)
		f.addNote(2, fmt.Sprintf("Also later\n\n<!-- cearta-sync %s comment 999999 -->", before.Marker), f.me)
	})
	before.PausedUntil = 0
	require.NoError(t, repo_model.UpdateGitHubSyncCols(ctx, before, "paused_until"))
	for range 2 {
		require.Empty(t, runGitHubSync(t, repo).LastError)
	}
	require.Len(t, f.issues, 3)
	assert.Equal(t, "New local issue", f.issues[3].Title)
	assert.Equal(t, "Missing from the backup", f.issues[2].Title)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: repo.ID, Index: 2, Title: "New local issue"})
	later := importedPull(t, repo, 3)
	unittest.AssertCount(t, &issues_model.Comment{IssueID: later.IssueID, Content: "Also later"}, 1)
	assert.Equal(t, writes+1, f.writes)
}

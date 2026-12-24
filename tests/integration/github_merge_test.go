// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/githubsync"
	"gitea.dev/services/mergequeue"
	pull_service "gitea.dev/services/pull"
	commitstatus_service "gitea.dev/services/repository/commitstatus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGitHubWorkMerge(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-merge", repo_model.GitHubSyncWork)
	f.edit(func(f *fakeGitHub) {
		f.addPull(1, "First", "first", "main", mona)
		f.addPull(2, "Second", "second", "main", mona)
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	merge := func(index int, sha string, status int) *api.APIError {
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/gh-merge/pulls/%d/merge", index), map[string]any{"Do": "squash", "head_commit_id": sha}).AddTokenAuth(token), status)
		return DecodeJSON(t, resp, &api.APIError{})
	}
	main, first := localHead(t, repo, "main"), f.revParse("refs/heads/first")
	merge(1, first, http.StatusForbidden)
	assert.Empty(t, f.posts, "nobody else's token is used")
	linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	merge(1, main, http.StatusConflict)
	assert.Empty(t, f.posts, "a commit the person did not see is refused here")

	merge(1, first, http.StatusAccepted)
	merge(1, first, http.StatusBadRequest)
	assert.Len(t, f.posts, 1)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.False(t, importedPull(t, repo, 1).HasMerged)
	assert.Equal(t, main, localHead(t, repo, "main"))
	page := loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", "/user2/gh-merge/pulls/1"), http.StatusOK).Body.String()
	assert.Contains(t, page, "Waiting for GitHub to merge this")
	assert.Error(t, githubsync.Disconnect(ctx, repo), "GitHub still has an open request")
	t.Run("Refused", func(t *testing.T) {
		other := newFakeGitHub(t, "octo", "gh-merge-other")
		other.id = 78
		_, err := githubsync.Connect(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), repo, githubsync.ConnectOptions{Repository: "octo/gh-merge-other", Token: other.token, Mode: repo_model.GitHubSyncWork})
		require.Error(t, err)
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, repo.ID, repo_model.GitHubItemIssue, importedPull(t, repo, 1).IssueID)
		require.NoError(t, err)
		require.NotNil(t, item, "a refused connection forgets nothing")
	})

	f.edit(func(f *fakeGitHub) { f.land("merge-1") })
	runGitHubSync(t, repo)
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	merged := importedPull(t, repo, 1)
	assert.True(t, merged.HasMerged)
	assert.Equal(t, f.revParse("refs/heads/main"), merged.MergedCommitID)
	assert.Equal(t, merged.MergedCommitID, localHead(t, repo, "main"))
	assert.EqualValues(t, 2, merged.MergerID)

	// GitHub's reason is shown, and an answer that got lost is looked up instead of asking twice
	second := f.revParse("refs/heads/second")
	f.edit(func(f *fakeGitHub) { f.refuse = "Required review is missing" })
	assert.Contains(t, merge(2, second, http.StatusConflict).Message, "Required review is missing")
	f.edit(func(f *fakeGitHub) { f.refuse, f.dropped, f.posts = "", true, nil })
	merge(2, second, http.StatusAccepted)
	runGitHubSync(t, repo)
	merge(2, second, http.StatusBadRequest)
	assert.Len(t, f.posts, 1)
	f.edit(func(f *fakeGitHub) { f.land("merge-2") })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.True(t, importedPull(t, repo, 2).HasMerged)

	// the project's token may only read, and GitHub's queue can let go of a pull request without a word
	f.edit(func(f *fakeGitHub) { f.addPull(3, "Third", "third", "main", mona) })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	third := importedPull(t, repo, 3)
	state := func(want repo_model.GitHubMergeState) string {
		assert.Empty(t, runGitHubSync(t, repo).LastError)
		found, err := repo_model.GetGitHubMerge(ctx, third.ID)
		require.NoError(t, err)
		assert.Equal(t, want, found.State)
		return found.Message
	}
	merge(3, f.revParse("refs/heads/third"), http.StatusAccepted)
	f.edit(func(f *fakeGitHub) {
		f.reader, f.refuse = true, "A required check failed"
		f.merges["merge-3"].State = "failed"
	})
	assert.Equal(t, "A required check failed", state(repo_model.GitHubMergeFailed))
	f.edit(func(f *fakeGitHub) { f.refuse = "" })
	merge(3, f.revParse("refs/heads/third"), http.StatusAccepted)
	f.edit(func(f *fakeGitHub) { f.merges["merge-4"].State = "enqueued" })
	state(repo_model.GitHubMergeEnqueued)
	state(repo_model.GitHubMergeEnqueued)
	f.edit(func(f *fakeGitHub) { f.merges["merge-4"].State = "removed" })
	assert.Contains(t, state(repo_model.GitHubMergeFailed), "left GitHub's merge queue")

	merge(3, f.revParse("refs/heads/third"), http.StatusAccepted)
	f.edit(func(f *fakeGitHub) {
		f.reader = false
		delete(f.people, "token-of-two")
	})
	state(repo_model.GitHubMergePending)
	account, err := repo_model.GetGitHubAccount(ctx, 2)
	require.NoError(t, err)
	assert.True(t, account.Rejected)
	f.edit(func(f *fakeGitHub) {
		f.issues[3].State, f.issues[3].Updated = "closed", f.tick()
	})
	assert.Contains(t, state(repo_model.GitHubMergeFailed), "closed")
	assert.False(t, importedPull(t, repo, 3).HasMerged)
	require.NoError(t, githubsync.Disconnect(ctx, repo))
}

// the local merge queue only runs while both sides are in charge
func testGitHubWorkQueue(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-queue", repo_model.GitHubSyncAll)
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	f.edit(func(f *fakeGitHub) {
		f.addPull(1, "First", "first", "main", mona)
		f.addPull(2, "Second", "second", "main", mona)
		f.addPull(3, "Third", "third", "main", mona)
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	rule := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "main", ProtectedBranchConfig: git_model.ProtectedBranchConfig{RequireMergeQueue: true, MergeQueue: git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())}}
	rule.MergeQueue.GroupingStrategy, rule.MergeQueue.MinEntriesToMerge, rule.MergeQueue.MaxEntriesToMerge = git_model.MergeQueueGroupingBatch, 2, 2
	require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
	enqueue := func(index int64) {
		_, _, err := mergequeue.Enqueue(ctx, user, importedPull(t, repo, index), false, "", false)
		require.NoError(t, err)
	}
	reported := func(index int64) (result map[string]any) {
		sha := importedPull(t, repo, index).HeadBranch
		assert.Eventually(t, func() bool {
			f.edit(func(f *fakeGitHub) {
				if results := f.results[f.issues[int(index)].HeadSHA]; len(results) > 0 {
					result = results[0]
				}
			})
			return result != nil
		}, 5*time.Second, 20*time.Millisecond, sha)
		return result
	}
	enqueue(1)
	enqueue(2)
	flushMergeQueue(t)
	assert.True(t, importedPull(t, repo, 1).HasMerged)
	result := reported(1)
	assert.Equal(t, githubsync.BatchContext, result["context"])
	assert.Equal(t, "success", result["state"])
	assert.Equal(t, "Passed the merge queue together with #2", result["description"])
	assert.Contains(t, result["target_url"], "/user2/gh-queue/pulls/1")
	reported(2)

	rule.EnableStatusCheck, rule.StatusCheckContexts, rule.MergeQueue.MinEntriesToMerge = true, []string{"ci"}, 1
	require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
	third := importedPull(t, repo, 3)
	fail := func(sha string) {
		require.NoError(t, commitstatus_service.CreateCommitStatus(ctx, repo, user, sha, &git_model.CommitStatus{State: commitstatus.CommitStatusFailure, Context: "ci"}))
	}
	require.NoError(t, commitstatus_service.CreateCommitStatus(ctx, repo, user, f.issues[3].HeadSHA, &git_model.CommitStatus{State: commitstatus.CommitStatusSuccess, Context: "ci"}))
	enqueue(3)
	flushMergeQueue(t)
	fail(unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{PullID: third.ID}).GroupHeadSHA)
	flushMergeQueue(t)
	assert.Equal(t, "failure", reported(3)["state"])
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	unittest.AssertNotExistsBean(t, &git_model.CommitStatus{RepoID: repo.ID, Context: "GitHub: " + githubsync.BatchContext})

	// a commit message that may become public on GitHub has no link to this site
	gitRepo, err := git.OpenRepository(ctx, repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	body := func() string {
		_, body, err := pull_service.GetDefaultMergeMessage(ctx, gitRepo, importedPull(t, repo, 3), repo_model.MergeStyleMerge)
		require.NoError(t, err)
		return body
	}
	assert.Contains(t, body(), "Reviewed-on: ")
	repo.IsPrivate = false
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo, "is_private"))
	assert.NotContains(t, body(), "Reviewed-on: ")
}

func testGitHubWorkStacks(t *testing.T) {
	ctx := t.Context()
	repo, f, _ := newGitHubSyncRepo(t, "gh-stack", repo_model.GitHubSyncWork)
	f.edit(func(f *fakeGitHub) {
		f.issues[1] = &fakeIssue{Number: 1, Title: "Not in it", State: "open", User: mona, Created: f.tick()}
		f.issues[1].Updated = f.clock
		f.addPull(2, "Bottom", "bottom", "main", mona)
		f.addPull(3, "Top", "top", "bottom", mona)
	})
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	user := linkGitHubAccount(t, f, 2, fakeUser{"two", 502})
	loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", "/user2/gh-stack/pulls/2"), http.StatusOK)
	send := func() bool {
		sent, err := githubsync.SendStack(ctx, user, repo, importedPull(t, repo, 3))
		require.NoError(t, err)
		return sent
	}
	loginUser(t, "user2").MakeRequest(t, NewRequest(t, "POST", "/user2/gh-stack/pull/3/stack/github"), http.StatusOK)
	require.Len(t, f.stacks, 1)
	assert.Equal(t, []int{2, 3}, f.stacks[0].Pulls)
	assert.False(t, send(), "GitHub has it already")
	f.edit(func(f *fakeGitHub) { f.addPull(4, "Roof", "roof", "top", mona) })
	assert.Empty(t, runGitHubSync(t, repo).LastError)
	assert.True(t, send())
	assert.Equal(t, []string{"stacks", "stacks/1/add"}, f.posts)
	assert.Equal(t, []int{2, 3, 4}, f.stacks[0].Pulls)
	assert.Empty(t, runGitHubSync(t, repo).LastError)

	// merging a layer takes the ones below with it, which the person has to agree to
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, user)
	require.NoError(t, err)
	opts := githubsync.MergeOptions{Method: repo_model.MergeStyleMerge, HeadSHA: f.revParse("refs/heads/top")}
	_, err = githubsync.RequestMerge(ctx, user, perm, importedPull(t, repo, 3), opts)
	require.Error(t, err)
	opts.Below = true
	_, err = githubsync.RequestMerge(ctx, user, perm, importedPull(t, repo, 3), opts)
	require.NoError(t, err)
	readiness, err := pull_service.GetReadiness(ctx, importedPull(t, repo, 2))
	require.NoError(t, err)
	assert.Contains(t, readiness.Blockers, pull_service.BlockerGitHubPending)
	f.edit(func(f *fakeGitHub) { f.land("merge-1") })
	runGitHubSync(t, repo)
	assert.True(t, importedPull(t, repo, 2).HasMerged)
	assert.True(t, importedPull(t, repo, 3).HasMerged)
	assert.NotEqual(t, f.issues[2].HeadSHA, importedPull(t, repo, 2).MergeBase, "a merged pull request still shows what it changed")
	assert.False(t, importedPull(t, repo, 4).HasMerged)
	waiting, err := repo_model.FindWaitingGitHubMerges(ctx, repo.ID)
	require.NoError(t, err)
	assert.Empty(t, waiting)
}

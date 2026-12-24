// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/lfs"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/structs"
	branchroom_service "gitea.dev/services/branchroom"
	"gitea.dev/services/privatearea"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrivateAreaPublish(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		parent, area := newPrivateArea(t, privatearea.CreateOptions{Name: "embargo", Role: branchroom_model.AreaRolePublish})
		hidden := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: area.HiddenRepoID})
		remote := u.JoinPath("user2/repo1.git")
		remote.User = url.UserPassword("user4", userPassword)
		clone := filepath.Join(t.TempDir(), "member")
		requireGit(t, filepath.Dir(clone), "clone", remote.String(), clone)
		requireGit(t, clone, "config", "user.name", "Someone Else")
		requireGit(t, clone, "config", "user.email", "else@example.com")
		requireGit(t, clone, "checkout", "-b", "private/hotfix")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "fix.txt"), []byte("fixed"), 0o600))
		requireGit(t, clone, "lfs", "install", "--local")
		requireGit(t, clone, "lfs", "track", "*.bin")
		large := []byte("a large private file")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "large.bin"), large, 0o600))
		pointer, err := lfs.GeneratePointer(bytes.NewReader(large))
		require.NoError(t, err)
		requireGit(t, clone, "add", ".")
		requireGit(t, clone, "commit", "-m", "secret reasoning")
		requireGit(t, clone, "push", "origin", "private/hotfix")
		master := func() string {
			return strings.Fields(requireGit(t, clone, "ls-remote", "origin", "refs/heads/master"))[0]
		}
		start := master()

		api := "/api/v1/repos/" + hidden.FullName()
		pull := postAPI[structs.PullRequest](t, "user4", api+"/pulls", structs.CreatePullRequestOption{Head: "private/hotfix", Base: "master", Title: "Fix the parser"}, http.StatusCreated)
		postAPI[any](t, "user4", fmt.Sprintf("%s/pulls/%d/merge", api, pull.Index), map[string]string{"Do": "merge"}, http.StatusConflict)
		postAPI[any](t, "user4", fmt.Sprintf("%s/pulls/%d/merge", api, pull.Index), map[string]any{"Do": "merge", "merge_when_checks_succeed": true}, http.StatusBadRequest)

		member := loginUser(t, "user4")
		page := fmt.Sprintf("%s/-/publish/%d", hidden.Link(), pull.Index)
		assert.Contains(t, member.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pulls/%d", hidden.Link(), pull.Index)), http.StatusOK).Body.String(), page)
		assert.Contains(t, member.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "Fix the parser")
		assert.NotContains(t, member.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pulls/%d", hidden.Link(), pull.Index)), http.StatusOK).Body.String(), "Ready to merge")
		loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
		post := func(link string, values map[string]string) string {
			resp := member.MakeRequest(t, NewRequestWithValues(t, "POST", link, values), http.StatusSeeOther)
			return member.MakeRequest(t, NewRequest(t, "GET", resp.Header().Get("Location")), http.StatusOK).Body.String()
		}
		prepare := func(message string) (string, string) {
			body := post(page, map[string]string{"message": message})
			publication, err := branchroom_model.GetLatestAreaPublication(t.Context(), area.ID, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).ID)
			if err != nil {
				return "", body
			}
			return publication.CandidateSHA, body
		}
		report := func(commitID, state string) {
			postAPI[structs.CommitStatus](t, "user4", api+"/statuses/"+commitID, structs.CreateStatusOption{State: commitstatus.CommitStatusState(state), Context: "unit"}, http.StatusCreated)
		}

		commitID, body := prepare("Merge private/hotfix")
		assert.Empty(t, commitID)
		assert.Contains(t, body, "only people in the private area know")
		hasPublicLFS := func() bool {
			_, err := git_model.GetLFSMetaObjectByOid(t.Context(), parent.ID, pointer.Oid)
			return err == nil
		}
		assert.False(t, hasPublicLFS())

		publication := fmt.Sprintf("%s/pulls/%d/publication", api, pull.Index)
		look := func(name string, status int) *structs.PrivatePublication {
			return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", publication).AddBasicAuth(name), status), &structs.PrivatePublication{})
		}
		look("user2", http.StatusNotFound)
		assert.Empty(t, look("user4", http.StatusOK).CommitID)
		prepared := postAPI[structs.PrivatePublication](t, "user4", publication, structs.PreparePrivatePublicationOption{Message: "Fix the parser"}, http.StatusCreated)
		assert.Equal(t, "no_tests", prepared.Blocker)
		commitID = prepared.CommitID
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "No tests ran")
		report(commitID, "failure")
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "Tests failed")
		report(commitID, "success")

		// the public branch moves on, so the tested commit is no longer what would land
		require.NoError(t, createOrReplaceFileInBranch(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), parent, "other.txt", "master", "other"))
		moved := master()
		require.NotEqual(t, start, moved)
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "has moved on")
		stale := commitID
		commitID, _ = prepare("Fix the parser")
		require.NotEqual(t, stale, commitID)
		report(commitID, "success")
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": stale}), "newer commit")

		// publishing counts as a merge: the rule asks for the same, and approvals given in private count
		rule := &git_model.ProtectedBranch{RepoID: parent.ID, RuleName: "master", CanPush: true, RequiredApprovals: 1, BlockOnRejectedReviews: true, ProtectedFilePatterns: "fix.txt"}
		updateRule := func() {
			require.NoError(t, git_model.UpdateProtectBranch(t.Context(), parent, rule, git_model.WhitelistOptions{}))
		}
		updateRule()
		assert.Equal(t, []string{"protected_files", "approvals"}, look("user4", http.StatusOK).Needs)
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "changes a protected file")
		rule.ProtectedFilePatterns, rule.CanPush, rule.RequireMergeQueue = "", false, true
		updateRule()
		assert.Contains(t, post(page+"/publish", map[string]string{"commit_id": commitID}), "More approvals")
		assert.Equal(t, moved, master())
		setTitle := func(title string) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s/pulls/%d", api, pull.Index), structs.EditPullRequestOption{Title: title}).AddBasicAuth("user4"), http.StatusCreated)
		}
		setTitle("WIP: Fix the parser")
		assert.Equal(t, []string{"draft", "approvals"}, look("user4", http.StatusOK).Needs)
		setTitle("Fix the parser")
		readiness := func() *structs.PullRequestReadiness {
			return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/pulls/%d/readiness", api, pull.Index)).AddBasicAuth("user4"), http.StatusOK), &structs.PullRequestReadiness{})
		}
		assert.Contains(t, readiness().StatusLine, "Waiting for an approval.")

		// a commit made for one default branch must not go out under the rules of the next
		setDefault := func(branch string) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1", structs.EditRepoOption{DefaultBranch: &branch}).AddBasicAuth("user2"), http.StatusOK)
		}
		postAPI[any](t, "user2", "/api/v1/repos/user2/repo1/branches", structs.CreateBranchRepoOption{BranchName: "next", OldRefName: "master"}, http.StatusCreated)
		setDefault("next")
		assert.Equal(t, "target_moved", look("user4", http.StatusOK).Blocker)
		setDefault("master")
		assert.Empty(t, look("user4", http.StatusOK).Blocker)

		// a claim that a crash left behind is no pass
		claimed, err := branchroom_model.GetLatestAreaPublication(t.Context(), area.ID, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).ID)
		require.NoError(t, err)
		require.NoError(t, branchroom_model.SetAreaPublisher(t.Context(), claimed, 4))
		inFlight, err := branchroom_service.PublicationInFlight(t.Context(), parent.ID, 4, "master", commitID)
		require.NoError(t, err)
		assert.Nil(t, inFlight)
		ran, err := globallock.TryLockAndDo(t.Context(), branchroom_service.PublishLockKey(parent.ID), func(ctx context.Context) error {
			inFlight, err := branchroom_service.PublicationInFlight(ctx, parent.ID, 4, "master", commitID)
			assert.Nil(t, inFlight, "somebody publishes something else")
			return err
		})
		require.NoError(t, err)
		require.True(t, ran)

		_, err = gitIn(t, clone, "push", "origin", "private/hotfix:refs/heads/oops")
		require.Error(t, err)

		reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), parent, reviewer, perm.AccessModeWrite))
		require.NoError(t, privatearea.SetPerson(t.Context(), parent, area, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), reviewer, branchroom_model.AreaRoleRead, 0))
		// what a review counts for depends on the person's access to the public repository, not on their role in the area
		postAPI[any](t, "user5", fmt.Sprintf("%s/pulls/%d/reviews", api, pull.Index), structs.CreatePullReviewOptions{Event: "REQUEST_CHANGES", Body: "one more thing"}, http.StatusOK)
		assert.Equal(t, []string{"approvals", "changes_requested"}, look("user4", http.StatusOK).Needs)
		waiting := readiness()
		assert.Contains(t, waiting.StatusLine, "Changes requested by")
		if assert.Len(t, waiting.Approvers, 1) {
			assert.Equal(t, "user5", waiting.Approvers[0].Name)
		}
		postAPI[any](t, "user5", fmt.Sprintf("%s/pulls/%d/reviews", api, pull.Index), structs.CreatePullReviewOptions{Event: "APPROVED"}, http.StatusOK)
		assert.Empty(t, look("user4", http.StatusOK).Needs)
		assert.Contains(t, readiness().StatusLine, "Ready to publish.")
		assert.False(t, hasPublicLFS(), "a refused commit must not leave its files in the public repository")

		archive := func(archived bool) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1", structs.EditRepoOption{Archived: &archived}).AddBasicAuth("user2"), http.StatusOK)
		}
		// whatever changes between the last look and the push still counts
		pushDuring := func() string {
			var refused *git.ErrPushRejected
			require.NoError(t, globallock.LockAndDo(t.Context(), branchroom_service.PublicationPushLockKey(claimed.ID), func(ctx context.Context) error {
				err := git.PushFromLocal(ctx, gitrepo.RepoLocalPath(hidden), parent, git.PushOptions{FromCommit: commitID, ToRefName: "refs/heads/master", Env: repo_module.PushingEnvironment(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), parent)})
				require.ErrorAs(t, err, &refused)
				return nil
			}))
			return refused.Message
		}
		report(commitID, "failure")
		assert.Contains(t, pushDuring(), "Something changed")
		report(commitID, "success")
		archive(true)
		parent = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: parent.ID})
		assert.Contains(t, pushDuring(), "Something changed")
		postAPI[any](t, "user4", api+"/branches", structs.CreateBranchRepoOption{BranchName: "private/later"}, http.StatusLocked)
		assert.Contains(t, member.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "The public repository is archived")
		post(page+"/publish", map[string]string{"commit_id": commitID})
		assert.Equal(t, moved, master())
		assert.Zero(t, unittest.AssertExistsAndLoadBean(t, &branchroom_model.AreaPublication{ID: claimed.ID}).PublisherID, "the next publication clears the claim, or it would count while that one runs")
		archive(false)
		assert.NotNil(t, postAPI[structs.PrivatePublication](t, "user4", publication+"/publish", structs.PublishPrivatePublicationOption{CommitID: commitID}, http.StatusOK).Published)
		assert.Equal(t, commitID, master(), "the exact tested commit lands")
		requireGit(t, clone, "fetch", "origin")
		author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		assert.Equal(t, author.GitName()+"|Fix the parser", strings.TrimSpace(requireGit(t, clone, "log", "-1", "--format=%an|%B", "origin/master")))
		assert.Equal(t, moved, strings.TrimSpace(requireGit(t, clone, "rev-parse", "origin/master^@")))
		_, err = gitIn(t, clone, "cat-file", "-e", commitID+":fix.txt")
		require.NoError(t, err)
		assert.True(t, hasPublicLFS())
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: hidden.ID}).HasMerged)

		// it stopped before it was recorded, its publisher left and the branch was rewound, together with another one at the same commit
		requireGit(t, clone, "push", "origin", "origin/master:refs/heads/twin")
		_, err = db.GetEngine(t.Context()).ID(claimed.ID).Cols("publisher_id", "published_unix").Update(&branchroom_model.AreaPublication{PublisherID: 9999})
		require.NoError(t, err)
		setMaster := func(id string) {
			require.NoError(t, gitcmd.NewCommand("update-ref", "refs/heads/master").AddDynamicArguments(id).WithRepo(parent).RunWithStderr(t.Context()))
		}
		setMaster(moved)
		require.NoError(t, gitcmd.NewCommand("update-ref", "refs/heads/twin").AddDynamicArguments(moved).WithRepo(parent).RunWithStderr(t.Context()))
		post(page+"/publish", map[string]string{"commit_id": commitID})
		recorded := unittest.AssertExistsAndLoadBean(t, &branchroom_model.AreaPublication{ID: claimed.ID})
		assert.EqualValues(t, 9999, recorded.PublisherID)
		assert.NotZero(t, recorded.PublishedUnix)
		assert.Equal(t, moved, master())
		setMaster(commitID)

		// what landed is ordinary public work now, the commits behind it are not
		requireGit(t, clone, "push", "origin", "origin/master:refs/heads/followup")
		_, err = gitIn(t, clone, "push", "origin", "private/hotfix:refs/heads/oops")
		require.Error(t, err)
	})
}

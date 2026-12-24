// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/queue"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/automerge"
	"gitea.dev/services/automergequeue"
	"gitea.dev/services/forms"
	issue_service "gitea.dev/services/issue"
	"gitea.dev/services/mergequeue"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPullReview(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	t.Run("ReviewerMissed", testPullReviewReviewerMissed)
	t.Run("LockedOrBlocked", testPullReviewLockedOrBlocked)
}

func testPullReviewReviewerMissed(t *testing.T) {
	session := loginUser(t, "user1")

	req := NewRequest(t, "GET", "/pulls")
	resp := session.MakeRequest(t, req, http.StatusOK)
	assert.True(t, test.IsNormalPageCompleted(resp.Body.String()))

	req = NewRequest(t, "GET", "/user2/repo1/pulls/3")
	resp = session.MakeRequest(t, req, http.StatusOK)
	assert.True(t, test.IsNormalPageCompleted(resp.Body.String()))

	// if some reviews are missing, the page shouldn't fail
	err := db.TruncateBeans(t.Context(), &issues_model.Review{})
	assert.NoError(t, err)
	req = NewRequest(t, "GET", "/user2/repo1/pulls/2")
	resp = session.MakeRequest(t, req, http.StatusOK)
	assert.True(t, test.IsNormalPageCompleted(resp.Body.String()))
}

func testPullReviewLockedOrBlocked(t *testing.T) {
	require.NoError(t, issues_model.UpdateIssueCols(t.Context(), &issues_model.Issue{ID: 3, IsLocked: true}, "is_locked"))
	for _, tc := range []struct {
		reviewerID, index, replyCommentID int64
		webStatus                         int
	}{
		{4, 3, 7, http.StatusBadRequest},
		{34, 2, 4, http.StatusForbidden},
	} {
		reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: tc.reviewerID})
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: 1, Index: tc.index})
		pendingReview, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{Type: issues_model.ReviewTypePending, Issue: issue, Reviewer: reviewer})
		require.NoError(t, err)
		commentCount := unittest.GetCount(t, &issues_model.Comment{IssueID: issue.ID})
		pullPath := fmt.Sprintf("user2/repo1/pulls/%d", tc.index)
		session := loginUser(t, reviewer.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)

		testSubmitReview(t, session, "user2", "repo1", strconv.FormatInt(tc.index, 10), "", "comment", tc.webStatus)
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/"+pullPath+"/files/reviews/comments", map[string]string{
			"origin": "diff", "content": "test", "path": "README.md", "side": "proposed", "line": "1",
		}), tc.webStatus)
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+pullPath+"/reviews", &api.CreatePullReviewOptions{Event: api.ReviewStateComment, Body: "test"}).AddTokenAuth(token), http.StatusForbidden)
		MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/reviews/%d", pullPath, pendingReview.ID), &api.SubmitPullReviewOptions{Event: api.ReviewStateComment, Body: "test"}).AddTokenAuth(token), http.StatusForbidden)
		MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/comments/%d/replies", pullPath, tc.replyCommentID), &api.CreatePullReviewCommentReplyOptions{Body: "test"}).AddTokenAuth(token), http.StatusForbidden)
		unittest.AssertCount(t, &issues_model.Comment{IssueID: issue.ID}, commentCount)
	}
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/pulls/3/reviews", &api.CreatePullReviewOptions{Event: api.ReviewStateComment, Body: "test"}).AddTokenAuth(getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)), http.StatusOK)

	for name, status := range map[string]int{"user5": http.StatusForbidden, "user40": http.StatusOK} {
		require.NoError(t, db.Insert(t.Context(), &user_model.Blocking{BlockerID: 1, BlockeeID: unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: name}).ID}))
		testSubmitReview(t, loginUser(t, name), "user2", "repo1", "2", "", "comment", status)
	}
}

func TestPullView_CodeOwner(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		user8 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8})

		// Create the repo.
		repo, err := repo_service.CreateRepositoryDirectly(t.Context(), user2, user2, repo_service.CreateRepoOptions{
			Name:             "test_codeowner",
			Readme:           "Default",
			AutoInit:         true,
			ObjectFormatName: git.Sha1ObjectFormat.Name(),
			DefaultBranch:    "master",
		}, true)
		assert.NoError(t, err)

		for _, reviewer := range []*user_model.User{user5, user8} {
			require.NoError(t, repo_model.WatchRepoWithOptions(t.Context(), reviewer, repo, repo_model.WatchOptions{
				Mode: repo_model.WatchModeCustom, WatchPullRequests: true,
			}))
		}

		// create code owner branch protection
		protectBranch := git_model.ProtectedBranch{
			BlockOnCodeownerReviews: true,
			RepoID:                  repo.ID,
			RuleName:                "master",
			CanPush:                 true,
		}

		err = pull_service.CreateOrUpdateProtectedBranch(t.Context(), repo, &protectBranch, git_model.WhitelistOptions{})
		assert.NoError(t, err)

		// add CODEOWNERS to default branch
		_, err = files_service.ChangeRepoFiles(t.Context(), repo, user2, &files_service.ChangeRepoFilesOptions{
			OldBranch: repo.DefaultBranch,
			Files: []*files_service.ChangeRepoFile{
				{
					Operation:     "create",
					TreePath:      "CODEOWNERS",
					ContentReader: strings.NewReader("README.md @user5\nuser8-file.md @user8\n"),
				},
			},
		})
		assert.NoError(t, err)

		t.Run("File owners", func(t *testing.T) {
			session := loginUser(t, "user2")
			resp := session.MakeRequest(t, NewRequest(t, "GET", "/user2/test_codeowner/src/branch/master/README.md"), http.StatusOK)
			doc := NewHTMLParser(t, resp.Body)
			assert.Equal(t, "@user5", doc.Find(".file-codeowners a").Text())

			_, err := files_service.ChangeRepoFiles(t.Context(), repo, user2, &files_service.ChangeRepoFilesOptions{
				OldBranch: repo.DefaultBranch,
				NewBranch: "file-owners",
				Files: []*files_service.ChangeRepoFile{{
					Operation:     "update",
					TreePath:      "CODEOWNERS",
					ContentReader: strings.NewReader("## review-request=false\n[Docs] @user8 @org3/team1\n*.md\n"),
				}},
			})
			require.NoError(t, err)
			resp = session.MakeRequest(t, NewRequest(t, "GET", "/user2/test_codeowner/src/branch/file-owners/README.md"), http.StatusOK)
			doc = NewHTMLParser(t, resp.Body)
			assert.Equal(t, "@user8", doc.Find(".file-codeowners a.user-mention[href='/user8']").Text())
			assert.Equal(t, "@org3/team1", doc.Find(".file-codeowners a[href='/org/org3/teams/team1']").Text())
			resp = session.MakeRequest(t, NewRequest(t, "GET", "/user2/test_codeowner/src/branch/file-owners/CODEOWNERS"), http.StatusOK)
			doc = NewHTMLParser(t, resp.Body)
			assert.Zero(t, doc.Find(".file-codeowners").Length())
		})

		readmeBranchOptions := func(branch, content string) *files_service.ChangeRepoFilesOptions {
			return &files_service.ChangeRepoFilesOptions{
				NewBranch: branch,
				Files: []*files_service.ChangeRepoFile{{
					Operation:     "update",
					TreePath:      "README.md",
					ContentReader: strings.NewReader(content),
				}},
			}
		}

		t.Run("First Pull Request", func(t *testing.T) {
			// create a new branch to prepare for pull request
			_, err := files_service.ChangeRepoFiles(t.Context(), repo, user2, readmeBranchOptions("codeowner-basebranch", "# This is a new project\n"))
			assert.NoError(t, err)

			// Create a pull request.
			session := loginUser(t, "user2")
			testPullCreate(t, session, "user2", "test_codeowner", false, repo.DefaultBranch, "codeowner-basebranch", "Test Pull Request")

			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadRepoID: repo.ID, HeadBranch: "codeowner-basebranch"})
			unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest, ReviewerID: 5})
			assert.NoError(t, pr.LoadIssue(t.Context()))

			// update the file on the pr branch
			resp, err := files_service.ChangeRepoFiles(t.Context(), repo, user2, &files_service.ChangeRepoFilesOptions{
				OldBranch: "codeowner-basebranch",
				Files: []*files_service.ChangeRepoFile{
					{
						Operation:     "create",
						TreePath:      "user8-file.md",
						ContentReader: strings.NewReader("# This is a new project2\n"),
					},
				},
			})
			assert.NoError(t, err)

			// the push above requests user8's review asynchronously
			require.Eventually(t, func() bool {
				return unittest.GetCount(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest, ReviewerID: 8}) == 1
			}, 10*time.Second, 20*time.Millisecond, "code owner user8 was never requested for review")
			unittest.AssertCount(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest}, 2) // only user5 and user8

			prUpdated := pr
			for _, title := range []string{"[WIP] Test Pull Request", "Test Pull Request2"} {
				err = issue_service.ChangeTitle(t.Context(), prUpdated.Issue, user2, title)
				assert.NoError(t, err)
				prUpdated = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID})
				assert.NoError(t, prUpdated.LoadIssue(t.Context()))
				assert.Equal(t, title, prUpdated.Issue.Title)
			}

			// ensure it cannot be merged
			hasCodeownerReviews := issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)

			_, _, err = issues_model.SubmitReview(t.Context(), user5, pr.Issue, issues_model.ReviewTypeApprove, "Very good", resp.Commit.SHA, false, make([]string, 0))
			assert.NoError(t, err)

			// should still fail (we also need user8)
			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)
			approvers, err := pull_service.SuggestApprovers(t.Context(), &protectBranch, pr, user2, true, "", pull_service.MissingReviews{CodeOwners: true})
			require.NoError(t, err)
			require.Len(t, approvers, 1)
			assert.Equal(t, user8.ID, approvers[0].User.ID)
			assert.True(t, approvers[0].Requested)

			_, _, err = issues_model.SubmitReview(t.Context(), user8, pr.Issue, issues_model.ReviewTypeApprove, "Very good", resp.Commit.SHA, false, make([]string, 0))
			assert.NoError(t, err)

			// now we should be able to merge
			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.True(t, hasCodeownerReviews)

			_, err = files_service.ChangeRepoFiles(t.Context(), repo, user2, &files_service.ChangeRepoFilesOptions{
				OldBranch: repo.DefaultBranch,
				Files: []*files_service.ChangeRepoFile{{
					Operation:     "update",
					TreePath:      "CODEOWNERS",
					ContentReader: strings.NewReader("README.md @user5\nuser8-file.md @user8\n*.md @org3/team1\n"),
				}},
			})
			require.NoError(t, err)
			assert.True(t, issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, ""), "a team that cannot be requested is not waited for")

			_, err = issue_service.ReviewRequest(t.Context(), pr.Issue, user5, nil, user5, true)
			assert.NoError(t, err)
			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)

			// a later requested-changes review from a required code owner must override
			// that user's earlier approval and no longer satisfy the requirement
			_, _, err = issues_model.SubmitReview(t.Context(), user5, pr.Issue, issues_model.ReviewTypeReject, "Needs changes", resp.Commit.SHA, false, make([]string, 0))
			assert.NoError(t, err)
			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)
		})

		t.Run("Dismissed Code Owner Review", func(t *testing.T) {
			_, err := files_service.ChangeRepoFiles(t.Context(), repo, user2, readmeBranchOptions("codeowner-dismiss-branch", "# New README content\n"))
			assert.NoError(t, err)

			session := loginUser(t, "user2")
			testPullCreate(t, session, "user2", "test_codeowner", false, repo.DefaultBranch, "codeowner-dismiss-branch", "Test Code Owner Dismissal")

			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "codeowner-dismiss-branch"})
			unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest, ReviewerID: 5})

			hasCodeownerReviews := issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)

			_, _, err = issues_model.SubmitReview(t.Context(), user5, pr.Issue, issues_model.ReviewTypeApprove, " LGTM", "", false, make([]string, 0))
			assert.NoError(t, err)

			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.True(t, hasCodeownerReviews)

			review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, ReviewerID: 5, Type: issues_model.ReviewTypeApprove})
			assert.False(t, review.Dismissed)

			err = issues_model.DismissReview(t.Context(), review, true)
			assert.NoError(t, err)

			review, err = issues_model.GetReviewByID(t.Context(), review.ID)
			assert.NoError(t, err)
			assert.True(t, review.Dismissed)

			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)
		})

		// change the default branch CODEOWNERS file to change README.md's codeowner
		_, err = files_service.ChangeRepoFiles(t.Context(), repo, user2, &files_service.ChangeRepoFilesOptions{
			Files: []*files_service.ChangeRepoFile{
				{
					Operation:     "update",
					TreePath:      "CODEOWNERS",
					ContentReader: strings.NewReader("README.md @user8\n"),
				},
			},
		})
		assert.NoError(t, err)

		t.Run("Second Pull Request", func(t *testing.T) {
			// create a new branch to prepare for pull request
			resp, err := files_service.ChangeRepoFiles(t.Context(), repo, user2, readmeBranchOptions("codeowner-basebranch2", "# This is a new project2\n"))
			assert.NoError(t, err)

			// Create a pull request.
			session := loginUser(t, "user2")
			testPullCreate(t, session, "user2", "test_codeowner", false, repo.DefaultBranch, "codeowner-basebranch2", "Test Pull Request2")

			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "codeowner-basebranch2"})
			unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest, ReviewerID: 8})

			// should need user8 approval only now
			hasCodeownerReviews := issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)

			// exercise the real merge-time gate, not just the helper: the persisted
			// protection rule must block the merge on the missing code owner review
			err = pull_service.CheckPullBranchProtections(t.Context(), pr, false)
			assert.ErrorContains(t, err, "code owner")

			_, _, err = issues_model.SubmitReview(t.Context(), user8, pr.Issue, issues_model.ReviewTypeApprove, "Very good", resp.Commit.SHA, false, make([]string, 0))
			assert.NoError(t, err)

			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.True(t, hasCodeownerReviews)

			// and once the code owner has approved, the merge gate no longer blocks
			assert.NoError(t, pull_service.CheckPullBranchProtections(t.Context(), pr, false))
		})

		t.Run("Forked Repo Pull Request", func(t *testing.T) {
			user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
			forkedRepo, err := repo_service.ForkRepository(t.Context(), user2, user5, repo_service.ForkRepoOptions{
				BaseRepo: repo,
				Name:     "test_codeowner",
			})
			assert.NoError(t, err)

			// create a new branch to prepare for pull request
			resp, err := files_service.ChangeRepoFiles(t.Context(), forkedRepo, user5, readmeBranchOptions("codeowner-basebranch-forked", "# This is a new forked project\n"))
			assert.NoError(t, err)

			session := loginUser(t, "user5")

			// create a pull request on the forked repository, code reviewers should not be mentioned
			testPullCreateDirectly(t, session, createPullRequestOptions{
				BaseRepoOwner: "user5",
				BaseRepoName:  "test_codeowner",
				BaseBranch:    forkedRepo.DefaultBranch,
				HeadRepoOwner: "",
				HeadRepoName:  "",
				HeadBranch:    "codeowner-basebranch-forked",
				Title:         "Test Pull Request on Forked Repository",
			})

			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: forkedRepo.ID, HeadBranch: "codeowner-basebranch-forked"})
			unittest.AssertNotExistsBean(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest, ReviewerID: 8})

			// create a pull request to base repository, code reviewers should be mentioned
			testPullCreateDirectly(t, session, createPullRequestOptions{
				BaseRepoOwner: repo.OwnerName,
				BaseRepoName:  repo.Name,
				BaseBranch:    repo.DefaultBranch,
				HeadRepoOwner: forkedRepo.OwnerName,
				HeadRepoName:  forkedRepo.Name,
				HeadBranch:    "codeowner-basebranch-forked",
				Title:         "Test Pull Request3",
			})

			pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadRepoID: forkedRepo.ID, HeadBranch: "codeowner-basebranch-forked"})
			unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, Type: issues_model.ReviewTypeRequest, ReviewerID: 8})

			// will also need user8 for this
			hasCodeownerReviews := issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)

			_, _, err = issues_model.SubmitReview(t.Context(), user5, pr.Issue, issues_model.ReviewTypeApprove, "Very good", resp.Commit.SHA, false, make([]string, 0))
			assert.NoError(t, err)

			// should still fail (user5 is not a code owner for this PR)
			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.False(t, hasCodeownerReviews)

			_, _, err = issues_model.SubmitReview(t.Context(), user8, pr.Issue, issues_model.ReviewTypeApprove, "Very good", resp.Commit.SHA, false, make([]string, 0))
			assert.NoError(t, err)

			hasCodeownerReviews = issue_service.HasAllRequiredCodeownerReviews(t.Context(), &protectBranch, pr, "")
			assert.True(t, hasCodeownerReviews)
		})
	})
}

func TestPullViewSuggestedApprovers(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), &issues_model.Review{}))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user4"})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user8"})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, writer, perm.AccessModeWrite))
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, reader, perm.AccessModeRead))
	require.NoError(t, pull_service.CreateOrUpdateProtectedBranch(t.Context(), repo, &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "master", RequiredApprovals: 1}, git_model.WhitelistOptions{}))

	approvers := func(session *TestSession) (names, askURLs []string) {
		doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/3"), http.StatusOK).Body)
		doc.Find(".forge-approvers li").Each(func(_ int, item *goquery.Selection) {
			names = append(names, strings.Join(strings.Fields(item.Text()), " "))
			askURLs = append(askURLs, item.Find("button").AttrOr("data-url", ""))
		})
		return names, askURLs
	}
	poster, stranger := loginUser(t, "user1"), loginUser(t, "user5")
	names, askURLs := approvers(poster)
	assert.Equal(t, []string{"user4 Ask", "user2 Ask"}, names)
	names, _ = approvers(stranger)
	assert.Empty(t, names, "somebody outside the project doesn't learn who has write access")

	poster.MakeRequest(t, NewRequest(t, "POST", askURLs[0]), http.StatusOK)
	names, askURLs = approvers(poster)
	assert.Equal(t, []string{"user4 Asked", "user2 Ask"}, names)
	assert.Empty(t, askURLs[0])
	names, askURLs = approvers(stranger)
	assert.Equal(t, []string{"user4 Asked"}, names, "the reviewer list already shows this request")
	assert.Equal(t, []string{""}, askURLs)
}

func TestPullView_GivenApproveOrRejectReviewOnClosedPR(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, giteaURL *url.URL) {
		user1Session := loginUser(t, "user1")
		user2Session := loginUser(t, "user2")

		// Have user1 create a fork of repo1.
		testRepoFork(t, user1Session, "user2", "repo1", "user1", "repo1", "")

		t.Run("Submit approve/reject review on merged PR", func(t *testing.T) {
			// Create a merged PR (made by user1) in the upstream repo1.
			testEditFile(t, user1Session, "user1", "repo1", "master", "README.md", "Hello, World (Edited)\n")
			resp := testPullCreate(t, user1Session, "user1", "repo1", false, "master", "master", "This is a pull title")
			elem := strings.Split(test.RedirectURL(resp), "/")
			assert.Equal(t, "pulls", elem[3])
			testPullMerge(t, user1Session, elem[1], elem[2], elem[4], MergeOptions{
				Style:        repo_model.MergeStyleMerge,
				DeleteBranch: false,
			})

			// Submit an approve review on the PR.
			testSubmitReview(t, user2Session, "user2", "repo1", elem[4], "", "approve", http.StatusUnprocessableEntity)

			// Submit a reject review on the PR.
			testSubmitReview(t, user2Session, "user2", "repo1", elem[4], "", "reject", http.StatusUnprocessableEntity)
		})

		t.Run("Submit approve/reject review on closed PR", func(t *testing.T) {
			// Created a closed PR (made by user1) in the upstream repo1.
			testEditFileToNewBranch(t, user1Session, "user1", "repo1", "master", "a-test-branch", "README.md", "Hello, World (Edited...again)\n")
			resp := testPullCreate(t, user1Session, "user1", "repo1", false, "master", "a-test-branch", "This is a pull title")
			elem := strings.Split(test.RedirectURL(resp), "/")
			assert.Equal(t, "pulls", elem[3])
			testIssueClose(t, user1Session, elem[1], elem[2], elem[4])

			// Submit an approve review on the PR.
			testSubmitReview(t, user2Session, "user2", "repo1", elem[4], "", "approve", http.StatusUnprocessableEntity)

			// Submit a reject review on the PR.
			testSubmitReview(t, user2Session, "user2", "repo1", elem[4], "", "reject", http.StatusUnprocessableEntity)
		})
	})
}

func testSubmitReview(t *testing.T, session *TestSession, owner, repo, pullNumber, commitID, reviewType string, expectedSubmitStatus int) *httptest.ResponseRecorder {
	options := map[string]string{
		"commit_id": commitID,
		"content":   "test",
		"type":      reviewType,
	}

	submitURL := "/" + path.Join(owner, repo, "pulls", pullNumber, "files", "reviews", "submit")
	req := NewRequestWithValues(t, "POST", submitURL, options)
	return session.MakeRequest(t, req, expectedSubmitStatus)
}

func testIssueClose(t *testing.T, session *TestSession, owner, repo, issueNumber string) *httptest.ResponseRecorder {
	closeURL := "/" + path.Join(owner, repo, "issues", issueNumber, "comments")

	options := map[string]string{
		"status": "close",
	}

	req := NewRequestWithValues(t, "POST", closeURL, options)
	return session.MakeRequest(t, req, http.StatusOK)
}

func TestPullReviewApplySuggestion(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		_, err := files_service.ChangeRepoFiles(ctx, repo, doer, &files_service.ChangeRepoFilesOptions{
			OldBranch: "master", NewBranch: "review-suggestion",
			Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "suggestion.txt", ContentReader: strings.NewReader("original\nuntouched\n")}},
		})
		require.NoError(t, err)
		session := loginUser(t, "user2")
		testPullCreate(t, session, "user2", "repo1", false, "master", "review-suggestion", "Suggested change")
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "review-suggestion"})
		require.NoError(t, pr.LoadIssue(ctx))
		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		comment, err := pull_service.CreateCodeComment(ctx, doer, gitRepo, pr.Issue, 1, "Try this:\n```suggestion\nreplacement\nsecond line\n```", "suggestion.txt", false, 0, "", nil)
		require.NoError(t, err)
		stale, err := pull_service.CreateCodeComment(ctx, doer, gitRepo, pr.Issue, 1, "```suggestion\nstale replacement\n```", "suggestion.txt", false, 0, "", nil)
		require.NoError(t, err)
		page := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK)
		assert.Contains(t, page.Body.String(), "-original")
		assert.Contains(t, page.Body.String(), "Apply suggestion")
		apply := func(id int64) {
			req := NewRequestWithValues(t, "POST", "/user2/repo1/issues/apply_suggestion", map[string]string{"comment_id": strconv.FormatInt(id, 10)})
			session.MakeRequest(t, req, http.StatusOK)
		}
		apply(comment.ID)
		head, err := gitRepo.GetBranchCommit(ctx, pr.HeadBranch)
		require.NoError(t, err)
		assert.Equal(t, "Apply suggestion from review", head.MessageTitle())
		assert.Equal(t, doer.NewGitSig().Name, head.Author.Name)
		blob, err := head.GetBlobByPath(ctx, gitRepo, "suggestion.txt")
		require.NoError(t, err)
		content, err := blob.GetBlobContent(ctx, 1024)
		require.NoError(t, err)
		assert.Equal(t, "replacement\nsecond line\nuntouched\n", content)
		saved := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: comment.ID})
		require.NotNil(t, saved.CommentMetaData)
		assert.Equal(t, head.ID.String(), saved.CommentMetaData.AppliedSuggestionCommit)
		apply(stale.ID)
		after, err := gitRepo.GetBranchCommit(ctx, pr.HeadBranch)
		require.NoError(t, err)
		assert.Equal(t, head.ID, after.ID)
		page = session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK)
		assert.Contains(t, page.Body.String(), "This suggestion is stale")
		assert.Contains(t, page.Body.String(), "Suggestion applied")
	})
}

func TestPullReviewApplyRangeSuggestion(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		_, err := files_service.ChangeRepoFiles(ctx, repo, doer, &files_service.ChangeRepoFilesOptions{
			OldBranch: "master", NewBranch: "review-range-suggestion",
			Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "suggestion.txt", ContentReader: strings.NewReader("original\nlast original\nuntouched\n")}},
		})
		require.NoError(t, err)
		session := loginUser(t, "user2")
		testPullCreate(t, session, "user2", "repo1", false, "master", "review-range-suggestion", "Suggested change")
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "review-range-suggestion"})
		require.NoError(t, pr.LoadIssue(ctx))
		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		comment, err := pull_service.CreateCodeCommentRange(ctx, doer, gitRepo, pr.Issue, 1, 2, "Try this:\n```suggestion\nreplacement\nlast original\n```", "suggestion.txt", false, 0, "", nil)
		require.NoError(t, err)
		stale, err := pull_service.CreateCodeCommentRange(ctx, doer, gitRepo, pr.Issue, 1, 2, "```suggestion\nstale replacement\n```", "suggestion.txt", false, 0, "", nil)
		require.NoError(t, err)
		page := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK)
		assert.Contains(t, page.Body.String(), "-original")
		assert.Contains(t, page.Body.String(), "-last original")
		assert.Contains(t, page.Body.String(), "lines 1 to 2")
		assert.Contains(t, page.Body.String(), "Apply suggestion")
		apply := func(id int64) {
			req := NewRequestWithValues(t, "POST", "/user2/repo1/issues/apply_suggestion", map[string]string{"comment_id": strconv.FormatInt(id, 10)})
			session.MakeRequest(t, req, http.StatusOK)
		}
		apply(comment.ID)
		head, err := gitRepo.GetBranchCommit(ctx, pr.HeadBranch)
		require.NoError(t, err)
		assert.Equal(t, "Apply suggestion from review", head.MessageTitle())
		assert.Equal(t, doer.NewGitSig().Name, head.Author.Name)
		blob, err := head.GetBlobByPath(ctx, gitRepo, "suggestion.txt")
		require.NoError(t, err)
		content, err := blob.GetBlobContent(ctx, 1024)
		require.NoError(t, err)
		assert.Equal(t, "replacement\nlast original\nuntouched\n", content)
		saved := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: comment.ID})
		require.NotNil(t, saved.CommentMetaData)
		assert.Equal(t, head.ID.String(), saved.CommentMetaData.AppliedSuggestionCommit)
		apply(stale.ID)
		after, err := gitRepo.GetBranchCommit(ctx, pr.HeadBranch)
		require.NoError(t, err)
		assert.Equal(t, head.ID, after.ID)
		page = session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK)
		assert.Contains(t, page.Body.String(), "This suggestion is stale")
		assert.Contains(t, page.Body.String(), "Suggestion applied")
	})
}

func TestPullReviewRangeComment(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		_, err := files_service.ChangeRepoFiles(ctx, repo, doer, &files_service.ChangeRepoFilesOptions{
			OldBranch: "master", NewBranch: "review-range",
			Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "range.txt", ContentReader: strings.NewReader("first\nsecond\nthird\n")}},
		})
		require.NoError(t, err)
		session := loginUser(t, "user2")
		testPullCreate(t, session, "user2", "repo1", false, "master", "review-range", "Range review")
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "review-range"})
		require.NoError(t, pr.LoadIssue(ctx))
		require.NoError(t, pr.Issue.LoadRepo(ctx))
		req := NewRequestWithValues(t, "POST", pr.Issue.Link()+"/files/reviews/comments", map[string]string{
			"path": "range.txt", "line": "3", "start_line": "1", "side": "proposed", "content": "Range comment", "single_review": "true", "origin": "diff",
		})
		session.MakeRequest(t, req, http.StatusOK)
		comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: pr.IssueID, Content: "Range comment"})
		assert.EqualValues(t, 1, comment.StartLine)
		assert.EqualValues(t, 3, comment.Line)
		assert.Contains(t, comment.Patch, "first")
		assert.Contains(t, comment.Patch, "second")
		assert.Contains(t, comment.Patch, "third")
		reviewsURL := fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/reviews", pr.Index)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)
		apiReq := NewRequestWithJSON(t, "POST", reviewsURL, &api.CreatePullReviewOptions{
			Event:    api.ReviewStateComment,
			Comments: []api.CreatePullReviewComment{{Path: "range.txt", Body: "API range", StartLine: 1, NewLineNum: 3}},
		}).AddTokenAuth(token)
		review := DecodeJSON(t, MakeRequest(t, apiReq, http.StatusOK), &api.PullReview{})
		apiReq = NewRequest(t, "GET", fmt.Sprintf("%s/%d/comments", reviewsURL, review.ID)).AddTokenAuth(token)
		comments := DecodeJSON(t, MakeRequest(t, apiReq, http.StatusOK), &[]api.PullReviewComment{})
		require.Len(t, *comments, 1)
		assert.EqualValues(t, 1, (*comments)[0].StartLine)
		assert.EqualValues(t, 3, (*comments)[0].LineNum)

		page := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK)
		assert.Contains(t, page.Body.String(), "lines 1 to 3")

		resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", pr.Issue.Link()+"/files/reviews/comments", map[string]string{
			"path": "range.txt", "line": "3", "start_line": "1", "side": "proposed", "single_review": "true",
			"content": "Range reply", "origin": "timeline", "reply": strconv.FormatInt(comment.ReviewID, 10),
			"resolve_comment_id": strconv.FormatInt(comment.ID, 10),
		}), http.StatusOK)
		assert.Contains(t, resp.Body.String(), "Range reply")
		assert.NotContains(t, resp.Body.String(), "API range")
		assert.Equal(t, "UnResolve", NewHTMLParser(t, resp.Body).Find(".resolve-conversation").AttrOr("data-action", ""))
	})
}

func TestPathReviewers(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		for _, mode := range []string{"team", "codeowners", "codeowner-gate"} {
			t.Run(mode, func(t *testing.T) {
				author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
				org := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 3})
				repo, err := repo_service.CreateRepositoryDirectly(t.Context(), author, org, repo_service.CreateRepoOptions{Name: "path-reviewers-" + mode, Readme: "Default", AutoInit: true, DefaultBranch: "main"}, true)
				require.NoError(t, err)
				team := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 2})
				require.NoError(t, repo_service.TeamAddRepository(t.Context(), team, repo))
				_, err = files_service.ChangeRepoFiles(t.Context(), repo, author, &files_service.ChangeRepoFilesOptions{
					OldBranch: "main", Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "CODEOWNERS", ContentReader: strings.NewReader("README.md @user4 @user5\n")}},
				})
				require.NoError(t, err)
				changed, err := files_service.ChangeRepoFiles(t.Context(), repo, author, &files_service.ChangeRepoFilesOptions{
					OldBranch: "main", NewBranch: "change", Files: []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", ContentReader: strings.NewReader("changed\n")}},
				})
				require.NoError(t, err)
				token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
				MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+repo.FullName()+"/pulls", &api.CreatePullRequestOption{Head: "change", Base: "main", Title: "path reviews"}).AddTokenAuth(token), http.StatusCreated)
				pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "change"})
				require.NoError(t, pr.LoadIssue(t.Context()))
				pr.Issue.Repo = repo
				pb := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: "main"}
				pb.BlockOnCodeownerReviews = mode == "codeowner-gate"
				require.NoError(t, pull_service.CreateOrUpdateProtectedBranch(t.Context(), repo, pb, git_model.WhitelistOptions{}))
				endpoint := "/api/v1/repos/" + repo.FullName() + "/branch_protections/path_reviewers/main"
				input := api.PathReviewerRule{Pattern: "README.md", Team: "team1", RequiredApprovals: 1}
				if mode == "codeowners" {
					input.Team, input.CodeOwners, input.RequiredApprovals = "", true, 2
				}
				MakeRequest(t, NewRequestWithJSON(t, "PUT", endpoint, &api.SetPathReviewerRulesOptions{Rules: []api.PathReviewerRule{input}}).AddTokenAuth(token), http.StatusOK)
				deniedToken := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
				MakeRequest(t, NewRequestWithJSON(t, "PUT", endpoint, &api.SetPathReviewerRulesOptions{}).AddTokenAuth(deniedToken), http.StatusForbidden)
				invalid := input
				invalid.RequiredApprovals = 0
				MakeRequest(t, NewRequestWithJSON(t, "PUT", endpoint, &api.SetPathReviewerRulesOptions{Rules: []api.PathReviewerRule{invalid}}).AddTokenAuth(token), http.StatusUnprocessableEntity)
				if mode == "codeowner-gate" {
					MakeRequest(t, NewRequestWithJSON(t, "PUT", endpoint, &api.SetPathReviewerRulesOptions{}).AddTokenAuth(token), http.StatusOK)
				}
				blocker := pull_service.BlockerPathReviews
				if mode == "codeowner-gate" {
					blocker = pull_service.BlockerCodeOwners
				}
				check := func(blocked bool) {
					t.Helper()
					readiness, err := pull_service.GetReadiness(t.Context(), pr)
					require.NoError(t, err)
					if blocked {
						assert.Contains(t, readiness.Blockers, blocker)
						assert.Equal(t, issues_model.PullReviewRequired, readiness.ReviewDecision)
						require.ErrorIs(t, pull_service.CheckPullBranchProtections(t.Context(), pr, false), pull_service.ErrNotReadyToMerge)
					} else {
						assert.NotContains(t, readiness.Blockers, blocker)
						assert.Equal(t, issues_model.PullReviewApproved, readiness.ReviewDecision)
						require.NoError(t, pull_service.CheckPullBranchProtections(t.Context(), pr, false))
					}
				}
				approve := func(id int64) int64 {
					t.Helper()
					reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id})
					review, _, err := issues_model.SubmitReview(t.Context(), reviewer, pr.Issue, issues_model.ReviewTypeApprove, "approved", changed.Commit.SHA, false, nil)
					require.NoError(t, err)
					return review.ID
				}
				check(true)
				page := NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK).Body)
				assert.Contains(t, page.Find(".forge-next-step").Text(), "Waiting for ")
				assert.Contains(t, page.Find("#pull-merge-box").Text(), "Review required")
				page = NewHTMLParser(t, loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()), http.StatusOK).Body)
				canApprove := page.Find(".forge-approvers li").Map(func(_ int, item *goquery.Selection) string { return strings.Join(strings.Fields(item.Text()), " ") })
				if mode == "team" {
					assert.Equal(t, []string{"org3/team1 Ask"}, canApprove)
				} else {
					assert.Equal(t, []string{"user4 Asked", "user5 Ask"}, canApprove)
				}
				approve(8)
				check(true)
				agentToken := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/users/user4/tokens", &api.CreateAccessTokenOption{
					Name: "path-review-agent-" + mode, Scopes: []string{"all"}, AgentIdentity: &api.AgentIdentity{Agent: "review helper"},
				}).AddBasicAuth("user4"), http.StatusCreated), api.AccessToken{})
				MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls/%d/reviews", repo.FullName(), pr.Index), &api.CreatePullReviewOptions{
					Event: api.ReviewStateApproved, Body: "agent approval",
				}).AddTokenAuth(agentToken.Token), http.StatusOK)
				check(true)
				ownerReviewID := approve(4)
				if mode == "codeowners" {
					check(true)
					approve(5)
				}
				check(false)
				if mode == "team" {
					_, err := db.GetEngine(t.Context()).ID(ownerReviewID).Cols("dismissed").Update(&issues_model.Review{Dismissed: true})
					require.NoError(t, err)
					check(true)
				}
				require.NoError(t, git_model.DeleteProtectedBranch(t.Context(), repo, pb.ID))
				unittest.AssertNotExistsBean(t, &git_model.BranchroomPathReviewer{ProtectedBranchID: pb.ID})
			})
		}
	})
}

// a push moves the head branch at once, its pull ref and reviews follow in a queue.
// The refs are moved directly here, so the reviews stay as they were before that queue ran
func TestApprovalsCoverMergedContent(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		repo, err := repo_service.CreateRepository(ctx, owner, owner, repo_service.CreateRepoOptions{Name: "approved-content", AutoInit: true, Readme: "Default", DefaultBranch: "main"})
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, reviewer, perm.AccessModeWrite))
		session := loginUser(t, owner.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
		reviewerToken := getUserToken(t, reviewer.Name, auth_model.AccessTokenScopeWriteRepository)
		apiURL := "/api/v1/repos/" + repo.FullName()

		commit := func(from, to, path, content string) string {
			t.Helper()
			resp, err := files_service.ChangeRepoFiles(ctx, repo, owner, &files_service.ChangeRepoFilesOptions{
				OldBranch: from, NewBranch: to,
				Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: path, ContentReader: strings.NewReader(content)}},
			})
			require.NoError(t, err)
			return resp.Commit.SHA
		}
		protect := func(branch string, option api.CreateBranchProtectionOption) {
			t.Helper()
			commit("main", branch, "CODEOWNERS", "owned/.* @user4\n")
			option.RuleName = branch
			MakeRequest(t, NewRequestWithJSON(t, "POST", apiURL+"/branch_protections", &option).AddTokenAuth(token), http.StatusCreated)
		}
		// returns the approved head and a later one with an unreviewed file
		approvedPull := func(t *testing.T, base, name string) (pr *issues_model.PullRequest, approved, next string) {
			t.Helper()
			approved = commit(base, name, name+".txt", "reviewed\n")
			next = commit(name, name+"-next", "owned/"+name+".txt", "not reviewed\n")
			MakeRequest(t, NewRequestWithJSON(t, "POST", apiURL+"/pulls", &api.CreatePullRequestOption{Head: name, Base: base, Title: name}).AddTokenAuth(token), http.StatusCreated)
			return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: name}), approved, next
		}
		approve := func(t *testing.T, pr *issues_model.PullRequest, sha string) {
			t.Helper()
			MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/pulls/%d/reviews", apiURL, pr.Index), &api.CreatePullReviewOptions{Event: api.ReviewStateApproved, CommitID: sha}).AddTokenAuth(reviewerToken), http.StatusOK)
		}
		moveHead := func(t *testing.T, pr *issues_model.PullRequest, sha string, pullRef bool) {
			t.Helper()
			require.NoError(t, git.UpdateRef(ctx, repo, git.BranchPrefix+pr.HeadBranch, sha))
			if pullRef {
				require.NoError(t, git.UpdateRef(ctx, repo, pr.GetGitHeadRefName(), sha))
			}
		}
		blockers := func(t *testing.T, pr *issues_model.PullRequest) []pull_service.ReadinessBlocker {
			t.Helper()
			r, err := pull_service.GetReadiness(ctx, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}))
			require.NoError(t, err)
			return r.Blockers
		}
		merge := func(t *testing.T, pr *issues_model.PullRequest, form forms.MergePullRequestForm, status int) {
			t.Helper()
			form.Do = "merge"
			MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/pulls/%d/merge", apiURL, pr.Index), &form).AddTokenAuth(token), status)
		}
		merged := func(t *testing.T, pr *issues_model.PullRequest) bool {
			t.Helper()
			return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).HasMerged
		}

		protect("dismiss", api.CreateBranchProtectionOption{RequiredApprovals: 1, DismissStaleApprovals: true, BlockAdminMergeOverride: true})
		protect("ignore", api.CreateBranchProtectionOption{RequiredApprovals: 1, IgnoreStaleApprovals: true})
		protect("keep", api.CreateBranchProtectionOption{RequiredApprovals: 1})
		protect("owners", api.CreateBranchProtectionOption{BlockOnCodeownerReviews: true, IgnoreStaleApprovals: true})
		protect("queued", api.CreateBranchProtectionOption{RequiredApprovals: 1, DismissStaleApprovals: true, RequireMergeQueue: true})
		protect("checked", api.CreateBranchProtectionOption{EnableStatusCheck: true, StatusCheckContexts: []string{"ci"}})

		for _, base := range []string{"dismiss", "ignore"} {
			t.Run(base, func(t *testing.T) {
				pr, approved, next := approvedPull(t, base, "change-"+base)
				approve(t, pr, approved)
				require.Empty(t, blockers(t, pr))
				for _, pullRef := range []bool{false, true} {
					moveHead(t, pr, next, pullRef)
					assert.NotEmpty(t, blockers(t, pr), "pull ref moved: %t", pullRef)
					merge(t, pr, forms.MergePullRequestForm{}, http.StatusMethodNotAllowed)
					merge(t, pr, forms.MergePullRequestForm{HeadCommitID: next}, http.StatusMethodNotAllowed)
					session.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("%s/pulls/%d/merge", repo.Link(), pr.Index), map[string]string{"do": "merge"}), http.StatusBadRequest)
					_, isError := callMCPTool(t, token, "merge", map[string]any{"owner": owner.Name, "repo": repo.Name, "index": pr.Index, "head_sha": next})
					assert.True(t, isError)
					require.False(t, merged(t, pr))
				}
				assert.Equal(t, []pull_service.ReadinessBlocker{pull_service.BlockerApprovals}, blockers(t, pr))
				if base == "ignore" { // administrators can still override
					merge(t, pr, forms.MergePullRequestForm{ForceMerge: true}, http.StatusOK)
				} else {
					merge(t, pr, forms.MergePullRequestForm{ForceMerge: true}, http.StatusMethodNotAllowed)
					approve(t, pr, next)
					assert.Empty(t, blockers(t, pr))
					merge(t, pr, forms.MergePullRequestForm{}, http.StatusOK)
				}
				assert.True(t, merged(t, pr))
			})
		}

		reword := func(t *testing.T, sha string) string {
			t.Helper()
			reworded, _, err := gitcmd.NewCommand("commit-tree", "-m", "reworded").AddOptionValues("-p", sha+"^").AddDynamicArguments(sha + "^{tree}").
				WithEnv([]string{"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"}).WithRepo(repo).RunStdString(ctx)
			require.NoError(t, err)
			return strings.TrimSpace(reworded)
		}

		t.Run("SameContent", func(t *testing.T) {
			pr, approved, _ := approvedPull(t, "dismiss", "same-content")
			approve(t, pr, approved)
			moveHead(t, pr, reword(t, approved), true)
			assert.Empty(t, blockers(t, pr))
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusOK)
		})

		for _, base := range []string{"dismiss", "ignore"} {
			t.Run("ApprovedBeforeProcessing-"+base, func(t *testing.T) {
				pr, approved, next := approvedPull(t, base, "approved-early-"+base)
				reworded := reword(t, next)
				changed := commit(pr.HeadBranch+"-next", pr.HeadBranch+"-changed", "changed-"+base+".txt", "not reviewed either\n")
				process := func(oldCommitID, newCommitID string) {
					t.Helper()
					require.NoError(t, pull_service.SyncPullRequestPush(pull_service.TestPullRequestOptions{
						RepoID: repo.ID, Doer: owner, Branch: pr.HeadBranch, IsSync: true, OldCommitID: oldCommitID, NewCommitID: newCommitID,
					}))
					require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
				}
				approve(t, pr, approved)
				moveHead(t, pr, next, false)
				approve(t, pr, next)
				moveHead(t, pr, reworded, false)
				process(approved, next)
				assert.Empty(t, blockers(t, pr))
				process(next, reworded)
				assert.Empty(t, blockers(t, pr))

				moveHead(t, pr, changed, false)
				process(reworded, changed)
				assert.Equal(t, []pull_service.ReadinessBlocker{pull_service.BlockerApprovals}, blockers(t, pr))
				merge(t, pr, forms.MergePullRequestForm{}, http.StatusMethodNotAllowed)
				approve(t, pr, changed)
				merge(t, pr, forms.MergePullRequestForm{}, http.StatusOK)
			})
		}

		for _, base := range []string{"dismiss", "checked"} {
			t.Run("ChangedAfterCheck-"+base, func(t *testing.T) {
				pr, approved, next := approvedPull(t, base, "change-late-"+base)
				if base == "checked" {
					MakeRequest(t, NewRequestWithJSON(t, "POST", apiURL+"/statuses/"+approved, &api.CreateStatusOption{State: "success", Context: "ci"}).AddTokenAuth(token), http.StatusCreated)
				} else {
					approve(t, pr, approved)
				}
				ownerPerm, err := access_model.GetDoerRepoPermission(ctx, repo, owner)
				require.NoError(t, err)
				require.NoError(t, pull_service.CheckPullMergeable(ctx, owner, &ownerPerm, pr, pull_service.MergeCheckTypeGeneral, repo_model.MergeStyleMerge, false))
				moveHead(t, pr, next, true)
				for _, style := range []repo_model.MergeStyle{repo_model.MergeStyleMerge, repo_model.MergeStyleRebase, repo_model.MergeStyleRebaseMerge, repo_model.MergeStyleSquash, repo_model.MergeStyleFastForwardOnly} {
					for _, expected := range []string{"", next} {
						err := pull_service.Merge(ctx, pr, owner, style, expected, "late", false)
						assert.True(t, pull_service.IsErrSHADoesNotMatch(err), "%s: %v", style, err)
					}
				}
				assert.False(t, merged(t, pr))
			})
		}

		t.Run("Fork", func(t *testing.T) {
			author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
			fork, err := repo_service.ForkRepository(ctx, author, author, repo_service.ForkRepoOptions{BaseRepo: repo, Name: "approved-content"})
			require.NoError(t, err)
			commit := func(path string) string {
				t.Helper()
				resp, err := files_service.ChangeRepoFiles(ctx, fork, author, &files_service.ChangeRepoFilesOptions{
					OldBranch: "dismiss", NewBranch: path, Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: path, ContentReader: strings.NewReader(path)}},
				})
				require.NoError(t, err)
				return resp.Commit.SHA
			}
			approved, next := commit("forked"), commit("forked-next")
			MakeRequest(t, NewRequestWithJSON(t, "POST", apiURL+"/pulls", &api.CreatePullRequestOption{Head: author.Name + ":forked", Base: "dismiss", Title: "fork"}).
				AddTokenAuth(getUserToken(t, author.Name, auth_model.AccessTokenScopeWriteRepository)), http.StatusCreated)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadRepoID: fork.ID})
			approve(t, pr, approved)
			require.Empty(t, blockers(t, pr))
			require.NoError(t, git.UpdateRef(ctx, fork, git.BranchPrefix+pr.HeadBranch, next))
			assert.Equal(t, []pull_service.ReadinessBlocker{pull_service.BlockerChecking}, blockers(t, pr))
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusMethodNotAllowed)
			require.NoError(t, pull_service.PushToBaseRepo(ctx, author, pr))
			assert.Equal(t, []pull_service.ReadinessBlocker{pull_service.BlockerApprovals}, blockers(t, pr))
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusMethodNotAllowed)
			approve(t, pr, next)
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusOK)
		})

		t.Run("StaleApprovalsAllowed", func(t *testing.T) {
			pr, approved, next := approvedPull(t, "keep", "stale-allowed")
			approve(t, pr, approved)
			moveHead(t, pr, next, true)
			assert.Empty(t, blockers(t, pr))
			merge(t, pr, forms.MergePullRequestForm{HeadCommitID: next}, http.StatusOK)
		})

		t.Run("OwnersAndPaths", func(t *testing.T) {
			MakeRequest(t, NewRequestWithJSON(t, "PUT", apiURL+"/branch_protections/path_reviewers/owners", &api.SetPathReviewerRulesOptions{Rules: []api.PathReviewerRule{{Pattern: "owned/**", CodeOwners: true, RequiredApprovals: 1}}}).AddTokenAuth(token), http.StatusOK)
			pr, approved, next := approvedPull(t, "owners", "change-owners")
			approve(t, pr, approved)
			require.Empty(t, blockers(t, pr), "the approved head has no owned files")
			moveHead(t, pr, next, false)
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusMethodNotAllowed)
			moveHead(t, pr, next, true)
			assert.Equal(t, []pull_service.ReadinessBlocker{pull_service.BlockerPathReviews, pull_service.BlockerCodeOwners}, blockers(t, pr))
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusMethodNotAllowed)
			approve(t, pr, next)
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusOK)
		})

		t.Run("AutoMerge", func(t *testing.T) {
			pr, approved, next := approvedPull(t, "dismiss", "change-auto")
			approve(t, pr, approved)
			moveHead(t, pr, next, true)
			require.NoError(t, automerge.ScheduleAutoMerge(ctx, owner, pr, repo_model.MergeStyleSquash, "", "auto", false))
			require.NoError(t, automergequeue.AutoMergeQueue.FlushWithContext(ctx, 5*time.Second))
			require.False(t, merged(t, pr))
			approve(t, pr, next)
			require.NoError(t, automergequeue.AutoMergeQueue.FlushWithContext(ctx, 5*time.Second))
			assert.True(t, merged(t, pr))
		})

		t.Run("MergeQueue", func(t *testing.T) {
			pr, approved, next := approvedPull(t, "queued", "change-queued")
			approve(t, pr, approved)
			moveHead(t, pr, next, true)
			_, _, err := mergequeue.Enqueue(ctx, owner, pr, false, next, false)
			require.NoError(t, err)
			flushMergeQueue(t)
			require.False(t, merged(t, pr))
			unittest.AssertNotExistsBean(t, &pull_model.MergeQueueEntry{PullID: pr.ID})
			approve(t, pr, next)
			merge(t, pr, forms.MergePullRequestForm{}, http.StatusCreated)
			flushMergeQueue(t)
			assert.True(t, merged(t, pr))
		})
	})
}

func TestPullReviewAfterForcePush(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		push := func(branch, name, content string, force bool) string {
			t.Helper()
			resp, err := files_service.ChangeRepoFiles(ctx, repo, author, &files_service.ChangeRepoFilesOptions{
				OldBranch: "master", NewBranch: branch, ForcePush: force,
				Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: name, ContentReader: strings.NewReader(content)}},
			})
			require.NoError(t, err)
			return resp.Commit.SHA
		}
		reviewed := push("rewritten", "feature.txt", "first try\n", false)
		testPullCreate(t, loginUser(t, "user2"), "user2", "repo1", false, "master", "rewritten", "Rewritten")
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: repo.ID, HeadBranch: "rewritten"})
		require.NoError(t, pr.LoadIssue(ctx))
		require.NoError(t, pr.Issue.LoadRepo(ctx))
		index := strconv.FormatInt(pr.Index, 10)
		reviewer := loginUser(t, "user1")
		testSubmitReview(t, reviewer, "user2", "repo1", index, reviewed, "comment", http.StatusOK)

		unrelated := push("elsewhere", "elsewhere.txt", "another branch\n", false)
		push("master", "base-only.txt", "from the base branch\n", false)
		head := push("rewritten", "feature.txt", "second try\n", true)
		require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second))

		list := DecodeJSON(t, reviewer.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()+"/commits/list"), http.StatusOK), &struct {
			Sha   string `json:"last_review_commit_sha"`
			State string `json:"last_review_state"`
		}{})
		assert.Equal(t, reviewed, list.Sha)
		assert.Equal(t, "rewritten", list.State)

		files := func(session *TestSession, from string, status int) string {
			t.Helper()
			return session.MakeRequest(t, NewRequestf(t, "GET", "%s/files/%s..%s", pr.Issue.Link(), from, head), status).Body.String()
		}
		page := files(reviewer, reviewed, http.StatusOK)
		assert.Contains(t, page, `data-new-filename="feature.txt"`)
		assert.NotContains(t, page, "base-only.txt")
		files(reviewer, unrelated, http.StatusNotFound)
		files(loginUser(t, "user5"), reviewed, http.StatusNotFound) // not this person's review
	})
}

func TestPullReviewUnchangedFile(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 5})
	require.NoError(t, pr.LoadIssue(t.Context()))
	require.NoError(t, pr.Issue.LoadRepo(t.Context()))
	session := loginUser(t, "user2")
	comment := func(path string, status int) string {
		t.Helper()
		return session.MakeRequest(t, NewRequestWithValues(t, "POST", pr.Issue.Link()+"/files/reviews/comments", map[string]string{
			"path": path, "line": "1", "side": "proposed", "content": "This needs to move too", "single_review": "true", "origin": "diff",
		}), status).Body.String()
	}
	open := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()+"/files/unchanged?path=README.md"), http.StatusOK)
	assert.Equal(t, 1, NewHTMLParser(t, open.Body).doc.Find(`[data-path="README.md"] .add-code-comment[data-idx="1"]`).Length())
	found := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()+"/files/unchanged?path=readme"), http.StatusOK)
	assert.Contains(t, found.Body.String(), "/files/unchanged?path=README.md")

	assert.Contains(t, comment("missing.txt", http.StatusBadRequest), "no file named missing.txt")
	unittest.AssertNotExistsBean(t, &issues_model.Comment{IssueID: pr.IssueID, TreePath: "missing.txt"})
	comment("README.md", http.StatusOK)
	files := session.MakeRequest(t, NewRequest(t, "GET", pr.Issue.Link()+"/files"), http.StatusOK)
	assert.Contains(t, NewHTMLParser(t, files.Body).doc.Find("section[aria-labelledby=unchanged-files-title]").Text(), "This needs to move too")
}

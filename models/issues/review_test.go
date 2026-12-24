// Copyright 2020 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues_test

import (
	"slices"
	"testing"

	auth_model "gitea.dev/models/auth"
	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetReviewByID(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	review, err := issues_model.GetReviewByID(t.Context(), 1)
	assert.NoError(t, err)
	assert.Equal(t, "Demo Review", review.Content)
	assert.Equal(t, issues_model.ReviewTypeApprove, review.Type)

	_, err = issues_model.GetReviewByID(t.Context(), 23892)
	assert.Error(t, err)
	assert.True(t, issues_model.IsErrReviewNotExist(err), "IsErrReviewNotExist")
}

func TestReview_HTMLURL(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 1})
	assert.Equal(t, setting.AppURL+"user2/repo1/pulls/2#pullrequestreview-1", review.HTMLURL(t.Context()))

	pendingReview := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 4})
	assert.Empty(t, pendingReview.HTMLURL(t.Context()))
}

func TestReview_LoadAttributes(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 1})
	assert.NoError(t, review.LoadAttributes(t.Context()))
	assert.NotNil(t, review.Issue)
	assert.NotNil(t, review.Reviewer)

	invalidReview1 := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 2})
	assert.Error(t, invalidReview1.LoadAttributes(t.Context()))

	invalidReview2 := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 3})
	assert.Error(t, invalidReview2.LoadAttributes(t.Context()))
}

func TestReview_LoadCodeComments(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 4})
	assert.NoError(t, review.LoadAttributes(t.Context()))
	assert.NoError(t, review.LoadCodeComments(t.Context()))
	assert.Len(t, review.CodeComments, 1)
	assert.Equal(t, int64(4), review.CodeComments["README.md"][int64(4)][0].Line)
}

func TestReviewType_Icon(t *testing.T) {
	assert.Equal(t, "check", issues_model.ReviewTypeApprove.Icon())
	assert.Equal(t, "diff", issues_model.ReviewTypeReject.Icon())
	assert.Equal(t, "comment", issues_model.ReviewTypeComment.Icon())
	assert.Equal(t, "comment", issues_model.ReviewTypeUnknown.Icon())
	assert.Equal(t, "dot-fill", issues_model.ReviewTypeRequest.Icon())
	assert.Equal(t, "comment", issues_model.ReviewType(6).Icon())
}

func TestFindReviews(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	reviews, err := issues_model.FindReviews(t.Context(), issues_model.FindReviewOptions{
		Types:      []issues_model.ReviewType{issues_model.ReviewTypeApprove},
		IssueID:    2,
		ReviewerID: 1,
	})
	assert.NoError(t, err)
	assert.Len(t, reviews, 1)
	assert.Equal(t, "Demo Review", reviews[0].Content)
}

func TestFindLatestReviews(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	reviews, err := issues_model.FindLatestReviews(t.Context(), issues_model.FindReviewOptions{
		Types:   []issues_model.ReviewType{issues_model.ReviewTypeApprove},
		IssueID: 11,
	})
	assert.NoError(t, err)
	assert.Len(t, reviews, 2)
	assert.Equal(t, "duplicate review from user5 (latest)", reviews[0].Content)
	assert.Equal(t, "singular review from org6 and final review for this pr", reviews[1].Content)
}

func TestGetCurrentReview(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})

	review, err := issues_model.GetCurrentReview(t.Context(), user, issue)
	assert.NoError(t, err)
	assert.NotNil(t, review)
	assert.Equal(t, issues_model.ReviewTypePending, review.Type)
	assert.Equal(t, "Pending Review", review.Content)

	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 7})
	review2, err := issues_model.GetCurrentReview(t.Context(), user2, issue)
	assert.Error(t, err)
	assert.True(t, issues_model.IsErrReviewNotExist(err))
	assert.Nil(t, review2)

	_, err = issues_model.GetCurrentReview(t.Context(), user_model.NewActionsUser(), issue)
	assert.True(t, issues_model.IsErrReviewNotExist(err))
}

func TestCreateReview(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})

	review, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Content:  "New Review",
		Type:     issues_model.ReviewTypePending,
		Issue:    issue,
		Reviewer: user,
	})
	assert.NoError(t, err)
	assert.Equal(t, "New Review", review.Content)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Review{Content: "New Review"})
}

func TestAgentReviewIDs(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	bot := &user_model.User{Name: "review-bot", LowerName: "review-bot", Email: "review-bot@example.com", Type: user_model.UserTypeBot}
	assert.NoError(t, db.Insert(ctx, bot))
	botReview := &issues_model.Review{Type: issues_model.ReviewTypeApprove, ReviewerID: bot.ID, IssueID: 2}
	assert.NoError(t, db.Insert(ctx, botReview))
	assert.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "review", TargetID: 1, Agent: "helper"}, &branchroom_model.AgentAction{Kind: "review", TargetID: botReview.ID, Agent: "helper"}))

	ids, err := issues_model.AgentReviewIDs(ctx, []int64{1, 5, botReview.ID})
	assert.NoError(t, err)
	assert.Equal(t, []int64{1}, ids.Values(), "a bot account's review is its own, and review 5 has no agent")
}

func TestGetReviewersByIssueID(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 3})
	user1 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	org3 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 3})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})

	expectedReviews := []*issues_model.Review{}
	expectedReviews = append(expectedReviews,
		&issues_model.Review{
			ID:          5,
			Reviewer:    user1,
			Type:        issues_model.ReviewTypeComment,
			UpdatedUnix: 946684810,
		},
		&issues_model.Review{
			ID:          7,
			Reviewer:    org3,
			Type:        issues_model.ReviewTypeReject,
			UpdatedUnix: 946684812,
		},
		&issues_model.Review{
			ID:          8,
			Reviewer:    user4,
			Type:        issues_model.ReviewTypeApprove,
			UpdatedUnix: 946684813,
		},
		&issues_model.Review{
			ID:          9,
			Reviewer:    user2,
			Type:        issues_model.ReviewTypeReject,
			UpdatedUnix: 946684814,
		},
		&issues_model.Review{
			ID:          10,
			Reviewer:    user_model.NewGhostUser(),
			Type:        issues_model.ReviewTypeReject,
			UpdatedUnix: 946684815,
		},
		&issues_model.Review{
			ID:          22,
			Reviewer:    user5,
			Type:        issues_model.ReviewTypeRequest,
			UpdatedUnix: 946684817,
		},
	)

	allReviews, migratedReviews, err := issues_model.GetReviewsByIssueID(t.Context(), issue.ID)
	assert.NoError(t, err)
	assert.Empty(t, migratedReviews)
	for _, review := range allReviews {
		assert.NoError(t, review.LoadReviewer(t.Context()))
	}
	if assert.Len(t, allReviews, 6) {
		for i, review := range allReviews {
			assert.Equal(t, expectedReviews[i].ID, review.ID)
			assert.Equal(t, expectedReviews[i].Reviewer, review.Reviewer)
			assert.Equal(t, expectedReviews[i].Type, review.Type)
			assert.Equal(t, expectedReviews[i].UpdatedUnix, review.UpdatedUnix)
		}
	}

	for _, review := range []*issues_model.Review{
		{OriginalAuthor: "octocat", OriginalAuthorID: user_model.GhostUserID},
		{OriginalAuthor: "hubot", OriginalAuthorID: user_model.GhostUserID},
		{OriginalAuthor: "octocat", OriginalAuthorID: 583231},
		{OriginalAuthor: "renamed-octocat", OriginalAuthorID: 583231},
	} {
		review.IssueID, review.Type = issue.ID, issues_model.ReviewTypeApprove
		assert.NoError(t, db.Insert(t.Context(), review))
	}
	_, migratedReviews, err = issues_model.GetReviewsByIssueID(t.Context(), issue.ID)
	assert.NoError(t, err)
	assert.Len(t, migratedReviews, 3)
}

func TestDismissReview(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	rejectReviewExample := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 9})
	requestReviewExample := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 11})
	approveReviewExample := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 8})
	assert.False(t, rejectReviewExample.Dismissed)
	assert.False(t, requestReviewExample.Dismissed)
	assert.False(t, approveReviewExample.Dismissed)

	assert.NoError(t, issues_model.DismissReview(t.Context(), rejectReviewExample, true))
	rejectReviewExample = unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 9})
	requestReviewExample = unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 11})
	assert.True(t, rejectReviewExample.Dismissed)
	assert.False(t, requestReviewExample.Dismissed)

	for _, dismissed := range []bool{true, true, false, false} {
		assert.NoError(t, issues_model.DismissReview(t.Context(), requestReviewExample, dismissed))
		rejectReviewExample = unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 9})
		requestReviewExample = unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: 11})
		assert.True(t, rejectReviewExample.Dismissed)
		assert.False(t, requestReviewExample.Dismissed)
		assert.False(t, approveReviewExample.Dismissed)
	}

	assert.NoError(t, issues_model.DismissReview(t.Context(), rejectReviewExample, false))
	assert.False(t, rejectReviewExample.Dismissed)
	assert.False(t, requestReviewExample.Dismissed)
	assert.False(t, approveReviewExample.Dismissed)

	assert.NoError(t, issues_model.DismissReview(t.Context(), approveReviewExample, true))
	assert.False(t, rejectReviewExample.Dismissed)
	assert.False(t, requestReviewExample.Dismissed)
	assert.True(t, approveReviewExample.Dismissed)
}

func TestDeleteReview(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})

	review1, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Content:  "Official rejection",
		Type:     issues_model.ReviewTypeReject,
		Official: false,
		Issue:    issue,
		Reviewer: user,
	})
	assert.NoError(t, err)

	review2, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Content:  "Official approval",
		Type:     issues_model.ReviewTypeApprove,
		Official: true,
		Issue:    issue,
		Reviewer: user,
	})
	assert.NoError(t, err)

	assert.NoError(t, issues_model.DeleteReview(t.Context(), review2))

	_, err = issues_model.GetReviewByID(t.Context(), review2.ID)
	assert.Error(t, err)
	assert.True(t, issues_model.IsErrReviewNotExist(err), "IsErrReviewNotExist")

	review1, err = issues_model.GetReviewByID(t.Context(), review1.ID)
	assert.NoError(t, err)
	assert.True(t, review1.Official)
}

func TestDeleteDismissedReview(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 2})
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: issue.RepoID})
	review, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Content:  "reject",
		Type:     issues_model.ReviewTypeReject,
		Official: false,
		Issue:    issue,
		Reviewer: user,
	})
	assert.NoError(t, err)
	assert.NoError(t, issues_model.DismissReview(t.Context(), review, true))
	comment, err := issues_model.CreateComment(t.Context(), &issues_model.CreateCommentOptions{
		Type:     issues_model.CommentTypeDismissReview,
		Doer:     user,
		Repo:     repo,
		Issue:    issue,
		ReviewID: review.ID,
		Content:  "dismiss",
	})
	assert.NoError(t, err)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: comment.ID})
	assert.NoError(t, issues_model.DeleteReview(t.Context(), review))
	unittest.AssertNotExistsBean(t, &issues_model.Comment{ID: comment.ID})
}

func TestSubmitReviewClearsStaleReviewRequest(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 3})
	assert.NoError(t, issue.LoadRepo(t.Context()))
	assert.NoError(t, issue.Repo.LoadOwner(t.Context()))
	reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	// the reviewer is requested to review the pull request
	requestReview, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Type:     issues_model.ReviewTypeRequest,
		Issue:    issue,
		Reviewer: reviewer,
	})
	assert.NoError(t, err)

	// the reviewer starts a pending review (e.g. by adding code comments)
	pendingReview, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Type:     issues_model.ReviewTypePending,
		Issue:    issue,
		Reviewer: reviewer,
	})
	assert.NoError(t, err)

	// submitting the pending review must clear the leftover review request,
	// otherwise the reviewer can no longer be re-requested afterwards
	review, _, err := issues_model.SubmitReview(t.Context(), reviewer, issue, issues_model.ReviewTypeComment, "looks good", "", false, nil)
	assert.NoError(t, err)
	assert.Equal(t, pendingReview.ID, review.ID)
	assert.Equal(t, issues_model.ReviewTypeComment, review.Type)

	unittest.AssertNotExistsBean(t, &issues_model.Review{ID: requestReview.ID})

	// the reviewer can be re-requested afterwards (no-op before the fix)
	comment, err := issues_model.AddReviewRequest(t.Context(), issue, reviewer, doer, false)
	assert.NoError(t, err)
	assert.NotNil(t, comment)
}

func TestAgentReviewAsOwner(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 3})
	assert.NoError(t, issue.LoadRepo(ctx))
	assert.NoError(t, issue.Repo.LoadOwner(ctx))

	approve := func(tokenID int64, approvesAsOwner bool) (request, review *issues_model.Review) {
		reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		request, err := issues_model.CreateReview(ctx, issues_model.CreateReviewOptions{Type: issues_model.ReviewTypeRequest, Issue: issue, Reviewer: reviewer})
		assert.NoError(t, err)
		assert.NoError(t, db.Insert(ctx, &branchroom_model.TokenIdentity{TokenID: tokenID, Agent: "helper", ApprovesAsOwner: approvesAsOwner}))
		reviewer.ExtDoerData = user_model.NewAccessTokenExtDoerData(&auth_model.AccessToken{ID: tokenID, UID: reviewer.ID, Scope: auth_model.AccessTokenScopeAll})
		review, _, err = issues_model.SubmitReview(ctx, reviewer, issue, issues_model.ReviewTypeApprove, "", "", false, nil)
		assert.NoError(t, err)
		return request, review
	}

	request, own := approve(9001, false)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: request.ID})
	assert.False(t, own.Official, "the agent's own approval never counts as the person's")

	request, asOwner := approve(9002, true)
	unittest.AssertNotExistsBean(t, &issues_model.Review{ID: request.ID})
	assert.True(t, asOwner.Official, "an approval the person let their agent make counts as theirs")
	identity, err := asOwner.AgentIdentity(ctx)
	assert.NoError(t, err)
	assert.True(t, identity.ApprovesAsOwner)

	agentReviews, err := issues_model.AgentReviewIDs(ctx, []int64{own.ID, asOwner.ID})
	assert.NoError(t, err)
	assert.Equal(t, []int64{own.ID}, agentReviews.Values())
	latest, err := issues_model.GetReviewByIssueIDAndUserID(ctx, issue.ID, 1)
	assert.NoError(t, err)
	assert.Equal(t, asOwner.ID, latest.ID)
}

func TestAddReviewRequest(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	pull := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 1})
	assert.NoError(t, pull.LoadIssue(t.Context()))
	issue := pull.Issue
	assert.NoError(t, issue.LoadRepo(t.Context()))
	reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	_, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Issue:    issue,
		Reviewer: reviewer,
		Type:     issues_model.ReviewTypeReject,
	})

	assert.NoError(t, err)
	pull.HasMerged = false
	assert.NoError(t, pull.UpdateCols(t.Context(), "has_merged"))
	issue.IsClosed = true
	_, err = issues_model.AddReviewRequest(t.Context(), issue, reviewer, &user_model.User{}, false)
	assert.Error(t, err)
	assert.True(t, issues_model.IsErrReviewRequestOnClosedPR(err))

	pull.HasMerged = true
	assert.NoError(t, pull.UpdateCols(t.Context(), "has_merged"))
	issue.IsClosed = false
	_, err = issues_model.AddReviewRequest(t.Context(), issue, reviewer, &user_model.User{}, false)
	assert.Error(t, err)
	assert.True(t, issues_model.IsErrReviewRequestOnClosedPR(err))

	// Test CODEOWNERS review request stores metadata correctly
	pull2 := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	assert.NoError(t, pull2.LoadIssue(t.Context()))
	issue2 := pull2.Issue
	assert.NoError(t, issue2.LoadRepo(t.Context()))
	reviewer2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 7})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	comment, err := issues_model.AddReviewRequest(t.Context(), issue2, reviewer2, doer, true)
	assert.NoError(t, err)
	assert.NotNil(t, comment)
	assert.NotNil(t, comment.CommentMetaData)
	assert.Equal(t, issues_model.SpecialDoerNameCodeOwners, comment.CommentMetaData.SpecialDoerName)

	issue3 := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 8})
	require.NoError(t, issue3.LoadRepo(t.Context()))
	reviewer3 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 12})
	rejection, _, err := issues_model.SubmitReview(t.Context(), reviewer3, issue3, issues_model.ReviewTypeReject, "no", "", false, nil)
	require.NoError(t, err)
	_, err = issues_model.AddReviewRequest(t.Context(), issue3, reviewer3, reviewer3, false)
	require.NoError(t, err)
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: rejection.ID}).Official)
}

func TestRecalculateReviewsOfficial(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	// PR #2 targets repo1's "master" branch. Simulate an approval that became
	// official while the PR targeted an unprotected branch.
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 3})
	reviewer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	collaboration := &repo_model.Collaboration{RepoID: issue.RepoID, UserID: reviewer.ID, Mode: perm.AccessModeRead}
	require.NoError(t, db.Insert(t.Context(), collaboration))
	review, err := issues_model.CreateReview(t.Context(), issues_model.CreateReviewOptions{
		Type:     issues_model.ReviewTypeApprove,
		Issue:    issue,
		Reviewer: reviewer,
		Official: true,
	})
	assert.NoError(t, err)

	// Protect the (now current) target branch with an approvals whitelist that
	// does not include the reviewer, mirroring a retarget onto a protected branch.
	rule := &git_model.ProtectedBranch{
		RepoID:                    issue.RepoID,
		RuleName:                  "master",
		EnableApprovalsWhitelist:  true,
		ApprovalsWhitelistUserIDs: []int64{2},
		RequiredApprovals:         1,
	}
	assert.NoError(t, db.Insert(t.Context(), rule))

	// Re-evaluating must strip the stale official flag, otherwise the approval
	// would still satisfy the protected branch's required approvals.
	assert.NoError(t, issues_model.RecalculateReviewsOfficial(t.Context(), issue))
	review = unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: review.ID})
	assert.False(t, review.Official)

	// Once the reviewer is whitelisted, re-evaluating restores the official flag.
	rule.ApprovalsWhitelistUserIDs = []int64{2, reviewer.ID}
	_, err = db.GetEngine(t.Context()).ID(rule.ID).Cols("config").Update(rule)
	assert.NoError(t, err)

	assert.NoError(t, issues_model.RecalculateReviewsOfficial(t.Context(), issue))
	review = unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: review.ID})
	assert.True(t, review.Official)

	assert.NoError(t, issue.LoadPullRequest(t.Context()))
	assert.EqualValues(t, 1, issues_model.GetGrantedApprovalsCount(t.Context(), rule, issue.PullRequest, ""))
	_, err = db.GetEngine(t.Context()).ID(collaboration.ID).Delete(&repo_model.Collaboration{})
	assert.NoError(t, err)
	assert.EqualValues(t, 0, issues_model.GetGrantedApprovalsCount(t.Context(), rule, issue.PullRequest, ""))
}

func TestTeamReviewRequestOfficial(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 12})
	assert.NoError(t, issue.LoadRepo(t.Context()))
	comment, err := issues_model.AddTeamReviewRequest(t.Context(), issue, unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 2}), &user_model.User{ID: 2}, false)
	assert.NoError(t, err)
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: comment.ReviewID}).Official)

	assert.NoError(t, db.Insert(t.Context(), &git_model.ProtectedBranch{RepoID: issue.RepoID, RuleName: "master", EnableApprovalsWhitelist: true}))
	assert.NoError(t, issues_model.RecalculateReviewsOfficial(t.Context(), issue))
	assert.False(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Review{ID: comment.ReviewID}).Official)
}

func TestTeamReviewRequestAfterApproval(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 12})
	require.NoError(t, issue.LoadRepo(ctx))
	issue.PosterID = 1 // nobody is asked to review their own pull request
	_, err := db.GetEngine(ctx).ID(issue.ID).Cols("poster_id").Update(issue)
	require.NoError(t, err)
	require.NoError(t, issue.LoadPoster(ctx))
	team := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 2})
	first, second := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	asked := func(user *user_model.User) bool {
		t.Helper()
		found, _, err := issues_model.IssueIDs(ctx, &issues_model.IssuesOptions{ReviewRequestedID: user.ID})
		require.NoError(t, err)
		return slices.Contains(found, issue.ID)
	}
	for _, keep := range []bool{false, true} {
		pulls := issue.Repo.MustGetUnit(ctx, unit.TypePullRequests)
		pulls.PullRequestsConfig().KeepTeamReviewRequests = keep
		require.NoError(t, repo_model.UpdateRepoUnitConfig(ctx, pulls))
		_, err := db.GetEngine(ctx).Where("issue_id = ?", issue.ID).Delete(new(issues_model.Review))
		require.NoError(t, err)
		_, err = issues_model.AddTeamReviewRequest(ctx, issue, team, issue.Poster, false)
		require.NoError(t, err)
		assert.True(t, asked(first))
		assert.True(t, asked(second))

		_, _, err = issues_model.SubmitReview(ctx, first, issue, issues_model.ReviewTypeApprove, "", "", false, nil)
		require.NoError(t, err)
		assert.False(t, asked(first))
		assert.Equal(t, keep, asked(second))
		open, err := issues_model.FindOpenReviewRequests(ctx, issue.ID)
		require.NoError(t, err)
		assert.Empty(t, open, "one answer is enough for the merge rules")
	}
}

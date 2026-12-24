// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"strconv"
	"testing"
	"time"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/translation"
	"gitea.dev/services/automergequeue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPullRequest_AddToTaskQueue(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	idChan := make(chan int64, 10)
	testHandler := func(items ...string) []string {
		for _, s := range items {
			id, _ := strconv.ParseInt(s, 10, 64)
			idChan <- id
		}
		return nil
	}

	cfg, err := setting.GetQueueSettings(setting.CfgProvider, "pr_patch_checker")
	assert.NoError(t, err)
	prPatchCheckerQueue, err = queue.NewWorkerPoolQueueWithContext(t.Context(), "pr_patch_checker", cfg, testHandler, true)
	assert.NoError(t, err)

	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	StartPullRequestCheckImmediately(t.Context(), pr)

	assert.Eventually(t, func() bool {
		pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
		return pr.Status == issues_model.PullRequestStatusChecking
	}, 1*time.Second, 100*time.Millisecond)

	has, err := prPatchCheckerQueue.Has(strconv.FormatInt(pr.ID, 10))
	assert.True(t, has)
	assert.NoError(t, err)

	go prPatchCheckerQueue.Run()

	select {
	case id := <-idChan:
		assert.Equal(t, pr.ID, id)
	case <-time.After(time.Second):
		assert.FailNow(t, "Timeout: nothing was added to pullRequestQueue")
	}

	has, err = prPatchCheckerQueue.Has(strconv.FormatInt(pr.ID, 10))
	assert.False(t, has)
	assert.NoError(t, err)

	pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	assert.Equal(t, issues_model.PullRequestStatusChecking, pr.Status)

	prPatchCheckerQueue.ShutdownWait(time.Second)
	prPatchCheckerQueue = nil
}

func TestWaitPullRequestCheck(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	setStatus := func(status issues_model.PullRequestStatus) {
		_, err := db.GetEngine(ctx).ID(pr.ID).Cols("status").Update(&issues_model.PullRequest{Status: status})
		assert.NoError(t, err)
	}

	// a check that finishes while the page waits hands its result over
	setStatus(issues_model.PullRequestStatusChecking)
	pr.Status = issues_model.PullRequestStatusChecking
	time.AfterFunc(80*time.Millisecond, func() {
		setStatus(issues_model.PullRequestStatusConflict)
		checkFinished(pr.ID)
	})
	start := time.Now()
	require.NoError(t, WaitPullRequestCheck(ctx, pr, 2*time.Second))
	assert.Equal(t, issues_model.PullRequestStatusConflict, pr.Status)
	assert.Less(t, time.Since(start), time.Second)

	// a check that is still running is left to the page's own refresh
	setStatus(issues_model.PullRequestStatusChecking)
	pr.Status = issues_model.PullRequestStatusChecking
	require.NoError(t, WaitPullRequestCheck(ctx, pr, 60*time.Millisecond))
	assert.Equal(t, issues_model.PullRequestStatusChecking, pr.Status)
}

func TestCheckSigningRequirementsHeadCommits(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pr.LoadBaseRepo(ctx))
	require.NoError(t, pr.LoadHeadRepo(ctx))

	check := func() error {
		pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, pr.BaseRepoID, pr.BaseBranch)
		require.NoError(t, err)
		return checkSigningRequirements(ctx, pr, pb, nil, repo_model.MergeStyleFastForwardOnly)
	}

	// No protected branch rule on the base branch: the check must pass.
	require.NoError(t, check())

	// Protected branch without RequireSignedCommits: the check must still pass.
	require.NoError(t, git_model.UpdateProtectBranch(ctx, pr.BaseRepo, &git_model.ProtectedBranch{
		RepoID:               pr.BaseRepoID,
		RuleName:             pr.BaseBranch,
		RequireSignedCommits: false,
	}, git_model.WhitelistOptions{}))
	require.NoError(t, check())

	// With RequireSignedCommits enabled: the test fixture commits have no signatures,
	// so the check must report ErrHeadCommitsNotAllVerified.
	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, pr.BaseRepoID, pr.BaseBranch)
	require.NoError(t, err)
	require.NotNil(t, pb)
	pb.RequireSignedCommits = true
	require.NoError(t, git_model.UpdateProtectBranch(ctx, pr.BaseRepo, pb, git_model.WhitelistOptions{}))
	require.ErrorIs(t, check(), ErrHeadCommitsNotAllVerified)
}

func TestCheckPullMergeableStyle(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	prUnit := unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: pr.BaseRepoID, Type: unit.TypePullRequests})
	prUnit.PullRequestsConfig().AllowMerge = false
	require.NoError(t, repo_model.UpdateRepoUnitConfig(ctx, prUnit))
	require.NoError(t, pr.LoadBaseRepo(ctx))
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	perm, err := access_model.GetDoerRepoPermission(ctx, pr.BaseRepo, doer)
	require.NoError(t, err)

	check := func() error {
		return CheckPullMergeable(ctx, doer, &perm, pr, MergeCheckTypeAuto, repo_model.MergeStyleMerge, false)
	}
	require.ErrorAs(t, check(), &ErrInvalidMergeStyle{})
	require.NoError(t, db.Insert(ctx, &git_model.ProtectedBranch{RepoID: pr.BaseRepoID, RuleName: pr.BaseBranch, ProtectedBranchConfig: git_model.ProtectedBranchConfig{RequireMergeQueue: true}}))
	require.NoError(t, check())
}

func TestMarkPullRequestAsMergeable(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	prPatchCheckerQueue = queue.CreateUniqueQueue(graceful.GetManager().ShutdownContext(), "pr_patch_checker", func(items ...string) []string { return nil })
	go prPatchCheckerQueue.Run()
	defer func() {
		prPatchCheckerQueue.ShutdownWait(time.Second)
		prPatchCheckerQueue = nil
	}()

	addToQueuePullChan := make(chan automergequeue.AutoMergeItem, 1)
	defer test.MockVariableValue(&automergequeue.AddToQueue, func(item automergequeue.AutoMergeItem) { addToQueuePullChan <- item })()

	ctx := t.Context()
	_, _ = db.GetEngine(ctx).ID(2).Update(&issues_model.PullRequest{Status: issues_model.PullRequestStatusChecking})
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.False(t, pr.HasMerged)
	require.Equal(t, issues_model.PullRequestStatusChecking, pr.Status)

	err := pull.ScheduleAutoMerge(ctx, &user_model.User{ID: 99999}, pr.ID, repo_model.MergeStyleMerge, "test msg", true)
	require.NoError(t, err)

	exist, scheduleMerge, err := pull.GetScheduledMergeByPullID(ctx, pr.ID)
	require.NoError(t, err)
	assert.True(t, exist)
	assert.True(t, scheduleMerge.Doer.IsGhost())

	markPullRequestAsMergeable(ctx, pr)
	pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.Equal(t, issues_model.PullRequestStatusMergeable, pr.Status)

	select {
	case item := <-addToQueuePullChan:
		assert.EqualValues(t, "pr:2:985f0301dba5e7b34be866819cd15ad3d8f508ee", item) // ref: refs/pull/3/head
	case <-time.After(1 * time.Second):
		assert.FailNow(t, "Timeout: nothing was added to automergequeue")
	}
}

func TestGetReadiness(t *testing.T) {
	translation.InitLocales(t.Context())
	require.NoError(t, unittest.PrepareTestDatabase())
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2}) // official rejection in the fixtures

	r, err := GetReadiness(t.Context(), pr)
	require.NoError(t, err)
	assert.Equal(t, issues_model.PullReviewChangesRequested, r.ReviewDecision)
	assert.Empty(t, r.ChecksState)
	assert.Empty(t, r.Blockers, "an unprotected branch only blocks on conflicts, drafts and dependencies")
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	sentence := func() string {
		t.Helper()
		line, err := GetStatusLine(t.Context(), doer, pr, r)
		require.NoError(t, err)
		return line.English()
	}
	assert.Equal(t, "Changes requested by Ghost. This does not block merging.", sentence())

	require.NoError(t, db.Insert(t.Context(), &git_model.ProtectedBranch{
		RepoID: 1, RuleName: "master", RequiredApprovals: 1, BlockOnRejectedReviews: true,
		EnableStatusCheck: true, StatusCheckContexts: []string{"ci"},
	}))
	r, err = GetReadiness(t.Context(), pr)
	require.NoError(t, err)
	assert.Equal(t, commitstatus.CommitStatusPending, r.ChecksState)
	assert.Equal(t, []ReadinessBlocker{BlockerChecksPending, BlockerChangesRequested, BlockerApprovals}, r.Blockers)
	assert.Equal(t, []string{"ci"}, r.MissingChecks)
	assert.Equal(t, "Changes requested by Ghost.", sentence())
	before := r.Fingerprint

	for _, name := range []string{"advisory", "ci"} {
		require.NoError(t, git_model.NewCommitStatus(t.Context(), git_model.NewCommitStatusOptions{
			Repo:         unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}),
			Creator:      unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}),
			SHA:          git.MustIDFromString(r.HeadSHA),
			CommitStatus: &git_model.CommitStatus{State: commitstatus.CommitStatusFailure, Context: name},
		}))
	}
	r, err = GetReadiness(t.Context(), pr)
	require.NoError(t, err)
	assert.Equal(t, []ReadinessBlocker{BlockerChecksFailing, BlockerChangesRequested, BlockerApprovals}, r.Blockers)
	assert.NotEqual(t, before, r.Fingerprint)
	assert.Equal(t, "ci failed.", sentence(), "a required failure outranks the review")

	// a runner can pick up a queued job in the same second
	for _, description := range []string{"Waiting to run", "In progress"} {
		require.Len(t, r.Deciding, 1)
		previous := r.Deciding[0]
		before = r.Fingerprint
		_, err = db.GetEngine(t.Context()).NoAutoTime().Insert(&git_model.CommitStatus{
			RepoID: pr.BaseRepoID, SHA: r.HeadSHA, Index: previous.Index + 1, UpdatedUnix: previous.UpdatedUnix,
			Context: previous.Context, ContextHash: previous.ContextHash, CreatorID: user_model.ActionsUserID,
			State: commitstatus.CommitStatusPending, Description: description,
		})
		require.NoError(t, err)
		r, err = GetReadiness(t.Context(), pr)
		require.NoError(t, err)
		require.Len(t, r.Deciding, 1)
		assert.Equal(t, description, r.Deciding[0].Description)
		assert.Contains(t, r.Blockers, BlockerChecksPending)
		assert.NotEqual(t, before, r.Fingerprint)
	}
	assert.Equal(t, "Changes requested by Ghost. Failed but does not block merging: advisory.", sentence())

	// with no rule left nothing blocks, and the line still says what failed
	_, err = db.GetEngine(t.Context()).Where("repo_id = ? AND branch_name = ?", 1, "master").Delete(new(git_model.ProtectedBranch))
	require.NoError(t, err)
	r, err = GetReadiness(t.Context(), pr)
	require.NoError(t, err)
	assert.Empty(t, r.Blockers)
	assert.Equal(t, "advisory failed. This does not block merging.", sentence())

	for status, want := range map[issues_model.PullRequestStatus]string{
		issues_model.PullRequestStatusConflict:  "Conflicts with master.",
		issues_model.PullRequestStatusAncestor:  "Everything in it is already in master.",
		issues_model.PullRequestStatusUnrelated: "It shares no history with master.",
		issues_model.PullRequestStatusError:     "Checking for conflicts with master failed.",
	} {
		pr.Status = status
		line, err := GetStatusLine(t.Context(), doer, pr, &Readiness{Blockers: []ReadinessBlocker{BlockerConflict}})
		require.NoError(t, err)
		assert.Equal(t, want, line.English())
	}
	pr.Status = issues_model.PullRequestStatusMergeable

	before = r.Fingerprint
	require.NoError(t, pull.ScheduleAutoMerge(t.Context(), doer, pr.ID, repo_model.MergeStyleMerge, "", false))
	r, err = GetReadiness(t.Context(), pr)
	require.NoError(t, err)
	assert.NotEqual(t, before, r.Fingerprint, "a client that watches the fingerprint must notice the line change")
}

func TestMergeableState(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	assert.Equal(t, "clean", MergeableState(t.Context(), pr))

	for status, expected := range map[issues_model.PullRequestStatus]string{
		issues_model.PullRequestStatusChecking:  "unknown",
		issues_model.PullRequestStatusConflict:  "dirty",
		issues_model.PullRequestStatusUnrelated: "dirty",
		issues_model.PullRequestStatusAncestor:  "blocked",
	} {
		pr.Status = status
		assert.Equal(t, expected, MergeableState(t.Context(), pr), status)
	}
	pr.Status = issues_model.PullRequestStatusMergeable

	restoreTitle := test.MockVariableValue(&pr.Issue.Title, "WIP: "+pr.Issue.Title)
	assert.Equal(t, "blocked", MergeableState(t.Context(), pr))
	restoreTitle()

	require.NoError(t, db.Insert(t.Context(), &git_model.ProtectedBranch{RepoID: pr.BaseRepoID, RuleName: pr.BaseBranch, RequiredApprovals: 1}))
	assert.Equal(t, "blocked", MergeableState(t.Context(), pr))
}

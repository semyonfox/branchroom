// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/agit"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	pull_service.AddPullRequestToCheckQueue = func(int64) {}
	unittest.MainTest(m)
}

func queueWithPendingChecks(t *testing.T) *queueState {
	t.Helper()
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	const branch = "master"
	first := &pull_model.MergeQueueEntry{
		RepoID: repo.ID, BaseBranch: branch, PullID: 2, EnqueuerID: repo.OwnerID, BaseSHA: "base", GroupHeadSHA: strings.Repeat("a", 40),
		GroupRef: pull_model.MergeQueueGroupRef(branch, 3, "base"), ChecksStartedUnix: timeutil.TimeStampNow().AddDuration(-time.Hour),
	}
	next := &pull_model.MergeQueueEntry{
		RepoID: repo.ID, BaseBranch: branch, PullID: 5, EnqueuerID: repo.OwnerID, BaseSHA: first.GroupHeadSHA, GroupHeadSHA: strings.Repeat("b", 40),
		GroupRef: pull_model.MergeQueueGroupRef(branch, 5, first.GroupHeadSHA), ChecksStartedUnix: timeutil.TimeStampNow(),
	}
	require.NoError(t, db.Insert(ctx, first, next))
	entries, err := GetQueue(ctx, repo, branch)
	require.NoError(t, err)
	return &queueState{repo: repo, branch: branch, entries: entries, rule: &git_model.ProtectedBranch{}}
}

func setQueueCheck(t *testing.T, entry *QueueEntry, status commitstatus.CommitStatusState) {
	t.Helper()
	require.NoError(t, git_model.NewCommitStatus(t.Context(), git_model.NewCommitStatusOptions{
		Repo: entry.PullRequest.BaseRepo, Creator: entry.Enqueuer, SHA: git.MustIDFromString(entry.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "ci", State: status},
	}))
}

func readyGroup(t *testing.T, state *queueState) []*QueueEntry {
	t.Helper()
	group, err := state.readyGroup(t.Context(), state.entries[0].BaseSHA)
	require.NoError(t, err)
	return group
}

func checkQueueStatus(t *testing.T, state *queueState, entry *QueueEntry, status commitstatus.CommitStatusState, want pull_model.MergeQueueEntryState) {
	t.Helper()
	setQueueCheck(t, entry, status)
	readyGroup(t, state)
	unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: entry.ID, State: want})
}

func assertRemoved(t *testing.T, pr *issues_model.PullRequest, reason issues_model.MergeQueueRemovalReason) *issues_model.Comment {
	t.Helper()
	unittest.AssertNotExistsBean(t, &pull_model.MergeQueueEntry{PullID: pr.ID})
	return unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: pr.IssueID, Type: issues_model.CommentTypePRRemovedFromMergeQueue, Content: string(reason)})
}

func TestMergeQueueCheckRerunsAndHeadGreen(t *testing.T) {
	state := queueWithPendingChecks(t)
	first, next := state.entries[0], state.entries[1]
	state.rule.EnableStatusCheck = true
	state.rule.MergeQueue = git_model.MergeQueueConfig{GroupingStrategy: git_model.MergeQueueGroupingHeadGreen, MaxEntriesToMerge: 2, CheckResponseTimeoutMinutes: 180}

	checkQueueStatus(t, state, first, commitstatus.CommitStatusSuccess, pull_model.MergeQueueStateMergeable)
	checkQueueStatus(t, state, first, commitstatus.CommitStatusFailure, pull_model.MergeQueueStateUnmergeable)
	checkQueueStatus(t, state, first, commitstatus.CommitStatusSuccess, pull_model.MergeQueueStateMergeable)
	checkQueueStatus(t, state, first, commitstatus.CommitStatusPending, pull_model.MergeQueueStateAwaitingChecks)
	checkQueueStatus(t, state, next, commitstatus.CommitStatusFailure, pull_model.MergeQueueStateUnmergeable) // it may be the fault of the first
	state.rule.MergeQueue.CheckResponseTimeoutMinutes = 30
	setQueueCheck(t, next, commitstatus.CommitStatusSuccess)
	assert.Len(t, readyGroup(t, state), 2)
	unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: first.ID, State: pull_model.MergeQueueStateUnmergeable})
	state.rule.MergeQueue.MaxEntriesToMerge = 1
	readyGroup(t, state)
	assertRemoved(t, first.PullRequest, issues_model.MergeQueueRemovedChecksTimeout)
}

// a job whose matrix comes from an earlier job posts no status until that job is done
func TestMergeQueueWaitsForDeferredMatrix(t *testing.T) {
	state := queueWithPendingChecks(t)
	first := state.entries[0]
	state.rule.EnableStatusCheck = true
	state.rule.MergeQueue = git_model.MergeQueueConfig{GroupingStrategy: git_model.MergeQueueGroupingHeadGreen, MaxEntriesToMerge: 1, CheckResponseTimeoutMinutes: 180}
	run := &actions_model.ActionRun{RepoID: state.repo.ID, Index: 9000, WorkflowID: "ci.yaml", CommitSHA: first.GroupHeadSHA, Ref: first.GroupRef, TriggerEvent: "merge_group", Status: actions_model.StatusRunning}
	require.NoError(t, db.Insert(t.Context(), run))
	setup := &actions_model.ActionRunJob{RunID: run.ID, RepoID: state.repo.ID, CommitSHA: first.GroupHeadSHA, Name: "setup", Status: actions_model.StatusSuccess}
	build := &actions_model.ActionRunJob{RunID: run.ID, RepoID: state.repo.ID, CommitSHA: first.GroupHeadSHA, Name: "build", Status: actions_model.StatusPending, IsMatrixDeferred: true}
	require.NoError(t, db.Insert(t.Context(), setup, build))
	require.NoError(t, git_model.NewCommitStatus(t.Context(), git_model.NewCommitStatusOptions{
		Repo: state.repo, Creator: user_model.NewActionsUser(), SHA: git.MustIDFromString(first.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "ci.yaml / setup (merge_group)", State: commitstatus.CommitStatusSuccess, TargetURL: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", state.repo.Link(), run.ID, setup.ID)},
	}))
	assert.Empty(t, readyGroup(t, state))

	build.Status = actions_model.StatusSkipped
	_, err := db.GetEngine(t.Context()).ID(build.ID).Cols("status").Update(build)
	require.NoError(t, err)
	assert.Len(t, readyGroup(t, state), 1)
}

func TestMergeQueueStaleChecks(t *testing.T) {
	state := queueWithPendingChecks(t)
	first := state.entries[0]
	state.rule.EnableStatusCheck = true
	state.rule.MergeQueue = git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())
	state.rule.MergeQueue.CheckResponseTimeoutMinutes = 180
	ctx := t.Context()
	setQueueCheck(t, first, commitstatus.CommitStatusSuccess)
	_, err := db.GetEngine(ctx).Where("sha = ?", first.GroupHeadSHA).NoAutoTime().Cols("created_unix").
		Update(&git_model.CommitStatus{CreatedUnix: first.ChecksStartedUnix - 1})
	require.NoError(t, err)
	assert.Empty(t, readyGroup(t, state), "a previous group tested this SHA")

	run := &actions_model.ActionRun{RepoID: state.repo.ID, Index: 9000, WorkflowID: "ci.yaml", Ref: first.GroupRef, CommitSHA: first.GroupHeadSHA, TriggerEvent: "merge_group", Created: first.ChecksStartedUnix - 1}
	_, err = db.GetEngine(ctx).NoAutoTime().Insert(run)
	require.NoError(t, err)
	job := &actions_model.ActionRunJob{RunID: run.ID, RepoID: state.repo.ID, CommitSHA: first.GroupHeadSHA, Status: actions_model.StatusSuccess}
	require.NoError(t, db.Insert(ctx, job))
	require.NoError(t, git_model.NewCommitStatus(ctx, git_model.NewCommitStatusOptions{
		Repo: state.repo, Creator: user_model.NewActionsUser(), SHA: git.MustIDFromString(first.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "ci", State: commitstatus.CommitStatusSuccess, TargetURL: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", state.repo.Link(), run.ID, job.ID)},
	}))
	assert.Empty(t, readyGroup(t, state), "an earlier run finished late")
	other := state.entries[1]
	state.entries = state.entries[:1]
	state.recovering = true
	events := &mergeQueueEvents{branch: state.branch}
	notify_service.RegisterNotifier(events)
	defer func() { events.branch = "" }()
	start := first.ChecksStartedUnix
	for range 2 {
		first.MergeQueueEntry = unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: first.ID})
		assert.Empty(t, readyGroup(t, state))
		assert.Equal(t, start, first.ChecksStartedUnix)
		assert.Equal(t, []string{first.GroupHeadSHA}, events.requested)
	}
	setQueueCheck(t, first, commitstatus.CommitStatusSuccess)
	assert.Len(t, readyGroup(t, state), 1)
	state.rule.EnableStatusCheck = false
	state.entries = []*QueueEntry{other}
	events.requested = nil
	assert.Len(t, readyGroup(t, state), 1)
	assert.Empty(t, events.requested, "no checks are required")
}

func TestMergeQueueRebuiltRun(t *testing.T) {
	ctx := t.Context()
	state := queueWithPendingChecks(t)
	state.entries = state.entries[:1]
	first := state.entries[0]
	state.rule.EnableStatusCheck = true
	state.rule.MergeQueue = git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())
	defer timeutil.MockSet(time.Now().Add(-time.Second))()
	start := timeutil.TimeStampNow()
	newRun := func(index int64, created timeutil.TimeStamp) *actions_model.ActionRun {
		run := &actions_model.ActionRun{RepoID: state.repo.ID, Index: index, WorkflowID: "ci.yaml", Ref: first.GroupRef, CommitSHA: first.GroupHeadSHA, TriggerEvent: "merge_group", Created: created}
		_, err := db.GetEngine(ctx).NoAutoTime().Insert(run)
		require.NoError(t, err)
		return run
	}
	newJob := func(run *actions_model.ActionRun) *actions_model.ActionRunJob {
		job := &actions_model.ActionRunJob{RunID: run.ID, RepoID: state.repo.ID, CommitSHA: first.GroupHeadSHA}
		require.NoError(t, db.Insert(ctx, job))
		return job
	}
	check := "ci"
	report := func(job *actions_model.ActionRunJob, result commitstatus.CommitStatusState) {
		require.NoError(t, git_model.NewCommitStatus(ctx, git_model.NewCommitStatusOptions{
			Repo: state.repo, Creator: user_model.NewActionsUser(), SHA: git.MustIDFromString(first.GroupHeadSHA),
			CommitStatus: &git_model.CommitStatus{Context: check, State: result, TargetURL: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", state.repo.Link(), job.RunID, job.ID)},
		}))
	}
	previous := newJob(newRun(9000, start))
	require.NoError(t, state.requestBatchChecks(ctx, state.entries, first.BaseSHA))
	first.MergeQueueEntry = unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: first.ID})
	report(previous, commitstatus.CommitStatusSuccess)
	assert.Empty(t, readyGroup(t, state), "the new request has no run yet")

	older := newJob(newRun(9001, start))
	current := newJob(newRun(9002, start))
	report(current, commitstatus.CommitStatusPending)
	require.Empty(t, readyGroup(t, state))
	report(older, commitstatus.CommitStatusSuccess)
	assert.Empty(t, readyGroup(t, state), "the older run finished last")
	report(current, commitstatus.CommitStatusSuccess)
	assert.Len(t, readyGroup(t, state), 1)

	newest := newRun(9003, start+1)
	assert.Empty(t, readyGroup(t, state), "the newest run has no jobs yet")
	report(newJob(newRun(9004, start)), commitstatus.CommitStatusSuccess)
	assert.Empty(t, readyGroup(t, state), "creation time precedes run ID")
	report(newJob(newest), commitstatus.CommitStatusSuccess)
	assert.Len(t, readyGroup(t, state), 1)

	check = "gone"
	report(older, commitstatus.CommitStatusSuccess)
	assert.Empty(t, readyGroup(t, state), "the current run may still get to this job")
	finish := func(status actions_model.Status) {
		_, err := db.GetEngine(ctx).Table(newest).Where("id = ?", newest.ID).Update(map[string]any{"status": status})
		require.NoError(t, err)
	}
	finish(actions_model.StatusFailure)
	assert.Empty(t, readyGroup(t, state), "its failure may not be posted yet")
	finish(actions_model.StatusSuccess)
	assert.Len(t, readyGroup(t, state), 1, "the current run passed without this job")

	state.rule.StatusCheckContexts = []string{"filtered"}
	assert.Empty(t, readyGroup(t, state))
	require.NoError(t, git_model.NewCommitStatus(ctx, git_model.NewCommitStatusOptions{
		Repo: state.repo, Creator: user_model.NewActionsUser(), SHA: git.MustIDFromString(first.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "filtered", State: commitstatus.CommitStatusSkipped},
	}))
	first.ChecksStartedUnix += 2 // the same commit was queued again, its skipped check is not posted twice
	newRun(9005, first.ChecksStartedUnix)
	assert.Len(t, readyGroup(t, state), 1)
}

func TestMergeQueueAllGreen(t *testing.T) {
	state := queueWithPendingChecks(t)
	first, next := state.entries[0], state.entries[1]
	state.rule.MergeQueue = git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())
	state.rule.MergeQueue.CheckResponseTimeoutMinutes = 180

	require.NoError(t, db.Insert(t.Context(), &actions_model.ActionScopedWorkflowSource{
		OwnerID: state.repo.OwnerID, SourceRepoID: state.repo.ID,
		WorkflowConfigs: map[string]*actions_model.ScopedWorkflowConfig{"ci.yaml": {Required: true, Patterns: []string{"ci"}}},
	}))
	checkQueueStatus(t, state, next, commitstatus.CommitStatusFailure, pull_model.MergeQueueStateUnmergeable)
	setQueueCheck(t, first, commitstatus.CommitStatusSuccess)
	assert.Equal(t, []*QueueEntry{first}, readyGroup(t, state))
	assertRemoved(t, next.PullRequest, issues_model.MergeQueueRemovedChecksFailed)
}

func prepareQueuePulls(t *testing.T, branch string, minEntries int) (*git_model.ProtectedBranch, *issues_model.PullRequest, *issues_model.PullRequest) {
	t.Helper()
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	rule := &git_model.ProtectedBranch{
		Repo: repo, RepoID: repo.ID, RuleName: branch,
		ProtectedBranchConfig: git_model.ProtectedBranchConfig{RequireMergeQueue: true, MergeQueue: git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())},
	}
	rule.MergeQueue.MinEntriesToMerge = minEntries
	require.NoError(t, db.Insert(ctx, rule))
	first := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	next := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 5})
	for _, pr := range []*issues_model.PullRequest{first, next} {
		pr.BaseRepo, pr.BaseBranch = repo, branch
		require.NoError(t, pr.UpdateCols(ctx, "base_branch"))
	}
	return rule, first, next
}

func enqueuePull(t *testing.T, pr *issues_model.PullRequest, jump bool) *pull_model.MergeQueueEntry {
	t.Helper()
	entry, _, err := Enqueue(t.Context(), pr.BaseRepo.MustOwner(t.Context()), pr, jump, "", false)
	require.NoError(t, err)
	return entry
}

func TestProcessQueueBuildFailuresAndDisabledPulls(t *testing.T) {
	ctx := t.Context()
	const branch = "queue-build-failures"
	rule, emptyPR, conflictingPR := prepareQueuePulls(t, branch, 1)
	repo := rule.Repo
	require.NoError(t, git.ForceFastImport(ctx, repo, []git.FastImportCommand{{
		Ref: git.BranchPrefix + branch, From: git.BranchPrefix + emptyPR.HeadBranch,
		Files: []git.FastImportFile{{Path: "File-WoW", Content: "conflicting change"}},
	}}))
	defer func() { require.NoError(t, git.RemoveRef(ctx, repo, git.BranchPrefix+branch)) }()
	enqueuePull(t, emptyPR, false)
	enqueuePull(t, conflictingPR, false)

	t.Run("temporary repository unavailable", func(t *testing.T) {
		defer test.MockVariableValue(&setting.AppDataPath, filepath.Join(t.TempDir(), "missing"))()
		require.ErrorIs(t, processQueue(ctx, repo.ID, branch), fs.ErrNotExist)
		unittest.AssertCount(t, &pull_model.MergeQueueEntry{BaseBranch: branch, State: pull_model.MergeQueueStateQueued}, 2)
	})
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	assertRemoved(t, emptyPR, issues_model.MergeQueueRemovedNotMergeable)
	assertRemoved(t, conflictingPR, issues_model.MergeQueueRemovedConflict)

	base, err := git.GetBranchCommitID(ctx, repo, branch)
	require.NoError(t, err)
	entry := enqueuePull(t, conflictingPR, false)
	entry.BaseSHA, entry.GroupHeadSHA, entry.GroupRef = base, entry.HeadSHA, pull_model.MergeQueueGroupRef(branch, conflictingPR.Index, base)
	require.NoError(t, git.UpdateRef(ctx, repo, entry.GroupRef, entry.HeadSHA))
	require.NoError(t, pull_model.UpdateMergeQueueEntry(ctx, entry))
	require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo, nil, []unit.Type{unit.TypePullRequests}))
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	assert.False(t, git.IsReferenceExist(ctx, repo, entry.GroupRef))
	assertRemoved(t, conflictingPR, issues_model.MergeQueueRemovedNotMergeable)
}

type mergeQueueEvents struct {
	notify_service.NullNotifier
	branch    string
	log       []string
	requested []string
}

func (events *mergeQueueEvents) PullRequestMergeQueueChanged(_ctx context.Context, _doer *user_model.User, pr *issues_model.PullRequest, action api.HookIssueAction, reason issues_model.MergeQueueRemovalReason) {
	if pr.BaseBranch == events.branch && action == api.HookIssueDequeued {
		events.log = append(events.log, fmt.Sprintf("%d %s merged=%t closed=%t", pr.ID, reason, pr.HasMerged, pr.Issue.IsClosed))
	}
}

func (events *mergeQueueEvents) MergeGroupChanged(_ctx context.Context, _doer *user_model.User, _repo *repo_model.Repository, entry *pull_model.MergeQueueEntry, action api.HookMergeGroupAction, reason string) {
	if entry.BaseBranch == events.branch && action == api.HookMergeGroupChecksRequested {
		events.requested = append(events.requested, entry.GroupHeadSHA)
	}
	if entry.BaseBranch == events.branch && action == api.HookMergeGroupDestroyed {
		events.log = append(events.log, fmt.Sprintf("%d %s", entry.PullID, reason))
	}
}

const connectionErrorHook = "echo 'error: " + private.InternalServerConnectionError + "' >&2\nexit 1"

func setPreReceiveHook(t *testing.T, repo *repo_model.Repository, script string) func() {
	t.Helper()
	hooks := t.TempDir()
	require.NoError(t, git.ManagedConfigSet(t.Context(), repo, "core.hooksPath", hooks))
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "pre-receive"), []byte("#!/bin/sh\n"+script+"\n"), 0o755))
	return func() {
		require.NoError(t, gitcmd.NewCommand("config", "--unset", "core.hooksPath").WithRepo(repo).RunWithStderr(t.Context()))
	}
}

func TestProcessQueueRestoresInterruptedMerge(t *testing.T) {
	defer test.MockVariableValue(&setting.Repository.PullRequest.DefaultDeleteBranchAfterMerge, false)()
	ctx := t.Context()
	const branch = "queue-recovery"
	rule, regularPR, priorityPR := prepareQueuePulls(t, branch, 3)
	repo := rule.Repo
	owner := repo.MustOwner(ctx)
	require.NoError(t, git.CreateBranch(ctx, repo, branch, repo.DefaultBranch))
	defer func() { require.NoError(t, git.RemoveRef(ctx, repo, git.BranchPrefix+branch)) }()
	require.NoError(t, pull_model.ScheduleAutoMerge(ctx, owner, regularPR.ID, repo_model.MergeStyleMerge, "", false))
	defer timeutil.MockSet(time.Now())()
	enqueuePull(t, priorityPR, true)
	queued := enqueuePull(t, regularPR, false)
	unittest.AssertNotExistsBean(t, &pull_model.AutoMerge{PullID: regularPR.ID})
	_, _, err := Enqueue(ctx, owner, regularPR, false, "", false)
	require.ErrorIs(t, err, pull_model.ErrAlreadyInMergeQueue)
	assert.Equal(t, queued.ID, enqueuePull(t, regularPR, true).ID)
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	entries, err := pull_model.GetMergeQueueEntries(ctx, repo.ID, branch)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, queued.ID, entries[0].ID)
	for i, entry := range entries {
		position, err := pull_model.GetMergeQueuePosition(ctx, entry)
		require.NoError(t, err)
		assert.Equal(t, i+1, position)
	}

	events := &mergeQueueEvents{branch: branch}
	notify_service.RegisterNotifier(events)
	defer func() { events.branch = "" }()
	defer setPreReceiveHook(t, repo, connectionErrorHook)()
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	_, err = db.GetEngine(ctx).ID(entries[1].ID).Cols("created_unix").Update(&pull_model.MergeQueueEntry{CreatedUnix: timeutil.TimeStampNow().AddDuration(-time.Hour)})
	require.NoError(t, err)
	require.ErrorContains(t, processQueue(ctx, repo.ID, branch), private.InternalServerConnectionError)
	for _, entry := range entries {
		unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: entry.ID, State: pull_model.MergeQueueStateMergeable})
		pr := &issues_model.PullRequest{ID: entry.PullID, MergedCommitID: entry.GroupHeadSHA, MergerID: owner.ID, MergedUnix: timeutil.TimeStampNow()}
		require.NoError(t, pr.UpdateCols(ctx, "merged_commit_id", "merger_id", "merged_unix"))
	}
	require.NoError(t, git.UpdateRef(ctx, repo, git.BranchPrefix+branch, entries[1].GroupHeadSHA))
	require.NoError(t, git_model.DeleteProtectedBranch(ctx, repo, rule.ID))
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	assert.Equal(t, []string{"2 merged", "2 merged merged=true closed=true", "5 merged", "5 merged merged=true closed=true"}, events.log)
	unittest.AssertNotExistsBean(t, &pull_model.MergeQueueEntry{BaseBranch: branch})
	for _, entry := range entries {
		assert.False(t, git.IsReferenceExist(ctx, repo, entry.GroupRef))
	}
}

func TestProcessQueueDropsEntryChangingProtectedFiles(t *testing.T) {
	ctx := t.Context()
	const branch = "queue-protected-files"
	rule, _, pr := prepareQueuePulls(t, branch, 1)
	repo := rule.Repo
	require.NoError(t, git.CreateBranch(ctx, repo, branch, repo.DefaultBranch))
	defer func() { require.NoError(t, git.RemoveRef(ctx, repo, git.BranchPrefix+branch)) }()
	enqueuePull(t, pr, false)
	require.NoError(t, processQueue(ctx, repo.ID, branch))

	defer setPreReceiveHook(t, repo, connectionErrorHook)()
	rule.ProtectedFilePatterns = "file-wow"
	_, err := db.GetEngine(ctx).ID(rule.ID).Cols("config").Update(rule)
	require.NoError(t, err)
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	assertRemoved(t, pr, issues_model.MergeQueueRemovedNotMergeable)
}

func TestProcessQueueHookDeclinedGroup(t *testing.T) {
	ctx := t.Context()
	const branch = "queue-hook-declined"
	rule, declinedPR, queuedPR := prepareQueuePulls(t, branch, 2)
	repo := rule.Repo
	require.NoError(t, git.CreateBranch(ctx, repo, branch, repo.DefaultBranch))
	defer func() { require.NoError(t, git.RemoveRef(ctx, repo, git.BranchPrefix+branch)) }()
	enqueuePull(t, declinedPR, false)
	enqueuePull(t, queuedPR, false)
	require.NoError(t, processQueue(ctx, repo.ID, branch))

	defer setPreReceiveHook(t, repo, "echo 'invalid commit message' >&2\nexit 1")()
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{PullID: declinedPR.ID})
	defer timeutil.MockSet(time.Now().Add(10 * time.Minute))()
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	assert.Equal(t, "invalid commit message", assertRemoved(t, declinedPR, issues_model.MergeQueueRemovedPushRejected).CommentMetaData.MergeFailureMessage)
	unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{PullID: queuedPR.ID})
}

func TestProcessQueueMissingHeads(t *testing.T) {
	ctx := t.Context()
	rule, missingRepo, missingRef := prepareQueuePulls(t, "master", 1)
	repo := rule.Repo
	enqueuePull(t, missingRepo, false)
	entry := enqueuePull(t, missingRef, false)
	t.Run("queued head rejects rename, update and AGit update", func(t *testing.T) {
		doer := repo.MustOwner(ctx)
		_, err := repo_service.RenameBranch(ctx, repo, doer, missingRepo.HeadBranch, "new-head")
		require.ErrorIs(t, err, issues_model.ErrQueuedPullHead)
		require.ErrorIs(t, pull_service.Update(missingRepo, doer, "", false), issues_model.ErrQueuedPullHead)
		missingRepo.Flow, missingRepo.HeadBranch = issues_model.PullRequestFlowAGit, doer.LowerName+"/topic"
		require.NoError(t, missingRepo.UpdateCols(ctx, "flow", "head_branch"))
		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		results, err := agit.ProcReceive(ctx, repo, gitRepo, access_model.Permission{}, &agit.ProcReceiveOptions{
			OldCommitIDs: []string{""}, NewCommitIDs: []string{missingRepo.MergeBase}, RefFullNames: []git.RefName{"refs/for/master/topic"}, Doer: doer,
		})
		require.NoError(t, err)
		assert.Contains(t, results[0].Err, "merge queue")
	})
	missingRepo.HeadRepoID = unittest.NonexistentID
	require.NoError(t, missingRepo.UpdateCols(ctx, "head_repo_id"))
	require.NoError(t, git.RemoveRef(ctx, repo, missingRef.GetGitHeadRefName()))
	defer func() { require.NoError(t, git.UpdateRef(ctx, repo, missingRef.GetGitHeadRefName(), entry.HeadSHA)) }()
	require.NoError(t, processQueue(ctx, repo.ID, missingRepo.BaseBranch))
	assertRemoved(t, missingRepo, issues_model.MergeQueueRemovedHeadChanged)
	assertRemoved(t, missingRef, issues_model.MergeQueueRemovedHeadChanged)
}

func TestDequeueByActionsUser(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pr.LoadIssue(t.Context()))
	pr.Issue.PosterID = user_model.ActionsUserID // opened by another job
	require.NoError(t, db.Insert(t.Context(), &pull_model.MergeQueueEntry{RepoID: pr.BaseRepoID, BaseBranch: pr.BaseBranch, PullID: pr.ID, EnqueuerID: 2}))
	require.ErrorIs(t, Dequeue(t.Context(), user_model.NewActionsUser(), access_model.Permission{}, pr), util.ErrPermissionDenied)
}

func queueBatch(t *testing.T, size, concurrency int) *queueState {
	t.Helper()
	const branch = "queue-batch"
	rule, template, _ := prepareQueuePulls(t, branch, 1)
	ctx, repo := t.Context(), rule.Repo
	rule.MergeQueue.GroupingStrategy, rule.MergeQueue.MaxEntriesToMerge = git_model.MergeQueueGroupingBatch, size
	rule.MergeQueue.MaxEntriesToBuild = concurrency
	rule.EnableStatusCheck = true
	_, err := db.GetEngine(ctx).ID(rule.ID).AllCols().Update(rule)
	require.NoError(t, err)
	require.NoError(t, git.CreateBranch(ctx, repo, branch, repo.DefaultBranch))
	t.Cleanup(func() { _ = git.RemoveRef(context.Background(), repo, git.BranchPrefix+branch) })
	require.NoError(t, template.LoadIssue(ctx))
	for i := range size {
		issue := &issues_model.Issue{RepoID: repo.ID, Index: int64(900 + i), PosterID: template.Issue.PosterID, Title: fmt.Sprintf("batch %d", i), IsPull: true}
		require.NoError(t, db.Insert(ctx, issue))
		pr := &issues_model.PullRequest{
			IssueID: issue.ID, Index: issue.Index, HeadRepoID: repo.ID, BaseRepoID: repo.ID, BaseRepo: repo, HeadBranch: fmt.Sprintf("batch-%d", i),
			BaseBranch: branch, Status: issues_model.PullRequestStatusMergeable,
		}
		require.NoError(t, db.Insert(ctx, pr))
		ref := pr.GetGitHeadRefName()
		require.NoError(t, git.ForceFastImport(ctx, repo, []git.FastImportCommand{{
			Ref: ref, From: git.BranchPrefix + branch, Files: []git.FastImportFile{{Path: fmt.Sprintf("batch/%d", i), Content: "x"}},
		}}))
		t.Cleanup(func() { _ = git.RemoveRef(context.Background(), repo, ref) })
		head, err := git.GetFullCommitID(ctx, repo, ref)
		require.NoError(t, err)
		require.NoError(t, git.UpdateRef(ctx, repo, git.BranchPrefix+pr.HeadBranch, head))
		t.Cleanup(func() { _ = git.RemoveRef(context.Background(), repo, git.BranchPrefix+pr.HeadBranch) })
		require.NoError(t, db.Insert(ctx, &git_model.Branch{RepoID: repo.ID, Name: pr.HeadBranch, CommitID: head, PusherID: repo.OwnerID}))
		enqueuePull(t, pr, false)
	}
	return &queueState{repo: repo, branch: branch}
}

func TestMergeQueueHealth(t *testing.T) {
	for _, tt := range []struct {
		Health
		groups bool
	}{{Health{0, 0}, true}, {Health{1, 1}, true}, {Health{2, 2}, false}, {Health{5, 50}, true}, {Health{6, 50}, false}} {
		assert.Equal(t, tt.groups, tt.TestsGroups(), "%+v", tt.Health)
	}

	const branch = "queue-health"
	rule, merged, removed := prepareQueuePulls(t, branch, 1)
	merged.HasMerged, merged.MergedUnix = true, timeutil.TimeStampNow()
	require.NoError(t, merged.UpdateCols(t.Context(), "has_merged", "merged_unix"))
	insert := func(pr *issues_model.PullRequest, commentType issues_model.CommentType, content issues_model.MergeQueueRemovalReason) {
		require.NoError(t, db.Insert(t.Context(), &issues_model.Comment{IssueID: pr.IssueID, Type: commentType, Content: string(content)}))
	}
	insert(merged, issues_model.CommentTypePRAddedToMergeQueue, "")
	insert(removed, issues_model.CommentTypePRRemovedFromMergeQueue, issues_model.MergeQueueRemovedChecksFailed)
	insert(removed, issues_model.CommentTypePRRemovedFromMergeQueue, issues_model.MergeQueueRemovedConflict)
	health, err := GetHealth(t.Context(), rule.RepoID, branch)
	require.NoError(t, err)
	assert.Equal(t, Health{Failed: 1, Outcomes: 2}, health)
}

// a failed job gets a second try before its pull request is removed
func TestMergeQueueSecondTry(t *testing.T) {
	defer test.MockVariableValue(&actions_service.EmitJobsIfReadyByRun, func(int64) error { return nil })()
	t.Run("Failure", func(t *testing.T) { testMergeQueueSecondTry(t, actions_model.StatusFailure) })
	t.Run("Cancelled", func(t *testing.T) { testMergeQueueSecondTry(t, actions_model.StatusCancelled) })
}

func testMergeQueueSecondTry(t *testing.T, result actions_model.Status) {
	state := queueWithPendingChecks(t)
	first := state.entries[0]
	state.rule.EnableStatusCheck, state.rule.StatusCheckContexts = true, []string{"ci"}
	state.rule.MergeQueue = git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())
	state.rule.MergeQueue.CheckResponseTimeoutMinutes = 180
	run := &actions_model.ActionRun{
		RepoID: state.repo.ID, OwnerID: state.repo.OwnerID, TriggerUserID: first.EnqueuerID, Index: 9000, WorkflowID: "ci.yaml", CommitSHA: first.GroupHeadSHA, Ref: first.GroupRef,
		Event: webhook_module.HookEventMergeGroup, TriggerEvent: "merge_group", EventPayload: "{}", Status: actions_model.StatusRunning,
	}
	require.NoError(t, db.Insert(t.Context(), run))
	attempt := &actions_model.ActionRunAttempt{RepoID: state.repo.ID, RunID: run.ID, Attempt: 1, Status: actions_model.StatusRunning}
	require.NoError(t, db.Insert(t.Context(), attempt))
	run.LatestAttemptID = attempt.ID
	job := &actions_model.ActionRunJob{
		RunID: run.ID, RunAttemptID: attempt.ID, AttemptJobID: 1, RepoID: state.repo.ID, OwnerID: state.repo.OwnerID, CommitSHA: first.GroupHeadSHA, Name: "test", JobID: "test", Status: result,
		WorkflowPayload: []byte("name: ci\non: merge_group\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: exit 1\n"),
	}
	require.NoError(t, db.Insert(t.Context(), job))
	setStatus := func(status actions_model.Status) {
		run.Status, attempt.Status = status, status
		require.NoError(t, actions_model.UpdateRun(t.Context(), run, "status", "latest_attempt_id"))
		_, err := db.GetEngine(t.Context()).ID(run.LatestAttemptID).Cols("status").Update(attempt)
		require.NoError(t, err)
	}
	optional := *run
	optional.ID, optional.Index, optional.WorkflowID, optional.LatestAttemptID, optional.Status = 0, 9001, "optional.yaml", 0, result
	require.NoError(t, db.Insert(t.Context(), &optional))
	otherJob := *job
	otherJob.ID, otherJob.RunID, otherJob.RunAttemptID = 0, optional.ID, 0
	require.NoError(t, db.Insert(t.Context(), &otherJob))
	report := func(status commitstatus.CommitStatusState) {
		require.NoError(t, git_model.NewCommitStatus(t.Context(), git_model.NewCommitStatusOptions{
			Repo: state.repo, Creator: user_model.NewActionsUser(), SHA: git.MustIDFromString(first.GroupHeadSHA),
			CommitStatus: &git_model.CommitStatus{Context: "ci", State: status, TargetURL: fmt.Sprintf("%s/actions/runs/%d/jobs/%d", state.repo.Link(), run.ID, job.ID)},
		}))
	}
	require.NoError(t, git_model.NewCommitStatus(t.Context(), git_model.NewCommitStatusOptions{
		Repo: state.repo, Creator: first.Enqueuer, SHA: git.MustIDFromString(first.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "optional", State: commitstatus.CommitStatusFailure},
	}))
	attempts := func() int { return unittest.GetCount(t, &actions_model.ActionRunAttempt{RunID: run.ID}) }

	setStatus(actions_model.StatusRunning)
	report(commitstatus.CommitStatusFailure)
	assert.Empty(t, readyGroup(t, state))
	assert.Equal(t, 1, attempts(), "the rest of the run has to finish first")
	state.rule.MergeQueue.CheckResponseTimeoutMinutes = 30
	checks, err := state.groupChecks(t.Context(), state.entries, state.rule.StatusCheckContexts)
	require.NoError(t, err)
	waiting, err := state.secondTry(t.Context(), first, checks[first.GroupHeadSHA])
	require.NoError(t, err)
	assert.False(t, waiting, "but not longer than checks may take")
	state.rule.MergeQueue.CheckResponseTimeoutMinutes = 180

	assert.Zero(t, unittest.GetCount(t, &actions_model.ActionRunAttempt{RunID: optional.ID}), "an unrelated workflow must not be rerun")
	setStatus(result)
	state.rule.MergeQueue.MaxEntriesToBuild = 0
	assert.Empty(t, readyGroup(t, state))
	assert.Equal(t, 1, attempts(), "builds are paused")
	state.rule.MergeQueue.MaxEntriesToBuild = 1
	assert.Empty(t, readyGroup(t, state))
	assert.Equal(t, 2, attempts())
	report(commitstatus.CommitStatusFailure)
	assert.Empty(t, readyGroup(t, state), "a failure of the first try says nothing about the second")
	unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: first.ID, State: pull_model.MergeQueueStateAwaitingChecks})

	run = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID})
	job = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{RunID: run.ID, RunAttemptID: run.LatestAttemptID})
	setStatus(result)
	report(commitstatus.CommitStatusFailure)
	readyGroup(t, state)
	assert.Equal(t, 2, attempts())
	assert.NotEmpty(t, assertRemoved(t, first.PullRequest, issues_model.MergeQueueRemovedChecksFailed).CommentMetaData.FailedCheck)
}

func setQueueCheckNow(t *testing.T, entry *QueueEntry, creator *user_model.User, status commitstatus.CommitStatusState) {
	t.Helper()
	require.NoError(t, git_model.NewCommitStatus(t.Context(), git_model.NewCommitStatusOptions{
		Repo: entry.PullRequest.BaseRepo, Creator: creator, SHA: git.MustIDFromString(entry.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "ci", State: status},
	}))
	var reported git_model.CommitStatus
	_, err := db.GetEngine(t.Context()).Where("sha = ?", entry.GroupHeadSHA).Desc("id").Get(&reported)
	require.NoError(t, err)
	reported.CreatedUnix = timeutil.TimeStampNow() // xorm doesn't see the mocked clock
	_, err = db.GetEngine(t.Context()).ID(reported.ID).NoAutoTime().Cols("created_unix").Update(&reported)
	require.NoError(t, err)
}

// with no runner free the jobs stay queued, so testing smaller batches would only wait again
func TestProcessQueueBatchWithoutRunner(t *testing.T) {
	clock := time.Now()
	defer timeutil.MockSet(clock)()
	state := queueBatch(t, 4, 1)
	rule := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: state.repo.ID, RuleName: state.branch})
	rule.StatusCheckContexts = []string{"ci"}
	_, err := db.GetEngine(t.Context()).ID(rule.ID).Cols("config").Update(rule)
	require.NoError(t, err)
	ctx, repo, rounds := t.Context(), state.repo, 0
	for {
		require.NoError(t, processQueue(ctx, repo.ID, state.branch))
		entries, err := GetQueue(ctx, repo, state.branch)
		require.NoError(t, err)
		if len(entries) == 0 {
			break
		}
		rounds++
		require.LessOrEqual(t, rounds, 20)
		for _, entry := range entries {
			if hasChecks(entry) && entry.ChecksStartedUnix == timeutil.TimeStampNow() {
				setQueueCheckNow(t, entry, user_model.NewActionsUser(), commitstatus.CommitStatusPending)
				require.NoError(t, git_model.NewCommitStatus(ctx, git_model.NewCommitStatusOptions{
					Repo: repo, Creator: entry.Enqueuer, SHA: git.MustIDFromString(entry.GroupHeadSHA),
					CommitStatus: &git_model.CommitStatus{Context: "optional", State: commitstatus.CommitStatusSuccess},
				}))
			}
		}
		clock = clock.Add(3 * time.Hour)
		timeutil.MockSet(clock)
	}
	assert.Equal(t, 1, rounds)
}

// TestProcessQueueBatch lands eight pull requests with one broken one at each position, a check fails when its commit contains the broken one
func TestProcessQueueBatch(t *testing.T) {
	defer test.MockVariableValue(&setting.Repository.PullRequest.DefaultDeleteBranchAfterMerge, false)()
	const size = 8
	for _, tt := range []struct{ broken, concurrency, rounds int }{{-1, 1, 1}, {4, 1, 6}, {7, 1, 6}, {4, 7, 3}, {7, 7, 3}} {
		broken := tt.broken
		t.Run(fmt.Sprintf("broken %d, %d at once", broken, tt.concurrency), func(t *testing.T) {
			clock := time.Now()
			defer timeutil.MockSet(clock)()
			state := queueBatch(t, size, tt.concurrency)
			ctx, repo := t.Context(), state.repo
			defer setPreReceiveHook(t, repo, "exit 0")()
			rounds := 0
			for {
				clock = clock.Add(time.Minute)
				timeutil.MockSet(clock)
				require.NoError(t, processQueue(ctx, repo.ID, state.branch))
				entries, err := GetQueue(ctx, repo, state.branch)
				require.NoError(t, err)
				if len(entries) == 0 {
					break
				}
				runs := 0
				for _, entry := range entries {
					if entry.State != pull_model.MergeQueueStateAwaitingChecks || !hasChecks(entry) || entry.ChecksStartedUnix != timeutil.TimeStampNow() {
						continue
					}
					runs++
					require.LessOrEqual(t, runs, tt.concurrency)
					status := commitstatus.CommitStatusSuccess
					if _, err := git.GetFullCommitID(ctx, repo, fmt.Sprintf("%s:batch/%d", entry.GroupHeadSHA, broken)); err == nil {
						status = commitstatus.CommitStatusFailure
					}
					setQueueCheckNow(t, entry, entry.Enqueuer, status)
				}
				if runs > 0 {
					rounds++
					require.LessOrEqual(t, rounds, tt.rounds)
				}
			}
			for i := range size {
				pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{HeadBranch: fmt.Sprintf("batch-%d", i), BaseBranch: state.branch})
				assert.Equal(t, i != broken, pr.HasMerged, "pull request %d", i)
			}
		})
	}
}

func TestMergeQueueBatchChanges(t *testing.T) {
	clock := time.Now().Add(time.Minute)
	defer timeutil.MockSet(clock)()
	state := queueWithPendingChecks(t)
	first, last := state.entries[0], state.entries[1]
	first.ChecksStartedUnix = 0
	first.State, last.State = pull_model.MergeQueueStateAwaitingChecks, pull_model.MergeQueueStateAwaitingChecks
	state.rule.EnableStatusCheck = true
	cfg := &state.rule.MergeQueue
	*cfg = git_model.DefaultMergeQueueConfig(repo_model.DefaultPullRequestsConfig())
	cfg.GroupingStrategy, cfg.MaxEntriesToBuild = git_model.MergeQueueGroupingBatch, 0
	setQueueCheckNow(t, last, last.Enqueuer, commitstatus.CommitStatusFailure)
	assert.Empty(t, readyGroup(t, state))
	assert.False(t, hasChecks(first), "a paused queue must not request a split")

	cfg.MaxEntriesToBuild = 1
	assert.Empty(t, readyGroup(t, state))
	assert.True(t, hasChecks(first))
	setQueueCheckNow(t, last, last.Enqueuer, commitstatus.CommitStatusSuccess)
	setQueueCheckNow(t, first, first.Enqueuer, commitstatus.CommitStatusSuccess)
	assert.Len(t, readyGroup(t, state), 1, "the old batch reported after it was split")
	state.entries = state.entries[1:]
	timeutil.MockSet(clock.Add(time.Second))
	assert.Empty(t, readyGroup(t, state), "the new request cannot inherit the old result")
	assert.Empty(t, readyGroup(t, state))
	setQueueCheckNow(t, last, last.Enqueuer, commitstatus.CommitStatusSuccess)
	assert.Len(t, readyGroup(t, state), 1)

	state = queueWithPendingChecks(t)
	first, last = state.entries[0], state.entries[1]
	first.ChecksStartedUnix = 0
	state.rule.EnableStatusCheck = true
	state.rule.MergeQueue = *cfg
	state.rule.MergeQueue.MaxEntriesToMerge = 1
	setQueueCheckNow(t, last, last.Enqueuer, commitstatus.CommitStatusSuccess)
	assert.Empty(t, readyGroup(t, state), "a smaller limit needs a check on the new batch head")
}

func TestMergeQueueRestart(t *testing.T) {
	ctx := t.Context()
	state := queueBatch(t, 2, 1)
	repo := state.repo
	require.NoError(t, processQueue(ctx, repo.ID, state.branch))
	entries, err := GetQueue(ctx, repo, state.branch)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	head := entries[1]
	require.NoError(t, db.Insert(ctx, &actions_model.ActionRun{
		RepoID: repo.ID, Index: 9001, CommitSHA: head.GroupHeadSHA, Ref: head.GroupRef, TriggerEvent: "push",
	}))
	require.NoError(t, git_model.NewCommitStatus(ctx, git_model.NewCommitStatusOptions{
		Repo: repo, Creator: user_model.NewActionsUser(), SHA: git.MustIDFromString(head.GroupHeadSHA),
		CommitStatus: &git_model.CommitStatus{Context: "ci / build (push)", State: commitstatus.CommitStatusSuccess},
	}))
	events := &mergeQueueEvents{branch: state.branch}
	notify_service.RegisterNotifier(events)
	defer func() { events.branch = "" }()
	require.NoError(t, processBranch(ctx, repo.ID, state.branch, true))
	assert.Equal(t, []string{head.GroupHeadSHA}, events.requested, "a push run cannot replace the lost merge_group event")

	setQueueCheck(t, head, commitstatus.CommitStatusSuccess)
	defer setPreReceiveHook(t, repo, "exit 0")()
	require.NoError(t, processBranch(ctx, repo.ID, state.branch, true))
	actual, err := git.GetBranchCommitID(ctx, repo, state.branch)
	require.NoError(t, err)
	assert.Equal(t, head.GroupHeadSHA, actual)
	assert.Len(t, events.requested, 1)
	for _, entry := range entries {
		assert.False(t, git.IsReferenceExist(ctx, repo, entry.GroupRef))
	}
}

func TestMergeQueueInterruptedRef(t *testing.T) {
	ctx := t.Context()
	const branch = "queue-interrupted-ref"
	rule, pr, _ := prepareQueuePulls(t, branch, 1)
	repo := rule.Repo
	require.NoError(t, git.CreateBranch(ctx, repo, branch, repo.DefaultBranch))
	defer func() { require.NoError(t, git.RemoveRef(ctx, repo, git.BranchPrefix+branch)) }()
	base, err := git.GetBranchCommitID(ctx, repo, branch)
	require.NoError(t, err)
	entry := enqueuePull(t, pr, false)
	entry.GroupRef = pull_model.MergeQueueGroupRef(branch, pr.Index, base)
	require.NoError(t, pull_model.UpdateMergeQueueEntry(ctx, entry))
	require.NoError(t, git.UpdateRef(ctx, repo, entry.GroupRef, entry.HeadSHA))
	defer func() { require.NoError(t, git.RemoveRef(ctx, repo, entry.GroupRef)) }()
	require.NoError(t, Clear(ctx, repo.MustOwner(ctx), repo, branch))
	assert.False(t, git.IsReferenceExist(ctx, repo, entry.GroupRef), "cleared after fetch but before saving the commit")

	replacement := enqueuePull(t, pr, false)
	require.NoError(t, removeEntry(ctx, repo, entry, pr, repo.MustOwner(ctx), issues_model.MergeQueueRemovedClosed, ""))
	unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: replacement.ID})
	require.NoError(t, git.UpdateRef(ctx, repo, entry.GroupRef, base))
	require.NoError(t, processQueue(ctx, repo.ID, branch))
	replacement = unittest.AssertExistsAndLoadBean(t, &pull_model.MergeQueueEntry{ID: replacement.ID})
	require.True(t, replacement.IsBuilt(), "a leftover ref, such as from before a database restore, doesn't keep the pull request out")
	assert.NotEqual(t, base, replacement.GroupHeadSHA)
}

func TestProcessQueueChangedPulls(t *testing.T) {
	state := queueBatch(t, 5, 1)
	ctx, repo := t.Context(), state.repo
	rule := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: state.branch})
	rule.RequiredApprovals = 1
	_, err := db.GetEngine(ctx).ID(rule.ID).Cols("config").Update(rule)
	require.NoError(t, err)
	entries, err := GetQueue(ctx, repo, state.branch)
	require.NoError(t, err)
	for _, entry := range entries {
		require.NoError(t, db.Insert(ctx, &issues_model.Review{
			IssueID: entry.PullRequest.IssueID, ReviewerID: repo.OwnerID, Type: issues_model.ReviewTypeApprove, Official: true, CommitID: entry.HeadSHA,
		}))
	}
	require.NoError(t, processQueue(ctx, repo.ID, state.branch))
	entries, err = GetQueue(ctx, repo, state.branch)
	require.NoError(t, err)
	require.Len(t, entries, 5)
	require.True(t, hasChecks(entries[4]))

	_, err = db.GetEngine(ctx).ID(entries[0].PullRequest.IssueID).Cols("name").Update(&issues_model.Issue{Title: "WIP: draft"})
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).ID(entries[4].PullRequest.IssueID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
	require.NoError(t, err)
	entries[2].PullRequest.BaseBranch = repo.DefaultBranch
	require.NoError(t, entries[2].PullRequest.UpdateCols(ctx, "base_branch"))
	require.NoError(t, git.UpdateRef(ctx, repo, entries[3].PullRequest.GetGitHeadRefName(), entries[0].HeadSHA))
	_, err = db.GetEngine(ctx).Where("issue_id = ?", entries[1].PullRequest.IssueID).Cols("dismissed").Update(&issues_model.Review{Dismissed: true})
	require.NoError(t, err)
	require.NoError(t, processQueue(ctx, repo.ID, state.branch))
	for _, entry := range entries {
		assert.False(t, git.IsReferenceExist(ctx, repo, entry.GroupRef), entry.GroupRef)
	}
	for i, reason := range []issues_model.MergeQueueRemovalReason{
		issues_model.MergeQueueRemovedNotMergeable, issues_model.MergeQueueRemovedNotMergeable, issues_model.MergeQueueRemovedBaseChanged,
		issues_model.MergeQueueRemovedHeadChanged, issues_model.MergeQueueRemovedClosed,
	} {
		assertRemoved(t, entries[i].PullRequest, reason)
	}
}

func TestMergeQueueLaterFailures(t *testing.T) {
	state := queueBatch(t, 4, 2)
	ctx, repo := t.Context(), state.repo
	rule := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: state.branch})
	rule.MergeQueue.GroupingStrategy, rule.MergeQueue.MaxEntriesToMerge = git_model.MergeQueueGroupingAllGreen, 2
	_, err := db.GetEngine(ctx).ID(rule.ID).Cols("config").Update(rule)
	require.NoError(t, err)
	run := func() []*QueueEntry {
		t.Helper()
		require.NoError(t, processQueue(ctx, repo.ID, state.branch))
		entries, err := GetQueue(ctx, repo, state.branch)
		require.NoError(t, err)
		return entries
	}
	entries := run()
	require.Len(t, entries, 4)
	setQueueCheck(t, entries[1], commitstatus.CommitStatusFailure)
	entries = run()
	assert.False(t, entries[2].IsBuilt(), "ALLGREEN cannot use a run built on a known failure")

	setQueueCheck(t, entries[1], commitstatus.CommitStatusSuccess)
	rule.MergeQueue.MaxEntriesToBuild = 3
	_, err = db.GetEngine(ctx).ID(rule.ID).Cols("config").Update(rule)
	require.NoError(t, err)
	entries = run()
	setQueueCheck(t, entries[0], commitstatus.CommitStatusSuccess)
	setQueueCheck(t, entries[2], commitstatus.CommitStatusFailure)
	setQueueCheck(t, entries[3], commitstatus.CommitStatusSuccess)
	rule.MergeQueue.GroupingStrategy = git_model.MergeQueueGroupingHeadGreen
	_, err = db.GetEngine(ctx).ID(rule.ID).Cols("config").Update(rule)
	require.NoError(t, err)
	defer setPreReceiveHook(t, repo, "exit 0")()
	entries = run()
	require.Len(t, entries, 2, "the next HEADGREEN group has not had its chance yet")
	assert.Empty(t, run())
	for i := range 4 {
		unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{HeadBranch: fmt.Sprintf("batch-%d", i), BaseBranch: state.branch, HasMerged: true})
	}
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/process"
	"gitea.dev/modules/queue"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/githubsync"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"

	"xorm.io/builder"
)

var branchQueue atomic.Pointer[queue.WorkerPoolQueue[pull_model.MergeQueueBranch]]

func Init() error {
	if ref := pull_model.MergeQueueRefPrefix() + "main"; !git.IsValidRefPattern(ref) {
		return fmt.Errorf("invalid [repository.pull-request] MERGE_QUEUE_BRANCH_PREFIX, %q is not a valid ref", ref)
	}
	notify_service.RegisterNotifier(&notifier{})
	worker := queue.CreateUniqueQueue(graceful.GetManager().ShutdownContext(), "merge_queue", handleBranches)
	if worker == nil {
		return errors.New("unable to create merge_queue queue")
	}
	branchQueue.Store(worker)
	go graceful.GetManager().RunWithCancel(worker)
	go graceful.GetManager().RunWithShutdownContext(recoverQueues)
	return nil
}

func CheckAllQueues(ctx context.Context) error {
	return scheduleQueues(ctx, builder.NewCond())
}

func scheduleQueues(ctx context.Context, cond builder.Cond) error {
	branches, err := pull_model.GetMergeQueueBranches(ctx, cond)
	if err != nil {
		return err
	}
	for _, branch := range branches {
		addToQueue(branch.RepoID, branch.Branch)
	}
	return nil
}

func addToQueue(repoID int64, branch string) {
	worker := branchQueue.Load()
	if worker == nil {
		return
	}
	if err := worker.Push(pull_model.MergeQueueBranch{RepoID: repoID, Branch: branch}); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Error("Unable to push merge queue of repo %d branch %s: %v", repoID, branch, err)
	}
}

func handleBranches(items ...pull_model.MergeQueueBranch) []pull_model.MergeQueueBranch {
	for _, item := range items {
		handleBranch(item)
	}
	return nil
}

func handleBranch(item pull_model.MergeQueueBranch) {
	ctx, _, finished := process.GetManager().AddContext(graceful.GetManager().HammerContext(), fmt.Sprintf("merge queue of repo %d branch %s", item.RepoID, item.Branch))
	defer finished()
	err := globallock.LockAndDo(ctx, pull_model.MergeQueueLockKey(item.RepoID, item.Branch), func(ctx context.Context) error {
		return processQueue(ctx, item.RepoID, item.Branch)
	})
	if err != nil {
		log.Error("Merge queue of repo %d branch %s: %v", item.RepoID, item.Branch, err)
	}
}

type queueState struct {
	repo       *repo_model.Repository
	gitRepo    *git.Repository
	rule       *git_model.ProtectedBranch
	branch     string
	entries    []*QueueEntry
	recovering bool
}

func processQueue(ctx context.Context, repoID int64, branch string) error {
	return processBranch(ctx, repoID, branch, false)
}

func processBranch(ctx context.Context, repoID int64, branch string, recovering bool) error {
	rows, err := pull_model.GetMergeQueueEntries(ctx, repoID, branch)
	if err != nil || len(rows) == 0 {
		return err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return err
	}
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repoID, branch)
	if err != nil {
		return err
	}
	gitRepo, err := git.OpenRepositoryFromContext(ctx, repo)
	if err != nil {
		return err
	}
	defer gitRepo.Close()
	entries, err := loadEntries(ctx, rows, repo)
	if err != nil {
		return err
	}
	if err := repo.LoadUnits(ctx); err != nil {
		return err
	}
	state := &queueState{repo: repo, gitRepo: gitRepo, rule: rule, branch: branch, entries: entries, recovering: recovering}
	if err := state.dropStaleEntries(ctx); err != nil || len(state.entries) == 0 {
		return err
	}
	base, err := gitRepo.GetBranchCommitID(ctx, branch)
	if git.IsErrNotExist(err) {
		return state.removeEntries(ctx, issues_model.MergeQueueRemovedBaseDeleted, state.entries...)
	} else if err != nil {
		return err
	}
	if merged, err := state.mergeReadyEntries(ctx, base); err != nil || merged {
		return err // the base push schedules the next queue pass
	}
	return state.buildEntries(ctx, base)
}

func (s *queueState) dropStaleEntries(ctx context.Context) error {
	mode, err := repo_model.GetGitHubSyncMode(ctx, s.repo.ID)
	if err != nil {
		return err
	}
	disabled := s.rule == nil || !s.rule.RequireMergeQueue || !s.repo.AllowsPulls(ctx) || mode.OwnsMerges()
	live := s.entries[:0]
	for _, entry := range s.entries {
		if err := entry.RestoreInterruptedMerge(ctx); err != nil {
			return err
		}
		pr := entry.PullRequest
		var reason issues_model.MergeQueueRemovalReason
		switch {
		case pr == nil:
			reason = issues_model.MergeQueueRemovedClosed
		case pr.HasMerged:
			reason = util.Iif(pr.MergedCommitID == entry.GroupHeadSHA, issues_model.MergeQueueRemovedMerged, issues_model.MergeQueueRemovedAlreadyMerged)
		case disabled:
			reason = issues_model.MergeQueueRemovedNotMergeable
		case pr.BaseBranch != s.branch:
			reason = issues_model.MergeQueueRemovedBaseChanged
		case pr.Issue.IsClosed:
			reason = issues_model.MergeQueueRemovedClosed
		case pr.IsWorkInProgress(ctx):
			reason = issues_model.MergeQueueRemovedNotMergeable
		default:
			if err := pr.LoadHeadRepo(ctx); err != nil {
				return err
			}
			reason = issues_model.MergeQueueRemovedHeadChanged
			if pr.HeadRepo == nil {
				break
			}
			head, err := s.gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
			if err != nil && !git.IsErrNotExist(err) {
				return err
			} else if err == nil && head == entry.HeadSHA {
				if entry.IsBuilt() && !issues_model.HasEnoughApprovals(ctx, s.rule, pr, entry.HeadSHA) {
					reason = issues_model.MergeQueueRemovedNotMergeable
					break
				}
				live = append(live, entry)
				continue
			}
		}
		if err := s.removeEntries(ctx, reason, entry); err != nil {
			return err
		}
	}
	s.entries = live
	return nil
}

func (s *queueState) validateChain(ctx context.Context, base string) ([]*QueueEntry, error) {
	batchStart := 0
	for i, entry := range s.entries {
		if s.batches() && i-batchStart >= s.rule.MergeQueue.MaxEntriesToMerge {
			return s.entries[:i], s.invalidateFrom(ctx, i)
		}
		if hasChecks(entry) {
			batchStart = i + 1
		}
		if entry.BaseSHA != base || (!hasChecks(entry) && !s.batches()) || entry.GroupRef != pull_model.MergeQueueGroupRef(s.branch, entry.PullRequest.Index, base) {
			return s.entries[:i], s.invalidateFrom(ctx, i)
		}
		base = entry.GroupHeadSHA
	}
	return s.entries, nil
}

func (s *queueState) readyGroup(ctx context.Context, base string) ([]*QueueEntry, error) {
	built, err := s.validateChain(ctx, base)
	if err != nil || len(built) == 0 {
		return nil, err
	}
	required, err := pull_service.EffectiveRequiredContexts(ctx, s.repo, s.rule)
	if err != nil {
		return nil, err
	}
	required = pull_service.MergeQueueRequiredContexts(required)
	checks, err := s.groupChecks(ctx, built, required)
	if err != nil {
		return nil, err
	}
	if s.recovering && checks != nil && s.rule.MergeQueue.MaxEntriesToBuild > 0 {
		if err := s.resumeChecks(ctx, built, checks); err != nil {
			return nil, err
		}
	}
	if s.batches() {
		return s.readyBatches(ctx, built, required, checks)
	}
	cfg := s.rule.MergeQueue
	headGreen := cfg.GroupingStrategy == git_model.MergeQueueGroupingHeadGreen
	var ready, failedAt int
	var undecided bool // a failure behind an entry without a result may be that entry's fault
	var failureReason issues_model.MergeQueueRemovalReason
	var failedStatuses []*git_model.CommitStatus
	for i, entry := range built {
		statuses := checks[entry.GroupHeadSHA]
		state := s.checkState(statuses, required)
		nextState := pull_model.MergeQueueStateAwaitingChecks
		var reason issues_model.MergeQueueRemovalReason
		canAdvance := util.Iif(headGreen, i < cfg.MaxEntriesToMerge, i == ready)
		switch {
		case state.IsSuccess():
			nextState = pull_model.MergeQueueStateMergeable
			if canAdvance {
				ready = i + 1
			}
		case state.IsFailure() || state.IsError():
			reason = issues_model.MergeQueueRemovedChecksFailed
		default:
			if expired, err := s.timedOut(ctx, entry); err != nil {
				return nil, err
			} else if expired {
				reason = issues_model.MergeQueueRemovedChecksTimeout
			}
		}
		if reason != "" {
			nextState = pull_model.MergeQueueStateUnmergeable
			if failureReason == "" && canAdvance && !undecided {
				failedAt, failureReason, failedStatuses = i, reason, statuses
			}
		} else {
			undecided = !state.IsSuccess()
			if headGreen && canAdvance {
				failureReason = "" // with HEADGREEN, a later passing entry covers an earlier failure
			}
		}
		if entry.State != nextState {
			entry.State = nextState
			if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
				return nil, err
			}
		}
	}
	group := built[:min(ready, cfg.MaxEntriesToMerge)]
	if failureReason == issues_model.MergeQueueRemovedChecksFailed {
		if waiting, err := s.secondTry(ctx, built[failedAt], failedStatuses); err != nil || waiting {
			return group, err
		}
	}
	if failureReason != "" {
		return group, s.dropEntry(ctx, failedAt, failureReason, "")
	}
	return group, nil
}

func (s *queueState) invalidateFrom(ctx context.Context, index int) error {
	for _, entry := range s.entries[index:] {
		if entry.GroupRef == "" {
			continue
		}
		if err := git.RemoveRef(ctx, s.repo, entry.GroupRef); err != nil {
			return err
		}
		notifyGroupDestroyed(ctx, s.repo, entry.Enqueuer, entry.MergeQueueEntry, "invalidated")
		entry.State = pull_model.MergeQueueStateQueued
		entry.BaseSHA, entry.GroupHeadSHA, entry.GroupRef, entry.ChecksStartedUnix = "", "", "", 0
		if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
			return err
		}
	}
	return nil
}

func (s *queueState) dropEntry(ctx context.Context, index int, reason issues_model.MergeQueueRemovalReason, failureMessage string) error {
	entry := s.entries[index]
	switch reason {
	case issues_model.MergeQueueRemovedChecksFailed:
		s.reportToGitHub(ctx, commitstatus.CommitStatusFailure, "Its checks failed in the merge queue", entry)
	case issues_model.MergeQueueRemovedChecksTimeout, issues_model.MergeQueueRemovedPushRejected:
		s.reportToGitHub(ctx, commitstatus.CommitStatusError, "The merge queue could not land it", entry)
	}
	if err := removeEntry(ctx, s.repo, entry.MergeQueueEntry, entry.PullRequest, entry.Enqueuer, reason, failureMessage); err != nil {
		return err
	}
	s.entries = slices.Delete(s.entries, index, index+1)
	if err := s.invalidateFrom(ctx, index); err != nil {
		return err
	}
	addToQueue(s.repo.ID, s.branch)
	return nil
}

// reportToGitHub shows on GitHub what became of pull requests that were tested together, when the repository is connected
func (s *queueState) reportToGitHub(ctx context.Context, state commitstatus.CommitStatusState, verdict string, entries ...*QueueEntry) {
	pulls := make([]githubsync.BatchPull, 0, len(entries))
	for _, entry := range entries {
		pulls = append(pulls, githubsync.BatchPull{PullRequest: entry.PullRequest, HeadSHA: entry.HeadSHA})
	}
	githubsync.PostResultLater(ctx, s.repo, pulls, state, verdict)
}

func (s *queueState) mergeReadyEntries(ctx context.Context, base string) (bool, error) {
	group, err := s.readyGroup(ctx, base)
	if err != nil || len(group) == 0 {
		return false, err
	}
	cfg := s.rule.MergeQueue
	cutoff := timeutil.TimeStampNow().AddDuration(-time.Duration(cfg.MinEntriesToMergeWaitMinutes) * time.Minute)
	canMerge := func(entries []*QueueEntry) bool {
		return s.batches() || len(entries) >= cfg.MinEntriesToMerge || slices.ContainsFunc(entries, func(entry *QueueEntry) bool { return entry.CreatedUnix <= cutoff })
	}
	if !canMerge(group) {
		return false, nil
	}
	for i, entry := range group {
		if blocked, err := entry.IsBlocked(ctx, s.gitRepo, s.rule); err != nil {
			return false, err
		} else if blocked {
			return false, s.dropEntry(ctx, i, issues_model.MergeQueueRemovedNotMergeable, "")
		}
	}
	err = pull_service.MergeQueuePullRequests(ctx, group)
	message, declined := pull_service.HookDeclinedMessage(err)
	// retry only the first green prefix, the next pass re-checks the rest
	if prefix := group[:1+slices.IndexFunc(group, func(entry *QueueEntry) bool { return entry.State == pull_model.MergeQueueStateMergeable })]; declined && len(prefix) < len(group) {
		if !canMerge(prefix) {
			return false, nil
		}
		group = prefix
		err = pull_service.MergeQueuePullRequests(ctx, group)
		message, declined = pull_service.HookDeclinedMessage(err)
	}
	if declined && s.batches() && len(group) > 1 {
		return false, s.splitBatch(ctx, group)
	}
	if declined {
		last := len(group) - 1
		log.Warn("Merge queue push of %-v declined by a hook: %s", group[last].PullRequest, message)
		return false, s.dropEntry(ctx, last, issues_model.MergeQueueRemovedPushRejected, message)
	} else if err != nil {
		return false, err
	}
	landed := slices.DeleteFunc(slices.Clone(group), func(entry *QueueEntry) bool { return !entry.PullRequest.HasMerged })
	s.reportToGitHub(ctx, commitstatus.CommitStatusSuccess, "Passed the merge queue", landed...)
	for _, entry := range group {
		if !entry.PullRequest.HasMerged {
			continue
		}
		if err := s.removeEntries(ctx, issues_model.MergeQueueRemovedMerged, entry); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (s *queueState) createCommit(ctx context.Context, entry *QueueEntry, base string) (issues_model.MergeQueueRemovalReason, error) {
	ref := pull_model.MergeQueueGroupRef(s.branch, entry.PullRequest.Index, base)
	if _, err := s.gitRepo.GetRefCommitID(ctx, ref); err == nil {
		return issues_model.MergeQueueRemovedConflict, nil
	} else if !git.IsErrNotExist(err) {
		return "", err
	}
	// record ownership before the fetch so an interrupted build can be cleaned up
	entry.GroupRef = ref
	if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
		return "", err
	}
	return entry.CreateMergeQueueCommit(ctx, s.gitRepo, s.rule, base)
}

func (s *queueState) buildEntries(ctx context.Context, base string) error {
	if s.batches() {
		return s.buildBatches(ctx, base)
	}
	building, scheduled := 0, false
	for _, entry := range s.entries {
		if !entry.IsBuilt() {
			if building >= s.rule.MergeQueue.MaxEntriesToBuild {
				break
			}
			reason, err := s.createCommit(ctx, entry, base)
			if err != nil {
				return err
			} else if reason != "" {
				if err := s.removeEntries(ctx, reason, entry); err != nil {
					return err
				}
				addToQueue(s.repo.ID, s.branch)
				continue
			}
			entry.State, entry.ChecksStartedUnix = pull_model.MergeQueueStateAwaitingChecks, timeutil.TimeStampNow()
			if err := pull_model.UpdateMergeQueueEntry(ctx, entry.MergeQueueEntry); err != nil {
				return err
			}
			notify_service.MergeGroupChanged(ctx, entry.Enqueuer, s.repo, entry.MergeQueueEntry, api.HookMergeGroupChecksRequested, "")
			scheduled = true
		}
		if entry.State == pull_model.MergeQueueStateUnmergeable && s.rule.MergeQueue.GroupingStrategy != git_model.MergeQueueGroupingHeadGreen {
			break
		}
		if entry.State == pull_model.MergeQueueStateAwaitingChecks { // passed entries free their build slot while waiting for the minimum group size
			building++
		}
		base = entry.GroupHeadSHA
	}
	if scheduled {
		addToQueue(s.repo.ID, s.branch)
	}
	return nil
}

func notifyGroupDestroyed(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, entry *pull_model.MergeQueueEntry, reason string) {
	if entry.ChecksStartedUnix != 0 {
		notify_service.MergeGroupChanged(ctx, doer, repo, entry, api.HookMergeGroupDestroyed, reason)
	}
}

func (s *queueState) removeEntries(ctx context.Context, reason issues_model.MergeQueueRemovalReason, entries ...*QueueEntry) error {
	for _, entry := range entries {
		if err := removeEntry(ctx, s.repo, entry.MergeQueueEntry, entry.PullRequest, entry.Enqueuer, reason, ""); err != nil {
			return err
		}
	}
	return nil
}

func removeEntry(ctx context.Context, repo *repo_model.Repository, entry *pull_model.MergeQueueEntry, pr *issues_model.PullRequest, doer *user_model.User, reason issues_model.MergeQueueRemovalReason, failureMessage string) error {
	deleted, err := db.WithTx2(ctx, func(ctx context.Context) (bool, error) {
		deleted, err := pull_model.DeleteMergeQueueEntry(ctx, entry.ID)
		if err != nil || !deleted {
			return false, err
		}
		if entry.GroupRef != "" {
			if err := git.RemoveRef(ctx, repo, entry.GroupRef); err != nil {
				return false, err
			}
		}
		if pr == nil || reason == issues_model.MergeQueueRemovedMerged || reason == issues_model.MergeQueueRemovedAlreadyMerged {
			return true, nil
		}
		if err := pr.LoadIssue(ctx); err != nil {
			return true, err
		}
		var check, checkURL string
		if reason == issues_model.MergeQueueRemovedChecksFailed {
			if check, checkURL, err = failedCheck(ctx, repo, entry); err != nil {
				return true, err
			}
		}
		_, err = issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
			Type:                issues_model.CommentTypePRRemovedFromMergeQueue,
			FailedCheck:         check,
			FailedCheckURL:      checkURL,
			Doer:                doer,
			Repo:                repo,
			Issue:               pr.Issue,
			Content:             string(reason),
			MergeFailureMessage: failureMessage,
		})
		return true, err
	})
	if err != nil || !deleted {
		return err
	}
	if entry.IsBuilt() {
		notifyGroupDestroyed(ctx, repo, doer, entry, util.Iif(reason == issues_model.MergeQueueRemovedMerged, "merged", "dequeued"))
	}
	if pr != nil {
		notify_service.PullRequestMergeQueueChanged(ctx, doer, pr, api.HookIssueDequeued, reason)
		if !pr.HasMerged && !pr.Issue.IsClosed {
			pull_service.RefreshDequeued(ctx, pr)
		}
	}
	if reason == issues_model.MergeQueueRemovedMerged {
		repo_service.DeleteBranchAfterMergeIfNeeded(ctx, doer, repo, pr, &entry.DeleteBranchAfterMerge)
	}
	return nil
}

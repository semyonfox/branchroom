// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
)

// status codes that are not blockers. A code that is a blocker keeps the blocker's name
const (
	StatusMerged = "merged"
	StatusQueued = "queued"
	StatusReady  = "ready"

	StatusLeftQueue = "left_queue" // the merge queue tried it and left it out, and nothing changed since

	StatusUnreadable = "unreadable" // the head commit is gone, so there is nothing to judge
)

// BlockerOrder puts what a person has to do before what clears on its own
var BlockerOrder = []ReadinessBlocker{
	BlockerClosed, BlockerGitHubPending, BlockerDraft, BlockerConflict, BlockerChecksFailing, BlockerChangesRequested, BlockerOutdated, BlockerProtectedFiles,
	BlockerDependencies, BlockerCodeOwners, BlockerPathReviews, BlockerApprovals, BlockerReviewRequests,
	BlockerChecksPending, BlockerChecking, BlockerGitHubMissing, BlockerGitHubNotReady, BlockerGitHubInCharge, BlockerPrivatePublish,
}

// StatusLine is the one answer to where a pull request stands. Every page, API and tool shows this and never words its own
type StatusLine struct {
	Code     string // a ReadinessBlocker, or one of the Status constants
	Blocking bool   // false when Code is worth saying but the merge can go ahead
	LogURL   string // the failing check's log, when the viewer may open it
	parts    []statusPart
}

type statusPart struct {
	key  string
	args []any // a []string is a list of names, joined in the reader's language
}

// Text renders the line for a reader. Pages pass their own locale, the API and agents get English
func (l *StatusLine) Text(locale translation.Locale) string {
	sentences := make([]string, 0, len(l.parts))
	for _, part := range l.parts {
		args := make([]any, len(part.args))
		for i, arg := range part.args {
			if names, ok := arg.([]string); ok {
				arg = shortNames(locale, names)
			}
			args[i] = arg
		}
		sentences = append(sentences, locale.TrString("repo.pulls.status."+part.key, args...))
	}
	return strings.Join(sentences, " ")
}

// English renders the line for the API and for agents
func (l *StatusLine) English() string {
	return l.Text(translation.NewLocale("en-US"))
}

func (l *StatusLine) say(key string, args ...any) {
	l.parts = append(l.parts, statusPart{key: key, args: args})
}

// shortNames keeps a build matrix from filling the line
func shortNames(locale translation.Locale, names []string) string {
	const limit = 3
	if len(names) <= limit {
		return strings.Join(names, ", ")
	}
	return locale.TrString("repo.pulls.status.more", strings.Join(names[:limit], ", "), len(names)-limit)
}

// GetStatusLine words a readiness result. The doer only decides whether the failing step and its log are included
func GetStatusLine(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, r *Readiness) (*StatusLine, error) {
	line := &StatusLine{Blocking: true}
	switch {
	case pr.HasMerged:
		line.Code = StatusMerged
		line.say("merged")
		return line, nil
	case pr.Issue.IsClosed:
		line.Code = string(BlockerClosed)
		line.say("closed")
		return line, nil
	case r.Queued:
		line.Code = StatusQueued
		line.say("queued")
		return line, nil
	}
	git_model.CommitStatusesApplyDoerPermission(ctx, doer, r.Statuses)

	code := firstBlocker(r.Blockers)
	if code == "" && r.LeftQueue != "" {
		if err := line.sayLeftQueue(ctx, doer, r); err != nil {
			return nil, err
		}
		if failing := failingChecks(r.Statuses); len(failing) > 0 {
			line.say("optional_failing", checkNames(failing))
		}
		if r.RunsToApprove {
			line.say("runs_need_approval")
		}
		return line, nil
	}
	if code == "" {
		line.Blocking = false
		code = openQuestion(r)
	}
	line.Code = string(code)
	failing := failingChecks(r.Statuses)
	switch code {
	case "":
		line.Code = StatusReady
		if r.Scheduled {
			line.say("scheduled")
		} else if r.After > 0 {
			line.say("ready_after", r.After)
		} else {
			line.say("ready")
		}
	case BlockerDraft:
		line.say("draft")
	case BlockerConflict:
		switch {
		case pr.Status == issues_model.PullRequestStatusAncestor:
			line.say("already_merged", pr.BaseBranch)
		case pr.Status == issues_model.PullRequestStatusUnrelated:
			line.say("unrelated", pr.BaseBranch)
		case pr.Status == issues_model.PullRequestStatusError:
			line.say("mergeability_failed", pr.BaseBranch)
		case len(pr.ConflictedFiles) > 0:
			line.say("conflict_files", pr.BaseBranch, pr.ConflictedFiles)
		default:
			line.say("conflict", pr.BaseBranch)
		}
	case BlockerChecksFailing:
		if deciding := failingChecks(r.Deciding); len(deciding) > 0 {
			failing = deciding
		}
		if err := line.sayFailing(ctx, failing); err != nil {
			return nil, err
		}
	case BlockerChangesRequested:
		line.say("changes_requested", r.ChangesRequestedBy)
	case BlockerOutdated:
		line.say("branch_outdated", pr.BaseBranch)
	case BlockerProtectedFiles, BlockerDependencies, BlockerCodeOwners, BlockerPathReviews, BlockerGitHubPending, BlockerGitHubMissing, BlockerGitHubNotReady, BlockerGitHubInCharge, BlockerPrivatePublish:
		line.say(string(code))
	case BlockerApprovals, BlockerReviewRequests:
		if len(r.WaitingFor) > 0 {
			line.say("review", r.WaitingFor)
		} else if r.MissingApprovals > 1 {
			line.say("approvals", r.MissingApprovals)
		} else {
			line.say("approval")
		}
	case BlockerChecksPending:
		pending := pendingChecks(r.Deciding)
		switch {
		case r.Scheduled:
			line.say("scheduled")
		case len(pending) > 0:
			line.say("checks_pending", pending)
		case len(r.MissingChecks) > 0:
			line.say("checks_missing", r.MissingChecks)
		default:
			line.say("checks_waiting")
		}
	case BlockerChecking:
		line.say("mergeability_checking", pr.BaseBranch)
	default:
		line.say("blocked")
	}

	switch {
	case !line.Blocking && line.Code != StatusReady && r.After > 0:
		line.say("merge_after", r.After)
	case !line.Blocking && line.Code != StatusReady:
		line.say("not_blocking")
	case code == BlockerGitHubNotReady && len(failing) > 0:
		line.say("also_failing", checkNames(failing)) // GitHub doesn't say which checks it waits for
	case code != BlockerChecksFailing && len(failing) > 0:
		line.say("optional_failing", checkNames(failing))
	}
	if r.RunsToApprove {
		line.say("runs_need_approval")
	}
	return line, nil
}

// LoadStatusLine is GetStatusLine for a page that has no readiness result yet
func LoadStatusLine(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) (*StatusLine, error) {
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, fmt.Errorf("LoadStatusLine: %w", err)
	}
	r := &Readiness{}
	if !pr.HasMerged && !pr.Issue.IsClosed {
		var err error
		if r, err = GetReadiness(ctx, pr); errors.Is(err, util.ErrNotExist) {
			line := &StatusLine{Code: StatusUnreadable, Blocking: true}
			line.say("unreadable")
			return line, nil
		} else if err != nil {
			return nil, fmt.Errorf("LoadStatusLine: %w", err)
		}
	}
	return GetStatusLine(ctx, doer, pr, r)
}

func firstBlocker(blockers []ReadinessBlocker) ReadinessBlocker {
	for _, b := range BlockerOrder {
		if slices.Contains(blockers, b) {
			return b
		}
	}
	if len(blockers) > 0 {
		return blockers[0]
	}
	return ""
}

// openQuestion finds what still deserves saying about a pull request that nothing stops from merging
func openQuestion(r *Readiness) ReadinessBlocker {
	switch {
	case len(failingChecks(r.Statuses)) > 0:
		return BlockerChecksFailing
	case r.ReviewDecision == issues_model.PullReviewChangesRequested:
		return BlockerChangesRequested
	case len(r.WaitingFor) > 0:
		return BlockerReviewRequests
	case len(pendingChecks(r.Deciding)) > 0:
		return BlockerChecksPending
	}
	return ""
}

func (l *StatusLine) sayFailing(ctx context.Context, failing []*git_model.CommitStatus) error {
	names := checkNames(failing)
	if len(names) == 0 {
		l.say("checks_failing_unnamed")
		return nil
	}
	for _, status := range failing {
		if status.TargetURL == "" {
			continue
		}
		l.LogURL = status.TargetURL
		number, step, err := failedStep(ctx, status)
		if err != nil {
			return err
		}
		if step != "" {
			l.say("step_failing", status.Context, number, step)
			if rest := slices.DeleteFunc(names, func(name string) bool { return name == status.Context }); len(rest) > 0 {
				l.say("also_failing", rest)
			}
			return nil
		}
		break
	}
	l.say(util.Iif(len(names) == 1, "check_failing", "checks_failing"), names)
	return nil
}

func (l *StatusLine) sayLeftQueue(ctx context.Context, doer *user_model.User, r *Readiness) error {
	l.Code, l.Blocking = StatusLeftQueue, false
	if check := r.LeftQueueCheck; check != nil {
		git_model.CommitStatusesApplyDoerPermission(ctx, doer, []*git_model.CommitStatus{check})
		if err := l.sayFailing(ctx, []*git_model.CommitStatus{check}); err != nil {
			return err
		}
	}
	l.say("left_queue." + string(r.LeftQueue))
	return nil
}

// failedStep finds the workflow step behind a failing Actions check. Its URL is already gone for a viewer who can't read Actions
func failedStep(ctx context.Context, status *git_model.CommitStatus) (int64, string, error) {
	_, jobID, ok := status.ParseGiteaActionsTargetURL(ctx)
	if !ok {
		return 0, "", nil
	}
	job, err := actions_model.GetRunJobByRepoAndID(ctx, status.RepoID, jobID)
	if errors.Is(err, util.ErrNotExist) {
		return 0, "", nil
	} else if err != nil {
		return 0, "", fmt.Errorf("failedStep: %w", err)
	}
	steps, err := actions_model.GetTaskStepsByTaskID(ctx, job.EffectiveTaskID())
	if err != nil {
		return 0, "", fmt.Errorf("failedStep: %w", err)
	}
	for _, step := range steps {
		if step.Status.IsFailure() && step.WorkflowStepIndex() >= 0 {
			return step.WorkflowStepIndex() + 1, step.Name, nil
		}
	}
	return 0, "", nil
}

func failingChecks(statuses []*git_model.CommitStatus) (failing []*git_model.CommitStatus) {
	for _, status := range statuses {
		if status.State.IsFailure() || status.State.IsError() || status.State.IsWarning() {
			failing = append(failing, status)
		}
	}
	return failing
}

func pendingChecks(statuses []*git_model.CommitStatus) (names []string) {
	for _, status := range statuses {
		if !status.State.IsSuccess() && !status.State.IsSkipped() {
			names = append(names, status.Context)
		}
	}
	return names
}

func checkNames(statuses []*git_model.CommitStatus) (names []string) {
	for _, status := range statuses {
		names = append(names, status.Context)
	}
	return names
}

// loadStatusFacts adds what the status line needs beyond the blockers, so the fingerprint covers all of it
func (r *Readiness) loadStatusFacts(ctx context.Context, pr *issues_model.PullRequest, pb *git_model.ProtectedBranch) (err error) {
	if pr.HasMerged || pr.Issue.IsClosed {
		return nil
	}
	r.Queued = pr.InMergeQueue(ctx)
	if r.Scheduled, _, err = pull_model.GetScheduledMergeByPullID(ctx, pr.ID); err != nil {
		return fmt.Errorf("loadStatusFacts: %w", err)
	}
	if r.RunsToApprove, err = actions_model.HasRunsToApprove(ctx, pr.BaseRepoID, r.HeadSHA); err != nil {
		return fmt.Errorf("loadStatusFacts: %w", err)
	}
	if pb != nil && slices.Contains(r.Blockers, BlockerApprovals) {
		r.MissingApprovals = pb.RequiredApprovals - issues_model.GetGrantedApprovalsCount(ctx, pb, pr, r.HeadSHA)
	}
	// a long-lived branch can be the head of another pull request too, that doesn't make this one wait
	if pb == nil && pr.BaseBranch != pr.BaseRepo.DefaultBranch {
		below, err := issues_model.GetUnmergedPullRequestsByHeadInfo(ctx, pr.BaseRepoID, pr.BaseBranch)
		if err != nil {
			return fmt.Errorf("loadStatusFacts: %w", err)
		}
		if i := slices.IndexFunc(below, func(other *issues_model.PullRequest) bool { return other.BaseRepoID == pr.BaseRepoID }); i >= 0 {
			r.After = below[i].Index
		}
	}
	if len(r.Blockers) == 0 && !r.Queued && pb != nil && pb.RequireMergeQueue {
		if err := r.loadLeftQueue(ctx, pr); err != nil {
			return fmt.Errorf("loadStatusFacts: %w", err)
		}
	}
	requests, err := issues_model.FindOpenReviewRequests(ctx, pr.IssueID)
	if err != nil {
		return fmt.Errorf("loadStatusFacts: %w", err)
	}
	if r.WaitingFor, err = reviewerNames(ctx, requests); err != nil {
		return fmt.Errorf("loadStatusFacts: %w", err)
	}
	if r.ReviewDecision != issues_model.PullReviewChangesRequested {
		return nil
	}
	latest, err := issues_model.FindReviews(ctx, issues_model.FindReviewOptions{
		IssueID: pr.IssueID, Types: []issues_model.ReviewType{issues_model.ReviewTypeReject}, OfficialOnly: true,
	})
	if err != nil {
		return fmt.Errorf("loadStatusFacts: %w", err)
	}
	latest = slices.DeleteFunc(latest, func(review *issues_model.Review) bool { return review.Dismissed })
	if r.ChangesRequestedBy, err = reviewerNames(ctx, latest); err != nil {
		return fmt.Errorf("loadStatusFacts: %w", err)
	}
	return nil
}

// loadLeftQueue skips the reasons that say nothing about the change itself, and the ones that are blockers by now
func (r *Readiness) loadLeftQueue(ctx context.Context, pr *issues_model.PullRequest) error {
	removal, err := issues_model.GetMergeQueueRemoval(ctx, pr.IssueID)
	if err != nil || removal == nil {
		return err
	}
	switch reason := issues_model.MergeQueueRemovalReason(removal.Content); reason {
	case issues_model.MergeQueueRemovedChecksFailed, issues_model.MergeQueueRemovedChecksTimeout, issues_model.MergeQueueRemovedConflict, issues_model.MergeQueueRemovedPushRejected:
		r.LeftQueue = reason
	}
	if meta := removal.CommentMetaData; r.LeftQueue != "" && meta != nil && meta.FailedCheck != "" {
		r.LeftQueueCheck = &git_model.CommitStatus{RepoID: pr.BaseRepoID, Repo: pr.BaseRepo, Context: meta.FailedCheck, TargetURL: meta.FailedCheckURL}
	}
	return nil
}

func reviewerNames(ctx context.Context, reviews issues_model.ReviewList) ([]string, error) {
	if len(reviews) == 0 {
		return nil, nil
	}
	if err := reviews.LoadReviewers(ctx); err != nil {
		return nil, err
	}
	if err := reviews.LoadReviewersTeams(ctx); err != nil {
		return nil, err
	}
	var names []string
	seen := container.Set[string]{}
	for _, review := range reviews {
		name := review.OriginalAuthor
		switch {
		case review.ReviewerTeam != nil:
			name = review.ReviewerTeam.Name
		case name == "" && review.Reviewer != nil:
			name = review.Reviewer.GetDisplayName()
		case name == "":
			name = user_model.NewGhostUser().GetDisplayName()
		}
		if name != "" && seen.Add(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

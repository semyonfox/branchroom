// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	issue_service "gitea.dev/services/issue"
)

type ReadinessBlocker string

const (
	BlockerClosed           ReadinessBlocker = "closed"
	BlockerDraft            ReadinessBlocker = "draft"
	BlockerChecking         ReadinessBlocker = "mergeability_checking"
	BlockerConflict         ReadinessBlocker = "conflict"
	BlockerChecksFailing    ReadinessBlocker = "checks_failing"
	BlockerChecksPending    ReadinessBlocker = "checks_pending"
	BlockerChangesRequested ReadinessBlocker = "changes_requested"
	BlockerApprovals        ReadinessBlocker = "approvals_missing"
	BlockerReviewRequests   ReadinessBlocker = "review_requests_pending"
	BlockerCodeOwners       ReadinessBlocker = "code_owner_reviews_missing"
	BlockerOutdated         ReadinessBlocker = "branch_outdated"
	BlockerPathReviews      ReadinessBlocker = "path_reviews_missing"
	BlockerProtectedFiles   ReadinessBlocker = "protected_files_changed"
	BlockerDependencies     ReadinessBlocker = "dependencies_open"
)

type Readiness struct {
	HeadSHA        string
	Draft          bool
	Mergeable      bool
	ReviewDecision issues_model.PullReviewFilter // empty when no review is required or given
	ChecksState    commitstatus.CommitStatusState
	RequiredChecks []string
	Statuses       []*git_model.CommitStatus
	Deciding       []*git_model.CommitStatus // the Statuses behind ChecksState, optional checks are left out once any is required
	MissingChecks  []string                  // required checks nothing has reported on for this head
	Blockers       []ReadinessBlocker

	Queued             bool     // in a merge queue
	Scheduled          bool     // merges by itself once nothing blocks it
	WaitingFor         []string // people and teams asked for a review who haven't answered
	ChangesRequestedBy []string
	MissingApprovals   int64
	RunsToApprove      bool  // workflow runs wait for a maintainer to allow them
	After              int64 // the open pull request whose branch this one targets
	LeftQueue          issues_model.MergeQueueRemovalReason
	LeftQueueCheck     *git_model.CommitStatus // the check that failed in the merge queue

	Fingerprint string
}

// GetReadiness evaluates every merge condition independently, so it lists all blockers rather than the first.
// It ignores who is asking: merge permission and force merge belong to the merge request itself
func GetReadiness(ctx context.Context, pr *issues_model.PullRequest) (*Readiness, error) {
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return nil, err
	}

	r := &Readiness{
		Draft:     pr.IsWorkInProgress(ctx),
		Mergeable: pr.IsStatusMergeable() || pr.IsEmpty(),
	}
	gitRepo, err := git.OpenRepositoryFromContext(ctx, pr.BaseRepo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	headSHA, err := gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
	if err != nil {
		return nil, fmt.Errorf("GetRefCommitID: %w", err)
	}
	r.HeadSHA = headSHA

	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, pr.BaseRepoID, pr.BaseBranch)
	if err != nil {
		return nil, err
	}
	if r.Statuses, err = GetLatestPullCommitStatuses(ctx, pr.BaseRepoID, headSHA); err != nil {
		return nil, err
	}
	for _, status := range r.Statuses {
		status.Repo = pr.BaseRepo // else every permission check on them loads it again
	}
	if r.RequiredChecks, err = EffectiveRequiredContexts(ctx, pr.BaseRepo, pb); err != nil {
		return nil, err
	}
	if len(r.Statuses) > 0 || len(r.RequiredChecks) > 0 {
		r.ChecksState = MergeRequiredContextsCommitStatus(r.Statuses, r.RequiredChecks)
		r.Deciding, r.MissingChecks = matchRequiredContexts(r.Statuses, r.RequiredChecks)
	}
	block := func(cond bool, b ReadinessBlocker) {
		if cond {
			r.Blockers = append(r.Blockers, b)
		}
	}
	block(pr.HasMerged || pr.Issue.IsClosed, BlockerClosed)
	block(r.Draft, BlockerDraft)
	unprocessedPush := false
	if pb != nil && !pr.HasMerged && !pr.Issue.IsClosed {
		_, err := resolveApprovalHead(ctx, pb, pr)
		if unprocessedPush = errors.Is(err, ErrNotReadyToMerge); err != nil && !unprocessedPush {
			return nil, err
		}
	}
	block(pr.IsChecking() || unprocessedPush, BlockerChecking)
	block(!r.Mergeable && !pr.IsChecking(), BlockerConflict)
	if pb != nil {
		pathReviews, err := HasRequiredPathReviews(ctx, pb, pr, headSHA)
		if err != nil {
			return nil, err
		}
		block(!pathReviews, BlockerPathReviews)
		checksGate := pb.EnableStatusCheck || len(r.RequiredChecks) > 0
		block(checksGate && r.ChecksState.IsFailure(), BlockerChecksFailing)
		block(checksGate && !r.ChecksState.IsSuccess() && !r.ChecksState.IsFailure(), BlockerChecksPending)
		block(issues_model.MergeBlockedByRejectedReview(ctx, pb, pr), BlockerChangesRequested)
		block(!issues_model.HasEnoughApprovals(ctx, pb, pr, headSHA), BlockerApprovals)
		block(issues_model.MergeBlockedByOfficialReviewRequests(ctx, pb, pr), BlockerReviewRequests)
		block(!issue_service.HasAllRequiredCodeownerReviews(ctx, pb, pr, headSHA), BlockerCodeOwners)
		block(issues_model.MergeBlockedByOutdatedBranch(pb, pr), BlockerOutdated)
		block(pb.MergeBlockedByProtectedFiles(pr.ChangedProtectedFiles), BlockerProtectedFiles)
	}
	if r.ReviewDecision, err = reviewDecision(ctx, pr, r.Blockers); err != nil {
		return nil, err
	}
	noDeps, err := issues_model.IssueNoDependenciesLeft(ctx, pr.Issue)
	if err != nil {
		return nil, err
	}
	block(!noDeps, BlockerDependencies)
	if err := r.addGitHubState(ctx, pr); err != nil {
		return nil, err
	}
	if err := r.addPrivateArea(ctx, pr); err != nil {
		return nil, err
	}
	if err := r.loadStatusFacts(ctx, pr, pb); err != nil {
		return nil, err
	}

	r.Fingerprint = readinessFingerprint(pr, r)
	return r, nil
}

// a review can count towards branch approval without covering every protected path
func reviewDecision(ctx context.Context, pr *issues_model.PullRequest, blockers []ReadinessBlocker) (issues_model.PullReviewFilter, error) {
	counts, err := pr.GetApprovalCounts(ctx)
	if err != nil {
		return "", err
	}
	var approvals, rejections, requests int64
	for _, c := range counts {
		switch c.Type {
		case issues_model.ReviewTypeApprove:
			approvals = c.Count
		case issues_model.ReviewTypeReject:
			rejections = c.Count
		case issues_model.ReviewTypeRequest:
			requests = c.Count
		}
	}
	if rejections > 0 {
		return issues_model.PullReviewChangesRequested, nil
	}
	for _, blocker := range blockers {
		switch blocker {
		case BlockerApprovals, BlockerReviewRequests, BlockerCodeOwners, BlockerPathReviews:
			return issues_model.PullReviewRequired, nil
		}
	}
	switch {
	case approvals > 0:
		return issues_model.PullReviewApproved, nil
	case requests > 0:
		return issues_model.PullReviewRequired, nil
	}
	return "", nil
}

// readinessFingerprint changes whenever the head, target branch, a status, a review or the conversation does,
// so a watcher can compare it instead of rereading everything
func readinessFingerprint(pr *issues_model.PullRequest, r *Readiness) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%q|%d|%d|%t|%s|%s|%v\n", r.HeadSHA, pr.BaseBranch, pr.Status, pr.Issue.UpdatedUnix, pr.HasMerged, r.ChecksState, r.ReviewDecision, r.Blockers)
	_, _ = fmt.Fprintf(h, "%t|%t|%q|%q|%q|%t|%d|%d|%s\n", r.Queued, r.Scheduled, r.WaitingFor, r.ChangesRequestedBy, pr.ConflictedFiles, r.RunsToApprove, r.After, r.MissingApprovals, r.LeftQueue)
	for _, s := range r.Statuses {
		_, _ = fmt.Fprintf(h, "%d:%s=%s@%d\n", s.Index, s.Context, s.State, s.UpdatedUnix)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

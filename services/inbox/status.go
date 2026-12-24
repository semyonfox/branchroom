// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"errors"
	"slices"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/translation"
	"gitea.dev/modules/util"
	pull_service "gitea.dev/services/pull"
)

// pullStatus is what an open pull request of the doer's waits for, and whether the next step is theirs
type pullStatus struct {
	Reason string
	Action api.InboxAction
	Yours  bool
}

// yourBlockers says for every blocker whether the author clears it, the others are cleared by someone else or by themselves
var yourBlockers = map[pull_service.ReadinessBlocker]bool{
	pull_service.BlockerDraft:            true,
	pull_service.BlockerConflict:         true,
	pull_service.BlockerChecksFailing:    true,
	pull_service.BlockerChangesRequested: true,
	pull_service.BlockerOutdated:         true,
	pull_service.BlockerProtectedFiles:   true,
	pull_service.BlockerGitHubNotReady:   true,
	pull_service.BlockerGitHubInCharge:   true,
	pull_service.BlockerPrivatePublish:   true,

	pull_service.BlockerClosed:         false,
	pull_service.BlockerApprovals:      false,
	pull_service.BlockerReviewRequests: false,
	pull_service.BlockerCodeOwners:     false,
	pull_service.BlockerPathReviews:    false,
	pull_service.BlockerChecksPending:  false,
	pull_service.BlockerChecking:       false,
	pull_service.BlockerDependencies:   false,
	pull_service.BlockerGitHubPending:  false,
	pull_service.BlockerGitHubMissing:  false,
}

func getReadiness(ctx context.Context, issue *issues_model.Issue) (*pull_service.Readiness, error) {
	r, err := pull_service.GetReadiness(ctx, issue.PullRequest)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil //nolint:nilnil // a pull request whose head ref is gone has no readiness, and must not take the inbox down
	}
	return r, err
}

// getHeadSHA is empty for a pull request whose head ref is gone
func getHeadSHA(ctx context.Context, issue *issues_model.Issue) (string, error) {
	gitRepo, err := git.OpenRepositoryFromContext(ctx, issue.Repo)
	if err != nil {
		return "", err
	}
	defer gitRepo.Close()
	head, err := gitRepo.GetRefCommitID(ctx, issue.PullRequest.GetGitHeadRefName())
	if errors.Is(err, util.ErrNotExist) {
		return "", nil
	}
	return head, err
}

// getPullStatus is the only place the inbox turns readiness into words
func getPullStatus(ctx context.Context, locale translation.Locale, doer *user_model.User, permission access_model.Permission, issue *issues_model.Issue, r *pull_service.Readiness, url string) (status pullStatus, err error) {
	status.Action = api.InboxAction{Label: locale.TrString("inbox.action.read"), URL: url}
	if r == nil {
		status.Reason = locale.TrString("repo.pulls.status." + pull_service.StatusUnreadable)
		return status, nil
	}
	line, err := pull_service.GetStatusLine(ctx, doer, issue.PullRequest, r)
	if err != nil {
		return status, err
	}
	status.Reason = line.Text(locale)
	if line.LogURL != "" {
		status.Action = api.InboxAction{Label: locale.TrString("inbox.action.open_log"), URL: line.LogURL}
	}
	switch {
	case holdsUp(r):
		status.Yours = r.LeftQueue != "" || r.ChecksState.IsFailure() || r.ReviewDecision == issues_model.PullReviewChangesRequested ||
			slices.ContainsFunc(r.Blockers, func(b pull_service.ReadinessBlocker) bool {
				return yourBlockers[b] && (b != pull_service.BlockerPrivatePublish || len(r.Blockers) == 1) // publishing comes last
			})
	case line.Code == pull_service.StatusReady && !r.Scheduled:
		if status.Yours, err = pull_service.IsUserAllowedToMerge(ctx, issue.PullRequest, permission, doer); err != nil {
			return status, err
		}
		if !status.Yours {
			status.Reason = locale.TrString("inbox.queue_why_ready_other")
		}
	}
	return status, nil
}

func holdsUp(r *pull_service.Readiness) bool {
	return !r.Queued && (len(r.Blockers) > 0 || r.LeftQueue != "" || r.ChecksState.IsFailure() || r.ReviewDecision == issues_model.PullReviewChangesRequested)
}

// blockedReason says what holds up the doer's own pull request, or nothing when it is only waiting for others
func blockedReason(ctx context.Context, locale translation.Locale, doer *user_model.User, pr *issues_model.PullRequest, r *pull_service.Readiness, url string) (string, api.InboxAction, error) {
	action := api.InboxAction{Label: locale.TrString("inbox.action.read"), URL: url}
	if !holdsUp(r) {
		return "", action, nil
	}
	line, err := pull_service.GetStatusLine(ctx, doer, pr, r)
	if err != nil {
		return "", action, err
	}
	if line.LogURL != "" {
		action = api.InboxAction{Label: locale.TrString("inbox.action.open_log"), URL: line.LogURL}
	}
	return line.Text(locale), action, nil
}

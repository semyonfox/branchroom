// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	webhook_module "gitea.dev/modules/webhook"
)

const (
	GithubEventPullRequest              = "pull_request"
	GithubEventPullRequestTarget        = "pull_request_target"
	GithubEventPullRequestReviewComment = "pull_request_review_comment"
	GithubEventPullRequestReview        = "pull_request_review"
	GithubEventRegistryPackage          = "registry_package"
	GithubEventCreate                   = "create"
	GithubEventDelete                   = "delete"
	GithubEventFork                     = "fork"
	GithubEventPush                     = "push"
	GithubEventIssues                   = "issues"
	GithubEventIssueComment             = "issue_comment"
	GithubEventRelease                  = "release"
	GithubEventPullRequestComment       = "pull_request_comment"
	GithubEventGollum                   = "gollum"
	GithubEventSchedule                 = "schedule"
)

// IsDefaultBranchWorkflow returns true if the event only triggers workflows on the default branch
func IsDefaultBranchWorkflow(triggedEvent webhook_module.HookEventType) bool {
	switch triggedEvent {
	case webhook_module.HookEventDelete:
		// GitHub "delete" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#delete
		return true
	case webhook_module.HookEventFork:
		// GitHub "fork" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#fork
		return true
	case webhook_module.HookEventIssueComment:
		// GitHub "issue_comment" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#issue_comment
		return true
	case webhook_module.HookEventPullRequestComment:
		// GitHub "pull_request_comment" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#pull_request_comment-use-issue_comment
		return true
	case webhook_module.HookEventWiki:
		// GitHub "gollum" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#gollum
		return true
	case webhook_module.HookEventSchedule:
		// GitHub "schedule" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#schedule
		return true
	case webhook_module.HookEventIssues,
		webhook_module.HookEventIssueAssign,
		webhook_module.HookEventIssueLabel,
		webhook_module.HookEventIssueMilestone:
		// Github "issues" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#issues
		return true
	case webhook_module.HookEventWorkflowRun:
		// GitHub "workflow_run" event
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#workflow_run
		return true
	}

	return false
}

// canGithubEventMatch check if the input Github event can match any Gitea event.
func canGithubEventMatch(eventName string, triggedEvent webhook_module.HookEventType) bool {
	switch eventName {
	case GithubEventRegistryPackage:
		return triggedEvent == webhook_module.HookEventPackage

	// See https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#gollum
	case GithubEventGollum:
		return triggedEvent == webhook_module.HookEventWiki

	case GithubEventIssues:
		switch triggedEvent {
		case webhook_module.HookEventIssues,
			webhook_module.HookEventIssueAssign,
			webhook_module.HookEventIssueLabel,
			webhook_module.HookEventIssueMilestone:
			return true

		default:
			return false
		}

	case GithubEventPullRequest, GithubEventPullRequestTarget:
		switch triggedEvent {
		case webhook_module.HookEventPullRequest,
			webhook_module.HookEventPullRequestSync,
			webhook_module.HookEventPullRequestAssign,
			webhook_module.HookEventPullRequestLabel,
			webhook_module.HookEventPullRequestReviewRequest,
			webhook_module.HookEventPullRequestMilestone:
			return true

		default:
			return false
		}

	case GithubEventPullRequestReview:
		switch triggedEvent {
		case webhook_module.HookEventPullRequestReviewApproved,
			webhook_module.HookEventPullRequestReviewComment,
			webhook_module.HookEventPullRequestReviewRejected:
			return true

		default:
			return false
		}

	case GithubEventSchedule:
		return triggedEvent == webhook_module.HookEventSchedule

	case GithubEventIssueComment:
		// https://docs.github.com/en/actions/using-workflows/events-that-trigger-workflows#pull_request_comment-use-issue_comment
		return triggedEvent == webhook_module.HookEventIssueComment ||
			triggedEvent == webhook_module.HookEventPullRequestComment

	default:
		return eventName == string(triggedEvent)
	}
}

// detectedHookEvents are the events detectWorkflowMatch matches workflows against
var detectedHookEvents = []webhook_module.HookEventType{
	webhook_module.HookEventCreate, webhook_module.HookEventDelete, webhook_module.HookEventFork, webhook_module.HookEventWiki,
	webhook_module.HookEventSchedule, webhook_module.HookEventPush, webhook_module.HookEventIssues, webhook_module.HookEventIssueAssign,
	webhook_module.HookEventIssueLabel, webhook_module.HookEventIssueMilestone, webhook_module.HookEventIssueComment,
	webhook_module.HookEventPullRequestComment, webhook_module.HookEventPullRequest, webhook_module.HookEventPullRequestSync,
	webhook_module.HookEventPullRequestAssign, webhook_module.HookEventPullRequestLabel, webhook_module.HookEventPullRequestReviewRequest,
	webhook_module.HookEventPullRequestMilestone, webhook_module.HookEventPullRequestReviewApproved,
	webhook_module.HookEventPullRequestReviewRejected, webhook_module.HookEventPullRequestReviewComment, webhook_module.HookEventRelease,
	webhook_module.HookEventPackage, webhook_module.HookEventWorkflowRun, webhook_module.HookEventMergeGroup,
}

// CanTrigger reports whether a workflow's `on:` event can start a run
func CanTrigger(event string) bool {
	if event == string(webhook_module.HookEventWorkflowDispatch) || event == "workflow_call" {
		return true
	}
	for _, hookEvent := range detectedHookEvents {
		if canGithubEventMatch(event, hookEvent) {
			return true
		}
	}
	return false
}

// UnsupportedActivityTypes are the `types:` of an event that never fire, as listed by the event's matcher in workflows.go
var UnsupportedActivityTypes = map[string][]string{
	GithubEventIssues:                   {"deleted", "transferred", "pinned", "unpinned", "locked", "unlocked"},
	GithubEventPullRequest:              {"converted_to_draft", "ready_for_review", "locked", "unlocked", "auto_merge_enabled", "auto_merge_disabled"},
	GithubEventPullRequestTarget:        {"converted_to_draft", "ready_for_review", "locked", "unlocked", "auto_merge_enabled", "auto_merge_disabled"},
	GithubEventPullRequestReview:        {"dismissed"},
	GithubEventPullRequestReviewComment: {"deleted"},
	GithubEventRelease:                  {"created", "prereleased", "unpublished"},
	GithubEventRegistryPackage:          {"updated"},
}

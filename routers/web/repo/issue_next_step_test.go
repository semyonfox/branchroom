// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"strings"
	"testing"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/container"
	pull_service "gitea.dev/services/pull"
)

func TestIssueNextStep(t *testing.T) {
	pull := func(code string, in conversationNextInput) conversationNextInput {
		in.Pull, in.Status = true, &pull_service.StatusLine{Code: code}
		return in
	}
	for _, tt := range []struct {
		name               string
		in                 conversationNextInput
		key, tone, actionK string
	}{
		{"merged wins", pull(pull_service.StatusMerged, conversationNextInput{Requested: true}), "", "quiet", ""},
		{"closed issue", conversationNextInput{Closed: true, Writer: true}, "closed", "quiet", ""},
		{"author failing", pull("checks_failing", conversationNextInput{Author: true}), "", "yours", "failing_log"},
		{"others failing", pull("checks_failing", conversationNextInput{}), "", "waiting", "failing_log"},
		{"requested reviewer", pull("checks_failing", conversationNextInput{Requested: true}), "", "yours", "review"},
		{"author changes", pull("changes_requested", conversationNextInput{Author: true}), "", "yours", "answer"},
		{"waiting author", pull("changes_requested", conversationNextInput{CanMerge: true}), "", "waiting", ""},
		{"conflict", pull("conflict", conversationNextInput{CanMerge: true, Conflicted: true}), "", "waiting", "how_to_fix"},
		{"reviews", pull("review_requests_pending", conversationNextInput{Writer: true}), "", "waiting", "review"},
		{"unknown blocker", pull("something_new", conversationNextInput{CanMerge: true}), "", "waiting", "merge_requirements"},
		{"ready writer", pull(pull_service.StatusReady, conversationNextInput{CanMerge: true}), "", "ready", "merge"},
		{"ready reader", pull(pull_service.StatusReady, conversationNextInput{}), "", "ready", ""},
		{"assignee", conversationNextInput{Assignee: "niamh", Writer: true}, "assignee", "waiting", ""},
		{"own issue", conversationNextInput{Assignee: "niamh", Assigned: true}, "assignee_you", "yours", ""},
		{"triage", conversationNextInput{Writer: true}, "triage", "yours", "edit_details"},
		{"linked PR", conversationNextInput{LinkedIndex: 12, Assignee: "niamh"}, "linked_open", "waiting", "view_linked"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := issueNextStep(tt.in)
			if strings.TrimPrefix(got.Key, "repo.conversation.") != tt.key || got.Tone != tt.tone || strings.TrimPrefix(got.Action, "repo.conversation.") != tt.actionK {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestNextStepReviews(t *testing.T) {
	approval := &issues_model.Review{ID: 1, ReviewerID: 1, Type: issues_model.ReviewTypeApprove}
	rejection := &issues_model.Review{ID: 2, ReviewerID: 2, Type: issues_model.ReviewTypeReject}
	comment := &issues_model.Review{ID: 3, ReviewerID: 2, Type: issues_model.ReviewTypeComment}
	commentOnly := &issues_model.Review{ID: 4, ReviewerID: 3, Type: issues_model.ReviewTypeComment}
	pending := &issues_model.Review{ID: 5, ReviewerID: 4, Type: issues_model.ReviewTypePending}
	reviews := issues_model.ReviewList{approval, rejection, comment, commentOnly, pending}
	count, latest := conversationReviews(reviews, nil)
	if count != 4 || len(latest) != 3 || latest[0] != approval || latest[1] != rejection || latest[2] != commentOnly {
		t.Fatalf("count = %d, latest = %+v", count, latest)
	}
	approvalAfterComment := &issues_model.Review{ID: 6, ReviewerID: 2, Type: issues_model.ReviewTypeApprove}
	reviews = append(reviews, approvalAfterComment)
	count, latest = conversationReviews(reviews, nil)
	if count != 5 || latest[len(latest)-1] != approvalAfterComment {
		t.Fatalf("new decision did not replace rejection: %+v", latest)
	}
	approvalAfterComment.Dismissed = true
	_, latest = conversationReviews(reviews, nil)
	if latest[len(latest)-1] != approvalAfterComment {
		t.Fatal("dismissal must not revive the previous rejection")
	}
	request := &issues_model.Review{ID: 7, ReviewerID: 2, Type: issues_model.ReviewTypeRequest}
	count, latest = conversationReviews(append(reviews, request), nil)
	if count != 5 || latest[len(latest)-1] != request {
		t.Fatalf("review request is not a submitted review: count = %d, latest = %+v", count, latest)
	}
	agentApproval := &issues_model.Review{ID: 8, ReviewerID: 1, Type: issues_model.ReviewTypeApprove}
	ownRejection := &issues_model.Review{ID: 9, ReviewerID: 5, Type: issues_model.ReviewTypeReject}
	agentApprovalAfter := &issues_model.Review{ID: 10, ReviewerID: 5, Type: issues_model.ReviewTypeApprove}
	_, latest = conversationReviews(issues_model.ReviewList{ownRejection, agentApprovalAfter, agentApproval}, container.SetOf[int64](8, 10))
	if latest[0] != agentApproval || latest[1] != ownRejection {
		t.Fatalf("an agent review replaced the person's own decision: %+v", latest)
	}
	ownRejection.Dismissed = true
	_, latest = conversationReviews(issues_model.ReviewList{ownRejection, agentApprovalAfter}, container.SetOf[int64](10))
	if latest[0] != agentApprovalAfter {
		t.Fatal("a dismissed decision no longer stands, so the agent review shows like it does on the home card")
	}
}

func TestNextStepUnresolvedConversations(t *testing.T) {
	reviews := issues_model.ReviewList{{ID: 1, Type: issues_model.ReviewTypeComment}, {ID: 2, Type: issues_model.ReviewTypePending}}
	comments := issues_model.CommentList{
		{ID: 1, Type: issues_model.CommentTypeCode, ReviewID: 1, TreePath: "main.go", Line: 10},
		{ID: 2, Type: issues_model.CommentTypeCode, ReviewID: 1, TreePath: "main.go", Line: 10},
		{ID: 3, Type: issues_model.CommentTypeCode, ReviewID: 1, TreePath: "main.go", Line: 20, ResolveDoerID: 1},
		{ID: 4, Type: issues_model.CommentTypeCode, ReviewID: 2, TreePath: "main.go", Line: 30},
	}
	if got := conversationUnresolvedCount(comments, reviews); got != 1 {
		t.Fatalf("got %d unresolved conversations, want 1", got)
	}
	comments[0].ResolveDoerID = 1
	if got := conversationUnresolvedCount(comments, reviews); got != 0 {
		t.Fatalf("resolved conversation still counted: %d", got)
	}
}

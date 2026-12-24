// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues

import (
	"context"
	"fmt"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/optional"

	"xorm.io/builder"
)

// settleTeamRequest runs once a team member approved or requested changes. The request goes, unless the repository
// keeps the rest of the team asked. Then it stays for them but counts as answered, see FindOpenReviewRequests
func settleTeamRequest(ctx context.Context, repo *repo_model.Repository, request, decision *Review) error {
	// a review started before the team was asked has the lower ID and could not answer the request
	if decision.ID > request.ID && repo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig().KeepTeamReviewRequests {
		return nil
	}
	_, err := db.DeleteByID[Review](ctx, request.ID)
	return err
}

// FindOpenReviewRequests returns the review requests nobody has answered yet
func FindOpenReviewRequests(ctx context.Context, issueID int64) (ReviewList, error) {
	requests, err := FindReviews(ctx, FindReviewOptions{IssueID: issueID, Types: []ReviewType{ReviewTypeRequest}})
	if err != nil {
		return nil, fmt.Errorf("FindOpenReviewRequests: %w", err)
	}
	if !slices.ContainsFunc(requests, func(request *Review) bool { return request.ReviewerTeamID > 0 }) {
		return requests, nil
	}
	open := make(ReviewList, 0, len(requests))
	for _, request := range requests {
		answered, err := teamRequestAnswered(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("FindOpenReviewRequests: %w", err)
		}
		if !answered {
			open = append(open, request)
		}
	}
	return open, nil
}

func teamRequestAnswered(ctx context.Context, request *Review) (bool, error) {
	if request.ReviewerTeamID == 0 {
		return false, nil
	}
	opts := FindReviewOptions{IssueID: request.IssueID, Types: []ReviewType{ReviewTypeApprove, ReviewTypeReject}, PersonsOwnOnly: true, Dismissed: optional.Some(false)}
	return db.GetEngine(ctx).Where(opts.toCond()).And("id > ?", request.ID).
		And(builder.In("reviewer_id", builder.Select("uid").From("team_user").Where(builder.Eq{"team_id": request.ReviewerTeamID}))).
		Exist(new(Review))
}

func hasOpenOfficialRequest(ctx context.Context, issueID int64) (bool, error) {
	requests, err := FindOpenReviewRequests(ctx, issueID)
	return slices.ContainsFunc(requests, func(request *Review) bool { return request.Official }), err
}

// reopenTeamRequest clears an answered request, so asking the team again asks everyone again
func reopenTeamRequest(ctx context.Context, request *Review, team *organization.Team) (*Review, error) {
	if request == nil || request.Type != ReviewTypeRequest || request.ReviewerTeamID != team.ID {
		return request, nil
	}
	answered, err := teamRequestAnswered(ctx, request)
	if err != nil || !answered {
		return request, err
	}
	_, err = db.DeleteByID[Review](ctx, request.ID)
	return nil, err
}

// NotAnsweredBySelf hides a kept team request from the members who already reviewed. It takes the member's ID and two booleans, false and false
const NotAnsweredBySelf = `NOT EXISTS (SELECT 1 FROM review AS own WHERE own.issue_id = review.issue_id AND own.reviewer_id = ? AND own.id > review.id AND own.dismissed = ? AND own.type IN (1, 3) AND own.id NOT IN (SELECT target_id FROM branchroom_agent_action WHERE kind = 'review' AND as_owner = ?))`

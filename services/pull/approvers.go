// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"fmt"
	"slices"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	issue_service "gitea.dev/services/issue"
)

const maxSuggestedApprovers = 3

// Approver is a user or a team whose approval a pull request waits for.
type Approver struct {
	User      *user_model.User
	Team      *organization.Team
	Requested bool
}

// MissingReviews says which review requirements of a branch rule a pull request doesn't meet.
type MissingReviews struct {
	Approvals, CodeOwners, Paths bool
}

// SuggestApprovers names a few people or teams who can give a missing review.
// Only a viewer who can choose reviewers sees everyone, others only learn about reviewers the pull request already shows.
func SuggestApprovers(ctx context.Context, pb *git_model.ProtectedBranch, pr *issues_model.PullRequest, viewer *user_model.User, canChooseReviewer bool, headCommitID string, missing MissingReviews) ([]*Approver, error) {
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, fmt.Errorf("SuggestApprovers: %w", err)
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return nil, fmt.Errorf("SuggestApprovers: %w", err)
	}
	reviews, _, err := issues_model.GetReviewsByIssueID(ctx, pr.IssueID)
	if err != nil {
		return nil, fmt.Errorf("SuggestApprovers: %w", err)
	}
	shownUsers, shownTeams := make(container.Set[int64]), make(container.Set[int64])
	requestedUsers, requestedTeams := make(container.Set[int64]), make(container.Set[int64])
	approved := make(container.Set[int64])
	for _, review := range reviews {
		requested := review.Type == issues_model.ReviewTypeRequest
		if review.ReviewerTeamID > 0 {
			shownTeams.Add(review.ReviewerTeamID)
			if requested {
				requestedTeams.Add(review.ReviewerTeamID)
			}
			continue
		}
		shownUsers.Add(review.ReviewerID)
		if requested {
			requestedUsers.Add(review.ReviewerID)
		}
		if review.Type == issues_model.ReviewTypeApprove && review.CountsForHead(ctx, pb, pr, headCommitID) {
			approved.Add(review.ReviewerID)
		}
	}

	reviewerTeams, err := issue_service.GetReviewerTeams(ctx, pr.BaseRepo)
	if err != nil {
		return nil, fmt.Errorf("SuggestApprovers: %w", err)
	}
	canGive := func(users []*user_model.User, teamIDs container.Set[int64]) (requested, others []*Approver) {
		add := func(approver *Approver) {
			if approver.Requested {
				requested = append(requested, approver)
			} else {
				others = append(others, approver)
			}
		}
		for _, team := range reviewerTeams {
			if teamIDs.Contains(team.ID) && team.NumMembers > 0 && (canChooseReviewer || shownTeams.Contains(team.ID)) {
				add(&Approver{Team: team, Requested: requestedTeams.Contains(team.ID)})
			}
		}
		for _, user := range users {
			if user.ID != pr.Issue.PosterID && !approved.Contains(user.ID) && (canChooseReviewer || shownUsers.Contains(user.ID)) && user_model.IsUserVisibleToViewer(ctx, user, viewer) {
				add(&Approver{User: user, Requested: requestedUsers.Contains(user.ID)})
			}
		}
		return requested, others
	}
	// the files name their owners, who don't have to be collaborators
	ownersOf := func(users []*user_model.User, teams []*organization.Team) []*Approver {
		users = slices.DeleteFunc(slices.Clone(users), func(user *user_model.User) bool {
			return !access_model.CheckRepoUnitUser(ctx, pr.BaseRepo, user, unit.TypePullRequests)
		})
		teamIDs := make(container.Set[int64])
		for _, team := range teams {
			teamIDs.Add(team.ID)
		}
		requested, others := canGive(users, teamIDs)
		approvers := slices.Concat(requested, others)
		return approvers[:min(len(approvers), maxSuggestedApprovers)]
	}

	if missing.Paths {
		_, group, err := checkPathReviews(ctx, pb, pr, headCommitID)
		if err != nil {
			return nil, fmt.Errorf("SuggestApprovers: %w", err)
		}
		if approvers := ownersOf(group.users, group.teams); len(approvers) > 0 {
			return approvers, nil
		}
	}
	if missing.CodeOwners {
		rules, err := issue_service.GetPullCodeOwnerRules(ctx, pr)
		if err != nil {
			return nil, fmt.Errorf("SuggestApprovers: %w", err)
		}
		for _, rule := range rules {
			met, err := hasApprovalFrom(ctx, approved, rule.Users, rule.Teams)
			if err != nil {
				return nil, fmt.Errorf("SuggestApprovers: %w", err)
			}
			if met {
				continue
			}
			if approvers := ownersOf(rule.Users, rule.Teams); len(approvers) > 0 {
				return approvers, nil
			}
		}
	}
	if !missing.Approvals {
		return nil, nil
	}

	userIDs, teamIDs := container.SetOf(pb.ApprovalsWhitelistUserIDs...), container.SetOf(pb.ApprovalsWhitelistTeamIDs...)
	if !pb.EnableApprovalsWhitelist {
		teamIDs = nil
		rulesRepo, err := pr.BaseRepo.RulesRepo(ctx)
		if err != nil {
			return nil, fmt.Errorf("SuggestApprovers: %w", err)
		}
		if userIDs, err = access_model.GetUserIDsWithAnyUnitAccess(ctx, rulesRepo, perm.AccessModeWrite, unit.TypeCode); err != nil {
			return nil, fmt.Errorf("SuggestApprovers: %w", err)
		}
	}
	reviewers, err := GetReviewers(ctx, pr.BaseRepo, 0, pr.Issue.PosterID)
	if err != nil {
		return nil, fmt.Errorf("SuggestApprovers: %w", err)
	}
	reviewers = slices.DeleteFunc(reviewers, func(user *user_model.User) bool { return !userIDs.Contains(user.ID) })
	requested, others := canGive(reviewers, teamIDs)
	approvers := make([]*Approver, 0, maxSuggestedApprovers)
	for _, approver := range slices.Concat(requested, others) {
		if approver.User != nil {
			if official, err := git_model.IsUserOfficialReviewer(ctx, pb, approver.User); err != nil {
				return nil, fmt.Errorf("SuggestApprovers: %w", err)
			} else if !official {
				continue
			}
		}
		if approvers = append(approvers, approver); len(approvers) == maxSuggestedApprovers {
			break
		}
	}
	return approvers, nil
}

func hasApprovalFrom(ctx context.Context, approved container.Set[int64], users []*user_model.User, teams []*organization.Team) (bool, error) {
	isApprover := func(user *user_model.User) bool { return approved.Contains(user.ID) }
	if slices.ContainsFunc(users, isApprover) {
		return true, nil
	}
	for _, team := range teams {
		if err := team.LoadMembers(ctx); err != nil {
			return false, err
		}
		if slices.ContainsFunc(team.Members, isApprover) {
			return true, nil
		}
	}
	return false, nil
}

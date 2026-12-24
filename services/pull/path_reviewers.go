// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/glob"
	"gitea.dev/modules/optional"
	issue_service "gitea.dev/services/issue"
)

func HasRequiredPathReviews(ctx context.Context, pb *git_model.ProtectedBranch, pr *issues_model.PullRequest, headCommitID string) (bool, error) {
	met, _, err := checkPathReviews(ctx, pb, pr, headCommitID)
	return met, err
}

type pathReviewers struct {
	users []*user_model.User
	teams []*organization.Team
}

// checkPathReviews also returns who can meet the first unmet rule, if it is known
func checkPathReviews(ctx context.Context, pb *git_model.ProtectedBranch, pr *issues_model.PullRequest, headCommitID string) (met bool, missing pathReviewers, _ error) {
	rules, err := git_model.GetPathReviewerRules(ctx, pb.ID)
	if err != nil || len(rules) == 0 {
		return err == nil, missing, err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return false, missing, err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return false, missing, err
	}
	rulesRepo, err := pr.BaseRepo.RulesRepo(ctx)
	if err != nil {
		return false, missing, err
	}
	repo, err := git.OpenRepositoryFromContext(ctx, pr.BaseRepo)
	if err != nil {
		return false, missing, err
	}
	defer repo.Close()
	base, err := repo.GetBranchCommit(ctx, pr.BaseBranch)
	if err != nil {
		return false, missing, err
	}
	mergeBase, err := git.MergeBase(ctx, pr.BaseRepo, base.ID.String(), pr.GetGitHeadRefName())
	if err != nil {
		return false, missing, err
	}
	paths, err := repo.GetFilesChangedBetween(ctx, mergeBase, pr.GetGitHeadRefName())
	if err != nil {
		return false, missing, err
	}
	reviews, err := issues_model.FindLatestReviews(ctx, issues_model.FindReviewOptions{
		Types:   []issues_model.ReviewType{issues_model.ReviewTypeApprove, issues_model.ReviewTypeReject, issues_model.ReviewTypeRequest},
		IssueID: pr.IssueID, Dismissed: optional.Some(false), PersonsOwnOnly: true,
	})
	if err != nil {
		return false, missing, err
	}
	approvals := make(map[int64]bool)
	for _, review := range reviews {
		if review.Type == issues_model.ReviewTypeApprove && review.ReviewerID > 0 && review.ReviewerID != pr.Issue.PosterID && review.CountsForHead(ctx, pb, pr, headCommitID) {
			approvals[review.ReviewerID] = true
		}
	}
	for _, rule := range rules {
		if err := git_model.ValidatePathReviewerRule(rule); err != nil {
			return false, missing, err
		}
		matcher, err := glob.Compile(rule.Pattern, '/')
		if err != nil {
			return false, missing, err
		}
		var matched []string
		for _, path := range paths {
			if matcher.Match(path) {
				matched = append(matched, path)
			}
		}
		if len(matched) == 0 {
			continue
		}
		if !rule.CodeOwners {
			team, err := organization.GetTeamByID(ctx, rule.TeamID)
			if organization.IsErrTeamNotExist(err) {
				return false, missing, nil
			}
			if err != nil {
				return false, missing, err
			}
			if team.OrgID != rulesRepo.OwnerID || !organization.HasTeamRepo(ctx, team.OrgID, team.ID, rulesRepo.ID) || team.UnitAccessMode(ctx, unit.TypeCode) < perm.AccessModeWrite {
				return false, missing, nil
			}
			if err := team.LoadMembers(ctx); err != nil {
				return false, missing, err
			}
			eligible := make(map[int64]bool)
			for _, member := range team.Members {
				eligible[member.ID] = true
			}
			if countPathApprovals(approvals, eligible) < rule.RequiredApprovals {
				return false, pathReviewers{teams: []*organization.Team{team}}, nil
			}
			continue
		}
		owners, warnings, err := issue_service.GetCodeOwnerRules(ctx, repo, base)
		if err != nil {
			return false, missing, err
		}
		if len(warnings) > 0 {
			return false, missing, nil
		}
		matching, warnings := issue_service.MatchCodeOwnerRules(owners, matched)
		if len(warnings) > 0 {
			return false, missing, nil
		}
		if len(matching) == 0 {
			return false, missing, nil
		}
		for _, owner := range matching {
			eligible := make(map[int64]bool)
			for _, user := range owner.Users {
				eligible[user.ID] = true
			}
			for _, team := range owner.Teams {
				if err := team.LoadMembers(ctx); err != nil {
					return false, missing, err
				}
				for _, member := range team.Members {
					eligible[member.ID] = true
				}
			}
			if countPathApprovals(approvals, eligible) < rule.RequiredApprovals {
				return false, pathReviewers{users: owner.Users, teams: owner.Teams}, nil
			}
		}
	}
	return true, missing, nil
}

func countPathApprovals(approvals, eligible map[int64]bool) int64 {
	var count int64
	for id := range approvals {
		if eligible[id] {
			count++
		}
	}
	return count
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"fmt"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	issue_service "gitea.dev/services/issue"
)

// PublicationNeeds lists what the rule of the public branch still asks before doer may publish private pull request pr.
// Publishing counts as a merge, so the reviews given in private count. Nobody bypasses the rule here, the public couldn't see that it happened.
// commitID is the public commit made from headID, empty when there is none yet.
func PublicationNeeds(ctx context.Context, parent *repo_model.Repository, pr *issues_model.PullRequest, doer *user_model.User, headID, targetID, commitID string) (needs []string, _ error) {
	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, parent.ID, pr.BaseBranch)
	if err != nil || pb == nil {
		return nil, err
	}
	pb.Repo = parent
	perm, err := access_model.GetDoerRepoPermission(ctx, parent, doer)
	if err != nil {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	}
	block := func(cond bool, need string) {
		if cond {
			needs = append(needs, need)
		}
	}
	if globs := pb.GetProtectedFilePatterns(); len(globs) > 0 && commitID != "" {
		gitRepo, err := git.OpenRepositoryFromContext(ctx, pr.BaseRepo)
		if err != nil {
			return nil, err
		}
		defer gitRepo.Close()
		_, err = CheckFileProtection(ctx, gitRepo, pr.BaseBranch, targetID, commitID, globs, 1, nil)
		if _, protected := errors.AsType[ErrFilePathProtected](err); err != nil && !protected {
			return nil, fmt.Errorf("PublicationNeeds: %w", err)
		}
		block(err != nil, "protected_files")
	}
	if pb.CanUserPush(ctx, doer, perm) && (!pb.RequireMergeQueue || git_model.CanBypassBranchProtection(ctx, pb, doer, perm.IsAdmin())) {
		return needs, nil // could push the commit by hand
	}
	pathReviews, err := HasRequiredPathReviews(ctx, pb, pr, headID)
	if err != nil {
		return nil, err
	}
	block(!git_model.IsUserMergeWhitelisted(ctx, pb, doer.ID, perm), "merge_permission")
	block(!issues_model.HasEnoughApprovals(ctx, pb, pr, headID), "approvals")
	block(issues_model.MergeBlockedByRejectedReview(ctx, pb, pr), "changes_requested")
	block(issues_model.MergeBlockedByOfficialReviewRequests(ctx, pb, pr), "review_requests")
	block(!issue_service.HasAllRequiredCodeownerReviews(ctx, pb, pr, headID), "code_owners")
	block(!pathReviews, "path_reviews")
	return needs, nil
}

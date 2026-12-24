// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"errors"
	"fmt"
	"slices"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/util"
)

// BlockerPrivatePublish is set where only publishing can land the work
const BlockerPrivatePublish ReadinessBlocker = "private_publish"

// CheckMergesHere refuses to schedule a merge into the copy of the public branch, which would wait for something that never happens.
func CheckMergesHere(ctx context.Context, pr *issues_model.PullRequest) error {
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	area, err := pr.BaseRepo.PrivateArea(ctx)
	if err == nil && area != nil && area.Publishes(pr.BaseBranch) {
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.private.publish_instead")
	}
	return err
}

func (r *Readiness) addPrivateArea(ctx context.Context, pr *issues_model.PullRequest) error {
	area, err := pr.BaseRepo.PrivateArea(ctx)
	if err != nil {
		return fmt.Errorf("addPrivateArea: %w", err)
	}
	if area == nil || !area.Publishes(pr.BaseBranch) || pr.HasMerged || pr.Issue.IsClosed {
		return nil
	}
	r.Blockers = append(r.Blockers, BlockerPrivatePublish)
	if err := repo_model.CheckLocalMergeAllowed(ctx, area.Parent.ID); errors.Is(err, repo_model.ErrGitHubMerges) {
		r.Blockers = append(r.Blockers, BlockerGitHubInCharge)
		return nil
	} else if err != nil {
		return fmt.Errorf("addPrivateArea: %w", err)
	}
	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, area.Parent.ID, pr.BaseBranch)
	if err != nil || pb == nil {
		return err
	}
	pb.Repo = area.Parent
	needs, err := publicRuleNeeds(ctx, pb, pr, r.HeadSHA, "", "")
	if err != nil {
		return fmt.Errorf("addPrivateArea: %w", err)
	}
	for _, need := range needs {
		r.Blockers = append(r.Blockers, need.blocker)
	}
	if slices.Contains(r.Blockers, BlockerApprovals) {
		r.MissingApprovals = pb.RequiredApprovals - issues_model.GetGrantedApprovalsCount(ctx, pb, pr, r.HeadSHA)
	}
	return nil
}

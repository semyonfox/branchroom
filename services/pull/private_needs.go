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
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	issue_service "gitea.dev/services/issue"
)

// PublicationNeeds lists what still keeps doer from publishing private pull request pr, nothing when a merge of the same change would be allowed.
// Nobody bypasses the rule here, not even people who may push, the public couldn't see that it happened.
// commitID is the public commit made from headID, empty when there is none yet.
func PublicationNeeds(ctx context.Context, parent *repo_model.Repository, pr *issues_model.PullRequest, doer *user_model.User, headID, targetID, commitID string) (needs []string, _ error) {
	block := func(cond bool, need string) {
		if cond {
			needs = append(needs, need)
		}
	}
	if err := repo_model.CheckLocalMergeAllowed(ctx, parent.ID); err != nil && !errors.Is(err, repo_model.ErrGitHubMerges) {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	} else if err != nil {
		return []string{"github"}, nil
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	}
	block(pr.IsWorkInProgress(ctx), "draft")
	noDependencies, err := issues_model.IssueNoDependenciesLeft(ctx, pr.Issue)
	if err != nil {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	}
	block(!noDependencies, "dependencies")
	// changed files are read from the pull ref, so the approvals below only fit when it is at this head
	for _, ref := range []string{git.BranchPrefix + pr.HeadBranch, pr.GetGitHeadRefName()} {
		current, err := git.GetFullCommitID(ctx, pr.BaseRepo, ref)
		if err != nil && !git.IsErrNotExist(err) {
			return nil, fmt.Errorf("PublicationNeeds: %w", err)
		}
		if current != headID {
			needs = append(needs, "latest_push")
			break
		}
	}

	perm, err := access_model.GetDoerRepoPermission(ctx, parent, doer)
	if err != nil {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	}
	mayMerge, err := isUserAllowedToMergeInRepoBranch(ctx, parent.ID, pr.BaseBranch, perm, doer)
	if err != nil {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	}
	block(!mayMerge, "merge_permission")
	pb, err := git_model.GetFirstMatchProtectedBranchRule(ctx, parent.ID, pr.BaseBranch)
	if err != nil || pb == nil {
		return needs, err
	}
	pb.Repo = parent

	ruled, err := publicRuleNeeds(ctx, pb, pr, headID, targetID, commitID)
	if err != nil {
		return nil, fmt.Errorf("PublicationNeeds: %w", err)
	}
	for _, need := range ruled {
		needs = append(needs, need.name)
	}
	return needs, nil
}

type publicRuleNeed struct {
	name    string
	blocker ReadinessBlocker // the same thing on the pull request itself
}

// publicRuleNeeds lists what the rule pb of the public branch still asks of private pull request pr, whoever publishes it
func publicRuleNeeds(ctx context.Context, pb *git_model.ProtectedBranch, pr *issues_model.PullRequest, headID, targetID, commitID string) (needs []publicRuleNeed, _ error) {
	protected, err := changesProtectedFile(ctx, pb, pr, headID, targetID, commitID)
	if err != nil {
		return nil, err
	}
	pathReviews, err := HasRequiredPathReviews(ctx, pb, pr, headID)
	if err != nil {
		return nil, err
	}
	block := func(cond bool, name string, blocker ReadinessBlocker) {
		if cond {
			needs = append(needs, publicRuleNeed{name, blocker})
		}
	}
	block(protected, "protected_files", BlockerProtectedFiles)
	block(!issues_model.HasEnoughApprovals(ctx, pb, pr, headID), "approvals", BlockerApprovals)
	block(issues_model.MergeBlockedByRejectedReview(ctx, pb, pr), "changes_requested", BlockerChangesRequested)
	block(issues_model.MergeBlockedByOfficialReviewRequests(ctx, pb, pr), "review_requests", BlockerReviewRequests)
	block(!issue_service.HasAllRequiredCodeownerReviews(ctx, pb, pr, headID), "code_owners", BlockerCodeOwners)
	block(!pathReviews, "path_reviews", BlockerPathReviews)
	return needs, nil
}

// PublicationChecks reads the results of a commit about to be published, problem says in one word why they aren't good enough.
func PublicationChecks(ctx context.Context, parent *repo_model.Repository, hiddenID int64, branch, commitID string) (statuses []*git_model.CommitStatus, missing []string, problem string, _ error) {
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, parent.ID, branch)
	if err != nil {
		return nil, nil, "", err
	}
	required, err := EffectiveRequiredContexts(ctx, parent, rule)
	if err != nil {
		return nil, nil, "", err
	}
	if statuses, err = GetLatestPullCommitStatuses(ctx, hiddenID, commitID); err != nil {
		return nil, nil, "", err
	}
	for _, name := range MergeQueueRequiredContexts(required) {
		matches := RequiredContextMatcher(name)
		if !slices.ContainsFunc(statuses, func(status *git_model.CommitStatus) bool { return matches(status.Context) }) {
			missing = append(missing, name)
		}
	}
	// every check has to pass, not only the required ones: this is the last look before the commit is public
	state := MergeRequiredContextsCommitStatus(statuses, nil)
	switch {
	case len(statuses) == 0:
		problem = "no_tests"
	case state.IsFailure() || state.IsError():
		problem = "tests_failed"
	case !state.IsSuccess() || len(missing) > 0:
		problem = "tests_running"
	}
	return statuses, missing, problem, nil
}

func changesProtectedFile(ctx context.Context, pb *git_model.ProtectedBranch, pr *issues_model.PullRequest, headID, targetID, commitID string) (bool, error) {
	globs := pb.GetProtectedFilePatterns()
	if len(globs) == 0 {
		return false, nil
	}
	if commitID == "" { // nothing was made yet, so say it before anybody waits for tests
		var err error
		if targetID, err = git.MergeBase(ctx, pr.BaseRepo, git.BranchPrefix+pr.BaseBranch, headID); err != nil {
			return false, err
		}
		commitID = headID
	}
	gitRepo, err := git.OpenRepositoryFromContext(ctx, pr.BaseRepo)
	if err != nil {
		return false, err
	}
	defer gitRepo.Close()
	paths, err := gitRepo.GetFilesChangedBetween(ctx, targetID, commitID)
	return slices.ContainsFunc(paths, func(path string) bool { return pb.IsProtectedFile(globs, path) }), err
}

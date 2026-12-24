// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"slices"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	pull_service "gitea.dev/services/pull"

	"github.com/google/go-github/v93/github"
)

var (
	errStackPartial   = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.stack.github.partial")
	errStackDifferent = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.stack.github.different")
)

// SendStack makes the stack that contains pr known to GitHub as the person who asked, and reports whether anything had to change there
func SendStack(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest) (bool, error) {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return false, err
	}
	if s == nil || s.Mode != repo_model.GitHubSyncWork {
		return false, util.ErrNotExist
	}
	account, err := repo_model.GetUsableGitHubAccount(ctx, doer.ID)
	if err != nil {
		return false, err
	}
	stack, err := pull_service.GetStack(ctx, repo, pr)
	if err != nil {
		return false, err
	}
	if stack.Partial || len(stack.Layers) < 2 {
		return false, errStackPartial
	}
	numbers := make([]int, 0, len(stack.Layers))
	for _, layer := range stack.Layers {
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, repo.ID, repo_model.GitHubItemIssue, layer.IssueID)
		if err != nil {
			return false, err
		} else if item == nil || item.RemoteID == 0 {
			return false, ErrNotOnGitHub
		}
		numbers = append(numbers, int(item.RemoteID))
	}
	client, err := accountClient(account)
	if err != nil {
		return false, err
	}

	refused := func(err error) error {
		if errors.Is(classify(err), ErrTokenRejected) {
			if err := repo_model.RejectGitHubAccount(ctx, account); err != nil {
				return err
			}
		}
		message := classify(err).Error()
		if answer, ok := errors.AsType[*github.ErrorResponse](err); ok && answer.Message != "" {
			message = answer.Message
		}
		return util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.stack.github.refused", message)
	}
	if _, _, err := openRepo(ctx, s, repo, s.Mode); err != nil {
		return false, util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.stack.github.refused", err.Error())
	}
	// GitHub refuses a layer that is already in another stack, so asking for the bottom one is enough
	stacks, _, err := client.PullRequests.ListStacks(ctx, s.Owner, s.Name, &github.PullRequestListStacksOptions{PullRequest: numbers[0]})
	if err != nil {
		return false, refused(err)
	}
	if len(stacks) == 0 {
		if _, _, err := client.PullRequests.CreateStack(ctx, s.Owner, s.Name, github.PullRequestCreateStackRequest{PullRequests: numbers}); err != nil {
			return false, refused(err)
		}
	} else {
		there := make([]int, 0, len(stacks[0].PullRequests))
		for _, layer := range stacks[0].PullRequests {
			if layer.State == "open" { // merged layers stay in GitHub's stack
				there = append(there, layer.Number)
			}
		}
		if slices.Equal(there, numbers) {
			return false, nil
		}
		if len(there) > len(numbers) || !slices.Equal(there, numbers[:len(there)]) {
			return false, errStackDifferent
		}
		if _, _, err := client.PullRequests.AddToStack(ctx, s.Owner, s.Name, stacks[0].Number, github.PullRequestAddToStackRequest{PullRequests: numbers[len(there):]}); err != nil {
			return false, refused(err)
		}
	}
	RequestSync(repo.ID)
	return true, nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"

	"github.com/google/go-github/v93/github"
)

// BatchContext is the name of a batch result on GitHub, a ruleset there can require it
const BatchContext = "cearta/batch"

// BatchPull is a pull request with the commit that was tested
type BatchPull struct {
	*issues_model.PullRequest
	HeadSHA string
}

// PostResult shows the result of testing pull requests together on each of their commits on GitHub, with the project's token.
// A pull request that moved on since is left out, the result does not count for its new commit.
func PostResult(ctx context.Context, repo *repo_model.Repository, pulls []BatchPull, state commitstatus.CommitStatusState, description, targetURL string) error {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if s == nil || s.Mode != repo_model.GitHubSyncWork {
		return util.ErrNotExist
	}
	switch state {
	case commitstatus.CommitStatusPending, commitstatus.CommitStatusSuccess, commitstatus.CommitStatusError, commitstatus.CommitStatusFailure:
	default: // GitHub knows no others
		return util.NewInvalidArgumentErrorf("GitHub has no commit status %q", state)
	}
	client, err := clientFor(s)
	if err != nil {
		return err
	}
	status := github.RepoStatus{State: new(string(state)), Description: new(util.TruncateRunes(description, 140)), Context: new(BatchContext)}
	if targetURL != "" {
		status.TargetURL = &targetURL
	}
	var errs []error
	for _, pull := range pulls {
		head, err := git.GetFullCommitID(ctx, repo, pull.GetGitHeadRefName())
		if err != nil {
			errs = append(errs, fmt.Errorf("PostResult: #%d: %w", pull.Index, err))
			continue
		}
		if head != pull.HeadSHA {
			continue
		}
		if _, _, err := client.Repositories.CreateStatus(ctx, s.Owner, s.Name, head, status); err != nil {
			errs = append(errs, fmt.Errorf("PostResult: #%d: %w", pull.Index, classify(err)))
		}
	}
	return errors.Join(errs...)
}

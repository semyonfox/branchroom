// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/log"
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
func PostResult(ctx context.Context, repo *repo_model.Repository, pulls []BatchPull, state commitstatus.CommitStatusState, verdict string) error {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return err
	}
	if s == nil || !s.Mode.WritesDiscussions() {
		return util.ErrNotExist
	}
	switch state {
	case commitstatus.CommitStatusPending, commitstatus.CommitStatusSuccess, commitstatus.CommitStatusError, commitstatus.CommitStatusFailure:
	default: // GitHub knows no others
		return util.NewInvalidArgumentErrorf("GitHub has no commit status %q", state)
	}
	numbers := make(map[int64]string, len(pulls)) // GitHub's, they can differ from the ones here
	for _, pull := range pulls {
		item, err := repo_model.GetGitHubSyncItemByLocal(ctx, repo.ID, repo_model.GitHubItemIssue, pull.IssueID)
		if err != nil {
			return err
		} else if item != nil && item.RemoteID != 0 {
			numbers[pull.ID] = fmt.Sprintf("#%d", item.RemoteID)
		}
	}
	if len(numbers) == 0 {
		return nil
	}
	client, gh, err := openRepo(ctx, s, repo, s.Mode)
	if err != nil {
		return err
	}
	var errs []error
	for _, pull := range pulls {
		if numbers[pull.ID] == "" {
			continue // GitHub never heard of it
		}
		head, err := git.GetFullCommitID(ctx, repo, pull.GetGitHeadRefName())
		if err != nil {
			errs = append(errs, fmt.Errorf("PostResult: #%d: %w", pull.Index, err))
			continue
		}
		if head != pull.HeadSHA {
			continue
		}
		var others []string
		for _, other := range pulls {
			if number := numbers[other.ID]; number != "" && other.ID != pull.ID {
				others = append(others, number)
			}
		}
		description := verdict
		if len(others) > 0 {
			description += " together with " + strings.Join(others, ", ")
		}
		status := github.RepoStatus{State: new(string(state)), Description: new(util.TruncateRunes(description, 140)), Context: new(BatchContext)}
		if gh.GetPrivate() { // people who find a public project on GitHub have no use for a link to this site
			if err := pull.LoadIssue(ctx); err != nil {
				return err
			}
			if err := pull.Issue.LoadRepo(ctx); err != nil {
				return err
			}
			status.TargetURL = new(httplib.MakeAbsoluteURL(ctx, pull.Issue.Link()))
		}
		if same, err := sameResult(ctx, client, s, head, status); err != nil {
			errs = append(errs, fmt.Errorf("PostResult: #%d: %w", pull.Index, err))
			continue
		} else if same {
			continue
		}
		if _, _, err := client.Repositories.CreateStatus(ctx, s.Owner, s.Name, head, status); err != nil {
			errs = append(errs, fmt.Errorf("PostResult: #%d: %w", pull.Index, classify(err)))
		}
	}
	return errors.Join(errs...)
}

// GitHub appends a new status even when a restored queue repeats the same result
func sameResult(ctx context.Context, client *github.Client, s *repo_model.GitHubSync, head string, want github.RepoStatus) (bool, error) {
	opts := &github.ListOptions{PerPage: perPage}
	for {
		// the newest status for this context wins. Read individual statuses for the creator
		statuses, resp, err := client.Repositories.ListStatuses(ctx, s.Owner, s.Name, head, opts)
		if err != nil {
			return false, classify(err)
		}
		for _, got := range statuses {
			if got.GetContext() != want.GetContext() {
				continue
			}
			if got.GetState() != want.GetState() || got.GetDescription() != want.GetDescription() || got.GetTargetURL() != want.GetTargetURL() {
				return false, nil
			}
			me, _, err := client.Users.Get(ctx, "")
			if err != nil {
				return false, classify(err)
			}
			return me.GetID() > 0 && got.GetCreator().GetID() == me.GetID(), nil
		}
		if resp.NextPage == 0 {
			return false, nil
		}
		opts.Page = resp.NextPage
	}
}

// PostResultLater is for the merge queue, which holds a lock that must not wait for GitHub
func PostResultLater(ctx context.Context, repo *repo_model.Repository, pulls []BatchPull, state commitstatus.CommitStatusState, verdict string) {
	mode, err := repo_model.GetGitHubSyncMode(ctx, repo.ID)
	if err != nil {
		log.Error("PostResultLater: %v", err)
		return
	}
	if len(pulls) == 0 || !mode.WritesDiscussions() {
		return
	}
	repoID, tested := repo.ID, make(map[int64]string, len(pulls)) // the queue goes on with its own objects
	for _, pull := range pulls {
		tested[pull.ID] = pull.HeadSHA
	}
	go graceful.GetManager().RunWithShutdownContext(func(ctx context.Context) {
		if err := postTested(ctx, repoID, tested, state, verdict); err != nil {
			log.Error("PostResultLater of repository %d: %v", repoID, err)
		}
	})
}

func postTested(ctx context.Context, repoID int64, tested map[int64]string, state commitstatus.CommitStatusState, verdict string) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return err
	}
	pulls := make([]BatchPull, 0, len(tested))
	for _, id := range slices.Sorted(maps.Keys(tested)) {
		pr, err := issues_model.GetPullRequestByID(ctx, id)
		if err != nil {
			return err
		}
		pulls = append(pulls, BatchPull{PullRequest: pr, HeadSHA: tested[id]})
	}
	return PostResult(ctx, repo, pulls, state, verdict)
}

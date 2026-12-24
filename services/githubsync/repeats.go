// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/util"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"
)

const maxCountedRuns = 100 // each one costs a request to GitHub

// CountedRun is one run of a workflow on GitHub that a push or a pull request started
type CountedRun struct {
	Name, Event, Branch, URL string
	Started                  time.Time
	Took                     time.Duration // all its jobs added up, the way GitHub bills them
	Matches                  *CountedRun   // the run that had already covered the same files

	id, workflow int64
	tree         string
	passed       bool
}

// RepeatedChecks is how much of the time spent on checks went on files the same workflow had passed already
type RepeatedChecks struct {
	Runs           int
	Since          time.Time
	Took, Repeated time.Duration
	Matching       []*CountedRun
}

func (r *RepeatedChecks) Percent() int {
	return int(100 * r.Repeated / max(r.Took, 1))
}

// FindRepeatedChecks reads the latest finished runs from GitHub. nothing is stored
func FindRepeatedChecks(ctx context.Context, repo *repo_model.Repository) (*RepeatedChecks, error) {
	s, err := repo_model.GetGitHubSync(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	client, _, err := openRepo(ctx, s, repo, s.Mode)
	if err != nil {
		return nil, err
	}
	var runs []*CountedRun
	opts := &github.ListWorkflowRunsOptions{Status: "completed", ExcludePullRequests: true, ListOptions: github.ListOptions{PerPage: 100}}
	for range 3 { // a busy repository has many runs that no push or pull request started
		found, resp, err := client.Actions.ListRepositoryWorkflowRuns(ctx, s.Owner, s.Name, opts)
		if err = classify(err); errors.Is(err, ErrForbidden) {
			return nil, util.ErrorWrapTranslatable(err, "repo.settings.github_checks.forbidden")
		} else if err != nil {
			return nil, err
		}
		for _, run := range found.WorkflowRuns {
			if len(runs) < maxCountedRuns && slices.Contains([]string{"push", "pull_request", "merge_group"}, run.GetEvent()) && slices.Contains([]string{"success", "failure"}, run.GetConclusion()) {
				runs = append(runs, &CountedRun{
					Name: run.GetName(), Event: run.GetEvent(), Branch: run.GetHeadBranch(), URL: run.GetHTMLURL(), Started: run.GetRunStartedAt().Time,
					id: run.GetID(), workflow: run.GetWorkflowID(), tree: run.GetHeadCommit().GetTreeID(), passed: run.GetConclusion() == "success",
				})
			}
		}
		if opts.Page = resp.NextPage; resp.NextPage == 0 || len(runs) == maxCountedRuns {
			break
		}
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for _, run := range runs {
		group.Go(func() (err error) {
			run.Took, err = jobTime(groupCtx, client, s, run.id)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, classify(err)
	}
	return countRepeats(runs), nil
}

// jobTime adds up the jobs, because the run's own last change can be months after it ended
func jobTime(ctx context.Context, client *github.Client, s *repo_model.GitHubSync, run int64) (took time.Duration, err error) {
	opts := &github.ListWorkflowJobsOptions{Filter: "latest", ListOptions: github.ListOptions{PerPage: 100}}
	for {
		found, resp, err := client.Actions.ListWorkflowJobs(ctx, s.Owner, s.Name, run, opts)
		if err != nil {
			return 0, err
		}
		for _, job := range found.Jobs {
			if job.StartedAt != nil && job.CompletedAt != nil {
				took += max(0, job.GetCompletedAt().Sub(job.GetStartedAt().Time))
			}
		}
		if opts.Page = resp.NextPage; resp.NextPage == 0 {
			return took, nil
		}
	}
}

// countRepeats matches a run with an earlier one of the same workflow on exactly the same files. one that follows a
// failure is somebody trying again, so it doesn't count
func countRepeats(runs []*CountedRun) *RepeatedChecks {
	type key struct {
		workflow int64
		tree     string
	}
	slices.SortFunc(runs, func(a, b *CountedRun) int { return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.id, b.id)) })
	result, passed := &RepeatedChecks{Runs: len(runs)}, map[key]*CountedRun{}
	for i, run := range runs {
		if i == 0 {
			result.Since = run.Started
		}
		result.Took += run.Took
		k := key{run.workflow, run.tree}
		if first := passed[k]; first != nil && run.tree != "" {
			run.Matches = first
			result.Repeated += run.Took
			result.Matching = append(result.Matching, run)
		} else if run.passed {
			passed[k] = run
		}
	}
	slices.SortStableFunc(result.Matching, func(a, b *CountedRun) int { return cmp.Compare(b.Took, a.Took) })
	return result
}

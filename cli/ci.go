// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type workflowRun struct {
	ID           int64  `json:"id"`
	DisplayTitle string `json:"display_title"`
	Path         string `json:"path"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	Event        string `json:"event"`
	HeadBranch   string `json:"head_branch"`
	HeadSHA      string `json:"head_sha"`
	HTMLURL      string `json:"html_url"`
}

type job struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func ciCommand() *cli.Command {
	return &cli.Command{
		Name:  "ci",
		Usage: "See workflow runs and their logs",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List workflow runs, for the current branch unless --all",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "branch", Aliases: []string{"b"}},
					&cli.StringFlag{Name: "commit", Aliases: []string{"c"}, Usage: "only runs for this commit"},
					&cli.BoolFlag{Name: "all", Aliases: []string{"a"}, Usage: "runs on every branch"},
					limitFlag, jsonFlag,
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					q := url.Values{"limit": {strconv.Itoa(cmd.Int("limit"))}}
					branch, sha := cmd.String("branch"), cmd.String("commit")
					if branch == "" && sha == "" && !cmd.Bool("all") && repo.Remote != "" {
						branch = currentBranch(ctx)
						if branch == "" {
							if sha, err = git(ctx, "rev-parse", "HEAD"); err != nil {
								return err
							}
						}
					}
					if branch != "" && !cmd.Bool("all") {
						if repo, err = c.branchRepo(ctx, repo, branch); err != nil {
							return err
						}
						q.Set("branch", branch)
					}
					if sha != "" {
						q.Set("head_sha", sha)
					}
					raw, err := c.list(ctx, repo.path("/actions/runs?%s", q.Encode()), "workflow_runs", cmd.Int("limit"))
					if err != nil {
						return describe(err, "workflow runs of "+repo.String())
					}
					if cmd.Bool("json") {
						return printRawJSON(raw)
					}
					var runs struct {
						Runs []workflowRun `json:"workflow_runs"`
					}
					if err := json.Unmarshal(raw, &runs); err != nil {
						return err
					}
					if len(runs.Runs) == 0 {
						terminal.Statusf("No workflow runs match in %s\n", repo)
					}
					for _, r := range runs.Runs {
						workflow, _, _ := strings.Cut(r.Path, "@")
						terminal.Printf("%d\t%s\t%s\t%s\t%s\t%s\n", r.ID, cmp.Or(r.Conclusion, r.Status), workflow, r.HeadBranch, short(r.HeadSHA), r.DisplayTitle)
					}
					return nil
				},
			},
			{
				Name:      "logs",
				Usage:     "Print the logs of a run's jobs, the latest run on the current branch by default",
				ArgsUsage: "[RUN]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "job", Aliases: []string{"j"}, Usage: "only the job with this name or ID"},
					&cli.BoolFlag{Name: "failed", Usage: "only failed jobs"},
				},
				Action: ciLogs,
			},
		},
	}
}

func ciLogs(ctx context.Context, cmd *cli.Command) error {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return err
	}
	runID, err := strconv.ParseInt(cmd.Args().First(), 10, 64)
	if !cmd.Args().Present() {
		branch := currentBranch(ctx)
		if branch == "" {
			return usageErrorf("give the run ID from `%s ci list`", name)
		}
		if repo, err = c.branchRepo(ctx, repo, branch); err != nil {
			return err
		}
		var runs struct {
			Runs []workflowRun `json:"workflow_runs"`
		}
		if err := c.get(ctx, repo.path("/actions/runs?limit=1&branch=%s", url.QueryEscape(branch)), &runs); err != nil {
			return describe(err, "workflow runs of "+repo.String())
		}
		if len(runs.Runs) == 0 {
			return &exitError{code: exitNotFound, err: fmt.Errorf("no workflow runs on %s yet", branch)}
		}
		runID = runs.Runs[0].ID
	} else if err != nil {
		return usageErrorf("%q is not a run ID", cmd.Args().First())
	}

	var jobs struct {
		Jobs []job `json:"jobs"`
	}
	what := fmt.Sprintf("workflow run %d in %s", runID, repo)
	raw, err := c.list(ctx, repo.path("/actions/runs/%d/jobs?limit=50", runID), "jobs", 0)
	if err != nil {
		return describe(err, what)
	}
	if err := json.Unmarshal(raw, &jobs); err != nil {
		return err
	}
	printed := 0
	for _, j := range jobs.Jobs {
		if f := cmd.String("job"); f != "" && f != j.Name && f != strconv.FormatInt(j.ID, 10) {
			continue
		}
		if cmd.Bool("failed") && j.Conclusion != "failure" {
			continue
		}
		terminal.Printf("=== %s (%s)\n", j.Name, cmp.Or(j.Conclusion, j.Status))
		resp, err := c.do(ctx, http.MethodGet, repo.path("/actions/jobs/%d/logs", j.ID), nil, nil)
		if err != nil {
			return describe(err, "logs of job "+j.Name)
		}
		err = terminal.Copy(resp.Body, false)
		resp.Body.Close()
		if err != nil {
			return err
		}
		printed++
	}
	if printed == 0 {
		return &exitError{code: exitNotFound, err: fmt.Errorf("no matching jobs in %s", what)}
	}
	return nil
}

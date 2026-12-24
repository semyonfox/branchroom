// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

func inboxCommand() *cli.Command {
	return &cli.Command{
		Name:  "inbox",
		Usage: "Show the reviews and failures waiting for you, and the open issues assigned to you",
		Flags: []cli.Flag{jsonFlag},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			var raw json.Value
			if err := c.get(ctx, "/user/inbox", &raw); err != nil {
				return describe(err, "your inbox")
			}
			if cmd.Bool("json") {
				return printRawJSON(raw)
			}
			var inbox struct {
				Groups []struct {
					Kind  string `json:"kind"`
					Count int    `json:"count"`
					Items []struct {
						Repo    string `json:"repo"`
						Index   int64  `json:"index"`
						Title   string `json:"title"`
						Reason  string `json:"reason"`
						HTMLURL string `json:"html_url"`
						Checks  string `json:"checks"`
					} `json:"items"`
				} `json:"groups"`
			}
			if err := json.Unmarshal(raw, &inbox); err != nil {
				return err
			}
			empty := true
			for _, g := range inbox.Groups {
				if len(g.Items) == 0 {
					continue
				}
				empty = false
				terminal.Printf("%s (%d)\n", strings.ReplaceAll(g.Kind, "_", " "), g.Count)
				for _, i := range g.Items {
					terminal.Printf("  %s#%d\t%s\t%s\n", i.Repo, i.Index, i.Title, i.Reason)
				}
			}
			var assigned []struct {
				Number     int64  `json:"number"`
				Title      string `json:"title"`
				Repository struct {
					FullName string `json:"full_name"`
				} `json:"repository"`
			}
			if err := c.get(ctx, "/repos/issues/search?type=issues&state=open&assigned=true&limit=25", &assigned); err != nil {
				return describe(err, "your assigned issues")
			}
			if len(assigned) > 0 {
				empty = false
				fmt.Println("assigned to you")
				for _, i := range assigned {
					terminal.Printf("  %s#%d\t%s\n", i.Repository.FullName, i.Number, i.Title)
				}
			}
			if empty {
				fmt.Fprintln(os.Stderr, "Nothing needs you right now")
			}
			return nil
		},
	}
}

// taskBranchPrefixes are the issue types the server links branches by, see models/issues/task_branch.go
var taskBranchPrefixes = []string{"issue", "bug", "feature", "task", "epic", "chore"}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// taskBranchName matches formatIssueBranchName in web_src/js/features/task-shortcuts.ts
func taskBranchName(index int64, title, issueType string) string {
	prefix := "issue"
	if issueType != "" && strings.Trim(issueType, "abcdefghijklmnopqrstuvwxyz") == "" {
		prefix = issueType
	}
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 48 {
		slug = slug[:48]
	}
	if slug == "" {
		return fmt.Sprintf("%s/%d", prefix, index)
	}
	return fmt.Sprintf("%s/%d-%s", prefix, index, slug)
}

// taskBranchIssue matches TaskBranchIndex in models/issues/task_branch.go, 0 means the branch names no issue
func taskBranchIssue(branch string) int64 {
	prefix, rest, ok := strings.Cut(branch, "/")
	if !ok || !slices.Contains(taskBranchPrefixes, strings.ToLower(prefix)) {
		return 0
	}
	number, _, _ := strings.Cut(rest, "-")
	index, err := strconv.ParseInt(number, 10, 64)
	if err != nil || index < 1 || strconv.FormatInt(index, 10) != number {
		return 0
	}
	return index
}

func startCommand() *cli.Command {
	return &cli.Command{
		Name:      "start",
		Usage:     "Create or switch to the branch linked to an issue",
		ArgsUsage: "ISSUE",
		Description: "Creates the branch the server links to the issue, named like bug/12-fix-login, from the default branch. " +
			"If a linked branch already exists here or on the remote, switches to it instead.",
		Flags: []cli.Flag{&cli.StringFlag{Name: "base", Usage: "branch to start from, defaults to the repository's default branch"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, repo, err := clientAndRepo(ctx)
			if err != nil {
				return err
			}
			if repo.Remote == "" {
				return usageErrorf("run start inside a clone of %s, it creates a local branch", repo)
			}
			n, err := numberArg(cmd, "issue")
			if err != nil {
				return err
			}
			var i issue
			if err := c.get(ctx, repo.path("/issues/%d", n), &i); err != nil {
				return describe(err, fmt.Sprintf("issue %s#%d", repo, n))
			}
			if i.PullRequest != nil {
				return usageErrorf("#%d is a pull request. Use `%s pr checkout %d`", n, name, n)
			}
			if i.State == "closed" {
				terminal.Statusf("Note: #%d is closed\n", n)
			}

			if branch, err := existingTaskBranch(ctx, repo.Remote, n); err != nil {
				return err
			} else if branch != "" {
				if _, err := git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
					return gitInteractive(ctx, "switch", branch)
				}
				if err := gitInteractive(ctx, "fetch", repo.Remote, branch); err != nil {
					return err
				}
				return gitInteractive(ctx, "switch", "--track", "-c", branch, repo.Remote+"/"+branch)
			}

			base := cmd.String("base")
			if base == "" {
				if base, err = defaultBranch(ctx, c, repo); err != nil {
					return err
				}
			}
			if err := gitInteractive(ctx, "fetch", repo.Remote, base); err != nil {
				return err
			}
			branch := taskBranchName(i.Number, i.Title, i.IssueType)
			if err := gitInteractive(ctx, "switch", "--no-track", "-c", branch, repo.Remote+"/"+base); err != nil {
				return err
			}
			terminal.Statusf("Started #%d on %s from %s/%s. Push with `git push -u %s %s`\n", n, branch, repo.Remote, base, repo.Remote, branch)
			return nil
		},
	}
}

// existingTaskBranch finds a branch already linked to the issue, locally first, then on the remote
func existingTaskBranch(ctx context.Context, remoteName string, index int64) (string, error) {
	out, err := git(ctx, "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if err != nil {
		return "", err
	}
	for b := range strings.SplitSeq(out, "\n") {
		if taskBranchIssue(b) == index {
			return b, nil
		}
	}
	out, err = git(ctx, "ls-remote", "--heads", remoteName)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(out, "\n") {
		_, ref, _ := strings.Cut(line, "\t")
		if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok && taskBranchIssue(b) == index {
			return b, nil
		}
	}
	return "", nil
}

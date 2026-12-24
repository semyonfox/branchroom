// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type issue struct {
	Number      int64     `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	HTMLURL     string    `json:"html_url"`
	User        user      `json:"user"`
	Labels      []label   `json:"labels"`
	IssueType   string    `json:"issue_type"`
	Comments    int       `json:"comments"`
	UpdatedAt   time.Time `json:"updated_at"`
	PullRequest *struct{} `json:"pull_request"`
}

type label struct {
	Name string `json:"name"`
}

var limitFlag = &cli.IntFlag{Name: "limit", Aliases: []string{"L"}, Value: 30, Usage: "how many to list", Validator: func(limit int) error {
	if limit < 1 {
		return usageErrorf("--limit must be positive")
	}
	return nil
}}

func stateFlag(usage string) *cli.StringFlag {
	return &cli.StringFlag{Name: "state", Value: "open", Usage: usage, Validator: func(s string) error {
		if !slices.Contains([]string{"open", "closed", "all"}, s) {
			return usageErrorf("--state must be open, closed or all")
		}
		return nil
	}}
}

// numberArg parses the first argument as an issue or pull request number, accepting "#12"
func numberArg(cmd *cli.Command, what string) (int64, error) {
	arg := strings.TrimPrefix(cmd.Args().First(), "#")
	if arg == "" {
		return 0, usageErrorf("give the %s number, e.g. `%s 12`", what, cmd.FullName())
	}
	n, err := strconv.ParseInt(arg, 10, 64)
	if err != nil || n < 1 {
		return 0, usageErrorf("%q is not a %s number", cmd.Args().First(), what)
	}
	return n, nil
}

func issueCommand() *cli.Command {
	return &cli.Command{
		Name:  "issue",
		Usage: "List, view, create and close issues",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List issues in the repository",
				Flags: []cli.Flag{stateFlag("open, closed or all"), limitFlag, jsonFlag},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					q := url.Values{"type": {"issues"}, "state": {cmd.String("state")}, "limit": {strconv.Itoa(cmd.Int("limit"))}}
					raw, err := c.list(ctx, repo.path("/issues?%s", q.Encode()), "", cmd.Int("limit"))
					if err != nil {
						return describe(err, "issues of "+repo.String())
					}
					if cmd.Bool("json") {
						return printRawJSON(raw)
					}
					var issues []issue
					if err := json.Unmarshal(raw, &issues); err != nil {
						return err
					}
					if len(issues) == 0 {
						terminal.Statusf("No %s issues in %s\n", cmd.String("state"), repo)
					}
					for _, i := range issues {
						terminal.Printf("#%d\t%s\t%s\t%s\n", i.Number, i.State, i.Title, labelNames(i.Labels))
					}
					return nil
				},
			},
			{
				Name:      "view",
				Usage:     "Show an issue",
				ArgsUsage: "NUMBER",
				Flags:     []cli.Flag{jsonFlag},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					n, err := numberArg(cmd, "issue")
					if err != nil {
						return err
					}
					var raw json.Value
					if err := c.get(ctx, repo.path("/issues/%d", n), &raw); err != nil {
						return describe(err, fmt.Sprintf("issue %s#%d", repo, n))
					}
					if cmd.Bool("json") {
						return printRawJSON(raw)
					}
					var i issue
					if err := json.Unmarshal(raw, &i); err != nil {
						return err
					}
					terminal.Printf("#%d %s\n%s by %s, updated %s", i.Number, i.Title, i.State, i.User.Login, i.UpdatedAt.Format(time.DateOnly))
					if i.IssueType != "" {
						terminal.Printf(", %s", i.IssueType)
					}
					if len(i.Labels) > 0 {
						terminal.Printf(", %s", labelNames(i.Labels))
					}
					terminal.Printf("\n%s\n", i.HTMLURL)
					if i.Body != "" {
						terminal.Printf("\n%s\n", i.Body)
					}
					return nil
				},
			},
			{
				Name:  "create",
				Usage: "Open an issue",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Required: true},
					&cli.StringFlag{Name: "body", Aliases: []string{"b"}},
					&cli.StringFlag{Name: "body-file", Aliases: []string{"F"}, Usage: "read the body from a file, - for standard input"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					body, err := bodyFrom(cmd)
					if err != nil {
						return err
					}
					var i issue
					if err := c.send(ctx, http.MethodPost, repo.path("/issues"), map[string]string{"title": cmd.String("title"), "body": body}, &i); err != nil {
						return describe(err, "creating an issue in "+repo.String())
					}
					terminal.Printf("%s\n", i.HTMLURL)
					return nil
				},
			},
			{
				Name:      "close",
				Usage:     "Close an issue",
				ArgsUsage: "NUMBER",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "comment", Aliases: []string{"c"}, Usage: "leave a comment first"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					n, err := numberArg(cmd, "issue")
					if err != nil {
						return err
					}
					what := fmt.Sprintf("issue %s#%d", repo, n)
					if comment := cmd.String("comment"); comment != "" {
						if err := c.send(ctx, http.MethodPost, repo.path("/issues/%d/comments", n), map[string]string{"body": comment}, nil); err != nil {
							return describe(err, what)
						}
					}
					var i issue
					if err := c.send(ctx, http.MethodPatch, repo.path("/issues/%d", n), map[string]string{"state": "closed"}, &i); err != nil {
						return describe(err, what)
					}
					terminal.Statusf("Closed #%d %s\n", i.Number, i.Title)
					return nil
				},
			},
		},
	}
}

func clientAndRepo(ctx context.Context) (*client, repoRef, error) {
	c, err := newClient(ctx)
	if err != nil {
		return nil, repoRef{}, err
	}
	repo, err := c.repo(ctx)
	return c, repo, err
}

func bodyFrom(cmd *cli.Command) (string, error) {
	if file := cmd.String("body-file"); file != "" {
		data, err := readFileOrStdin(file)
		return string(data), err
	}
	return cmd.String("body"), nil
}

func labelNames(labels []label) string {
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		names = append(names, l.Name)
	}
	return strings.Join(names, ", ")
}

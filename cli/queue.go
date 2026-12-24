// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type queuedPull struct {
	Position   int    `json:"position"`
	State      string `json:"state"`
	Index      int64  `json:"pull_request_index"`
	BaseBranch string `json:"base_branch"`
	Enqueuer   user   `json:"enqueuer"`
}

func queueCommand() *cli.Command {
	return &cli.Command{
		Name:      "queue",
		Usage:     "Show the merge queue of a branch, in the order it will merge",
		ArgsUsage: "[BRANCH]",
		Flags:     []cli.Flag{jsonFlag},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, repo, err := clientAndRepo(ctx)
			if err != nil {
				return err
			}
			branch := cmd.Args().First()
			if branch == "" {
				if branch, err = defaultBranch(ctx, c, repo); err != nil {
					return err
				}
			}
			segments := strings.Split(branch, "/")
			for i, s := range segments {
				segments[i] = url.PathEscape(s)
			}
			raw, err := c.list(ctx, repo.path("/merge-queue/%s?limit=50", strings.Join(segments, "/")), "", 0)
			if e, ok := errors.AsType[*apiError](err); ok && e.Message == "this branch has no merge queue" {
				return &exitError{code: exitNotFound, err: fmt.Errorf("%s in %s has no merge queue, its pull requests merge directly", branch, repo)}
			} else if err != nil {
				return describe(err, fmt.Sprintf("a merge queue for %s in %s", branch, repo))
			}
			if cmd.Bool("json") {
				return printRawJSON(raw)
			}
			var entries []queuedPull
			if err := json.Unmarshal(raw, &entries); err != nil {
				return err
			}
			if len(entries) == 0 {
				terminal.Statusf("Nothing is waiting to merge into %s\n", branch)
			}
			for _, e := range entries {
				terminal.Printf("%d\t#%d\t%s\tadded by %s\n", e.Position, e.Index, strings.ReplaceAll(e.State, "_", " "), e.Enqueuer.Login)
			}
			return nil
		},
	}
}

// queueEntry fails with a 404 when the pull request is not in a merge queue
func queueEntry(ctx context.Context, c *client, repo repoRef, number int64) (*queuedPull, error) {
	entry := &queuedPull{}
	return entry, c.get(ctx, repo.path("/pulls/%d/merge-queue", number), entry)
}

func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

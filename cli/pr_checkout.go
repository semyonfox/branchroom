// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"gitea.dev/cli/internal/terminal"

	"github.com/urfave/cli/v3"
)

func prCheckout(ctx context.Context, cmd *cli.Command) error {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return err
	}
	if repo.Remote == "" {
		return usageErrorf("run checkout inside a clone of %s", repo)
	}
	n, err := numberArg(cmd, "pull request")
	if err != nil {
		return err
	}
	dir := cmd.Args().Get(1)
	if dir != "" && !cmd.Bool("worktree") {
		return usageErrorf("a directory only goes with --worktree")
	}
	var p pull
	if err := c.get(ctx, repo.path("/pulls/%d", n), &p); err != nil {
		return describe(err, fmt.Sprintf("pull request %s#%d", repo, n))
	}
	sameRepo := p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, repo.String())
	branch, ref := p.Head.Ref, "refs/heads/"+p.Head.Ref
	if !sameRepo {
		branch, ref = fmt.Sprintf("pr/%d", n), fmt.Sprintf("refs/pull/%d/head", n)
	}
	if err := gitInteractive(ctx, "fetch", repo.Remote, ref); err != nil {
		return err
	}
	if cmd.Bool("worktree") {
		return addWorktree(ctx, repo, n, branch, dir, sameRepo)
	}
	if _, err := git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if err := gitInteractive(ctx, "switch", branch); err != nil {
			return err
		}
		return gitInteractive(ctx, "merge", "--ff-only", "FETCH_HEAD")
	}
	if sameRepo {
		return gitInteractive(ctx, "switch", "--track", "-c", branch, repo.Remote+"/"+branch)
	}
	return gitInteractive(ctx, "switch", "-c", branch, "FETCH_HEAD")
}

// addWorktree leaves it to git to refuse a directory that exists or a branch checked out elsewhere
func addWorktree(ctx context.Context, repo repoRef, number int64, branch, dir string, tracked bool) error {
	if dir == "" {
		top, err := git(ctx, "rev-parse", "--show-toplevel")
		if err != nil {
			return err
		}
		dir = filepath.Join(filepath.Dir(top), fmt.Sprintf("%s-pr-%d", repo.Name, number))
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("addWorktree: %w", err)
	}
	if _, err := git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		fetched, err := git(ctx, "rev-parse", "FETCH_HEAD") // each worktree has its own FETCH_HEAD
		if err != nil {
			return err
		}
		if err := gitInteractive(ctx, "worktree", "add", dir, branch); err != nil {
			return err
		}
		if err := gitInteractive(ctx, "-C", dir, "merge", "--ff-only", fetched); err != nil {
			return err
		}
	} else {
		args := []string{"worktree", "add", "--no-track", "-b", branch, dir, "FETCH_HEAD"}
		if tracked {
			args = []string{"worktree", "add", "--track", "-b", branch, dir, repo.Remote + "/" + branch}
		}
		if err := gitInteractive(ctx, args...); err != nil {
			return err
		}
	}
	terminal.Printf("%s\n", dir)
	return nil
}

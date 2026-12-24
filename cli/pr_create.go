// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"gitea.dev/cli/internal/terminal"

	"github.com/urfave/cli/v3"
)

func prCreate(ctx context.Context, cmd *cli.Command) error {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return err
	}
	head := cmd.String("head")
	if head == "" {
		if head = currentBranch(ctx); head == "" {
			return usageErrorf("check out the branch to open a pull request for, or pass --head")
		}
		if repo.Remote != "" && !strings.HasPrefix(head, "private/") {
			if err := checkPushed(ctx, repo.Remote, head); err != nil {
				return err
			}
		}
	}
	if repo, err = c.branchRepo(ctx, repo, head); err != nil {
		return err
	}
	base := cmd.String("base")
	if base == "" {
		if base, err = defaultBranch(ctx, c, repo); err != nil {
			return err
		}
	}
	if head == base {
		return usageErrorf("%s is the target branch. Start a branch first, e.g. `%s start ISSUE`", head, name)
	}
	body, err := bodyFrom(cmd)
	if err != nil {
		return err
	}
	title, body := fillFromIssue(ctx, c, repo, head, base, cmd.String("title"), body)
	if title == "" {
		return usageErrorf("pass --title")
	}
	if cmd.Bool("draft") {
		title = draftPrefixes[0] + " " + title
	}
	var p pull
	if err := c.send(ctx, http.MethodPost, repo.path("/pulls"), map[string]string{"head": head, "base": base, "title": title, "body": body}, &p); err != nil {
		return describe(err, fmt.Sprintf("opening a pull request from %s into %s", head, base))
	}
	terminal.Printf("%s\n", p.HTMLURL)
	if cmd.String("base") != "" {
		c.sayBuildsOn(ctx, repo, p.Number, base)
	}
	if people := cmd.StringSlice("reviewer"); len(people) > 0 {
		return c.askReviewers(ctx, repo, p.Number, people)
	}
	return nil
}

// sayBuildsOn mentions the pull request this one builds on. Not knowing it doesn't matter to a pull request that is open already
func (c *client) sayBuildsOn(ctx context.Context, repo repoRef, number int64, base string) {
	var pulls []pull
	if err := c.get(ctx, repo.path("/pulls?state=open&limit=50"), &pulls); err != nil {
		return
	}
	for _, below := range pulls {
		if below.Number != number && below.Head.Ref == base && below.Head.Repo != nil && strings.EqualFold(below.Head.Repo.FullName, repo.String()) {
			terminal.Statusf("#%d builds on #%d. Merge #%d first, see `%s stack status`\n", number, below.Number, below.Number, name)
			return
		}
	}
}

func (c *client) askReviewers(ctx context.Context, repo repoRef, number int64, people []string) error {
	for i, person := range people {
		people[i] = strings.TrimPrefix(person, "@")
	}
	err := c.send(ctx, http.MethodPost, repo.path("/pulls/%d/requested_reviewers", number), map[string][]string{"reviewers": people}, nil)
	if err != nil {
		return describe(err, fmt.Sprintf("asking %s to review pull request %s#%d", strings.Join(people, ", "), repo, number))
	}
	terminal.Statusf("Asked %s to review #%d\n", strings.Join(people, ", "), number)
	return nil
}

// fillFromIssue completes the title and description from the commits and the issue the branch is linked to
func fillFromIssue(ctx context.Context, c *client, repo repoRef, head, base, title, body string) (string, string) {
	var linked issue
	if n := taskBranchIssue(head); n > 0 {
		if err := c.get(ctx, repo.path("/issues/%d", n), &linked); err != nil || linked.PullRequest != nil {
			linked = issue{} // only a branch name that looks like a task, nothing to link
		}
	}
	if title == "" {
		commits, _ := git(ctx, "rev-list", "--count", repo.Remote+"/"+base+"..HEAD")
		if commits != "1" {
			title = linked.Title
		}
	}
	if title == "" {
		title, _ = git(ctx, "log", "-1", "--format=%s")
	}
	if linked.Number > 0 && !regexp.MustCompile(fmt.Sprintf(`#%d\b`, linked.Number)).MatchString(body) {
		body = strings.TrimSpace(fmt.Sprintf("%s\n\nCloses #%d", strings.TrimSpace(body), linked.Number))
	}
	return title, body
}

// checkPushed refuses to open a pull request for commits the server does not have
func checkPushed(ctx context.Context, remoteName, branch string) error {
	local, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	out, err := git(ctx, "ls-remote", remoteName, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	remoteSHA, _, _ := strings.Cut(out, "\t")
	switch remoteSHA {
	case "":
		return usageErrorf("%s is not on the server yet. Push it with `git push -u %s %s`", branch, remoteName, branch)
	case local:
		return nil
	}
	return usageErrorf("%s on the server is at %s but you are at %s. Push with `git push %s %s` first", branch, short(remoteSHA), short(local), remoteName, branch)
}

func short(sha string) string {
	return sha[:min(len(sha), 10)]
}

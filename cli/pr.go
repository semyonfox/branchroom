// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type pull struct {
	Number  int64  `json:"number"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Merged  bool   `json:"merged"`
	HTMLURL string `json:"html_url"`
	User    user   `json:"user"`
	Head    struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type readiness struct {
	HeadSHA        string   `json:"head_sha"`
	Base           string   `json:"base"`
	Draft          bool     `json:"draft"`
	ReviewDecision string   `json:"review_decision"`
	ChecksState    string   `json:"checks_state"`
	Blockers       []string `json:"blockers"`
	Ready          bool     `json:"ready"`
	Checks         []struct {
		Context   string `json:"context"`
		Status    string `json:"status"`
		TargetURL string `json:"target_url"`
	} `json:"checks"`
}

var blockerText = map[string]string{
	"closed":                     "the pull request is closed",
	"draft":                      "it is a draft. Run `" + name + " pr ready {n}` when it is ready",
	"mergeability_checking":      "the server is still checking for conflicts. Try again in a moment",
	"conflict":                   "it conflicts with {base}. Merge or rebase {base} into the branch and push",
	"checks_failing":             "checks are failing. See `" + name + " ci list`",
	"checks_pending":             "checks are still running. Wait, or merge with --auto to merge once they pass",
	"changes_requested":          "a reviewer requested changes",
	"approvals_missing":          "it needs more approvals",
	"review_requests_pending":    "requested reviewers have not reviewed yet",
	"code_owner_reviews_missing": "code owners have not approved it",
	"branch_outdated":            "the branch is behind {base}. Update it and push",
	"protected_files_changed":    "it changes protected files",
	"dependencies_open":          "issues or pull requests it depends on are still open",
}

func describeBlocker(blocker string, number int64, base string) string {
	text, ok := blockerText[blocker]
	if !ok {
		return blocker
	}
	return strings.NewReplacer("{n}", strconv.FormatInt(number, 10), "{base}", base).Replace(text)
}

var draftPrefixes = []string{"WIP:", "[WIP]"}

func prCommand() *cli.Command {
	return &cli.Command{
		Name:  "pr",
		Usage: "Create, review and merge pull requests",
		Commands: []*cli.Command{
			{
				Name:  "create",
				Usage: "Open a pull request for the current branch",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "defaults to the last commit's subject"},
					&cli.StringFlag{Name: "body", Aliases: []string{"b"}},
					&cli.StringFlag{Name: "body-file", Aliases: []string{"F"}, Usage: "read the body from a file, - for standard input"},
					&cli.StringFlag{Name: "base", Aliases: []string{"B"}, Usage: "branch to merge into, defaults to the repository's default branch"},
					&cli.StringFlag{Name: "head", Aliases: []string{"H"}, Usage: "branch to merge from, or OWNER:BRANCH for a fork, defaults to the current branch"},
					&cli.BoolFlag{Name: "draft", Aliases: []string{"d"}},
				},
				Action: prCreate,
			},
			{
				Name:  "list",
				Usage: "List pull requests",
				Flags: []cli.Flag{stateFlag("open, closed or all"), limitFlag, jsonFlag},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					q := url.Values{"state": {cmd.String("state")}, "limit": {strconv.Itoa(cmd.Int("limit"))}}
					var raw json.Value
					if err := c.get(ctx, repo.path("/pulls?%s", q.Encode()), &raw); err != nil {
						return describe(err, "pull requests of "+repo.String())
					}
					if cmd.Bool("json") {
						return printRawJSON(raw)
					}
					var pulls []pull
					if err := json.Unmarshal(raw, &pulls); err != nil {
						return err
					}
					if len(pulls) == 0 {
						fmt.Fprintf(os.Stderr, "No %s pull requests in %s\n", cmd.String("state"), repo)
					}
					for _, p := range pulls {
						fmt.Printf("#%d\t%s\t%s\t%s -> %s\n", p.Number, pullState(p), p.Title, p.Head.Ref, p.Base.Ref)
					}
					return nil
				},
			},
			{
				Name:      "view",
				Usage:     "Show a pull request, its checks and what blocks merging",
				ArgsUsage: "[NUMBER]",
				Flags:     []cli.Flag{jsonFlag},
				Action:    prView,
			},
			{
				Name:      "diff",
				Usage:     "Print a pull request's diff",
				ArgsUsage: "[NUMBER]",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, n, err := pullArg(ctx, cmd)
					if err != nil {
						return err
					}
					resp, err := c.do(ctx, http.MethodGet, repo.path("/pulls/%d.diff", n), nil, nil)
					if err != nil {
						return describe(err, fmt.Sprintf("pull request %s#%d", repo, n))
					}
					defer resp.Body.Close()
					_, err = io.Copy(os.Stdout, resp.Body)
					return err
				},
			},
			{
				Name:      "checkout",
				Usage:     "Check out a pull request's branch",
				ArgsUsage: "NUMBER",
				Action:    prCheckout,
			},
			{
				Name:      "ready",
				Usage:     "Mark a draft pull request as ready for review",
				ArgsUsage: "[NUMBER]",
				Action:    prReady,
			},
			{
				Name:      "merge",
				Usage:     "Merge a pull request at the head you reviewed",
				ArgsUsage: "[NUMBER]",
				Description: "Sends the head commit you reviewed and the target branch, so the server refuses the merge if either changed. " +
					"The reviewed head is --head, or your local commit when the pull request's branch is checked out, or the head the server reports now.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "style", Aliases: []string{"s"}, Usage: "merge, rebase, rebase-merge, squash or fast-forward-only, defaults to the repository's setting"},
					&cli.StringFlag{Name: "head", Usage: "the head commit you reviewed"},
					&cli.StringFlag{Name: "base", Usage: "the target branch you expect"},
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "merge commit title"},
					&cli.BoolFlag{Name: "auto", Usage: "merge once required checks and approvals pass"},
					&cli.BoolFlag{Name: "delete-branch", Aliases: []string{"D"}, Usage: "delete the branch after merging"},
				},
				Action: prMerge,
			},
		},
	}
}

func pullState(p pull) string {
	switch {
	case p.Merged:
		return "merged"
	case p.Draft && p.State == "open":
		return "draft"
	}
	return p.State
}

// pullArg resolves the pull request from the argument or the current branch
func pullArg(ctx context.Context, cmd *cli.Command) (*client, repoRef, int64, error) {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return nil, repoRef{}, 0, err
	}
	if cmd.Args().Present() {
		n, err := numberArg(cmd, "pull request")
		return c, repo, n, err
	}
	branch := currentBranch(ctx)
	if branch == "" {
		return nil, repoRef{}, 0, usageErrorf("give the pull request number, no branch is checked out")
	}
	var pulls []pull
	if err := c.get(ctx, repo.path("/pulls?state=open&limit=50"), &pulls); err != nil {
		return nil, repoRef{}, 0, describe(err, "pull requests of "+repo.String())
	}
	for _, p := range pulls {
		if p.Head.Ref == branch && p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, repo.String()) {
			return c, repo, p.Number, nil
		}
	}
	return nil, repoRef{}, 0, &exitError{code: exitNotFound, err: fmt.Errorf("no open pull request for branch %s. Create one with `%s pr create`", branch, name)}
}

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
		if repo.Remote != "" {
			if err := checkPushed(ctx, repo.Remote, head); err != nil {
				return err
			}
		}
	}
	base := cmd.String("base")
	if base == "" {
		var r struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := c.get(ctx, repo.path(""), &r); err != nil {
			return describe(err, "repository "+repo.String())
		}
		base = r.DefaultBranch
	}
	if head == base {
		return usageErrorf("%s is the target branch. Start a branch first, e.g. `%s start ISSUE`", head, name)
	}
	title := cmd.String("title")
	if title == "" {
		if title, err = git(ctx, "log", "-1", "--format=%s"); err != nil || title == "" {
			return usageErrorf("pass --title")
		}
	}
	if cmd.Bool("draft") {
		title = draftPrefixes[0] + " " + title
	}
	body, err := bodyFrom(cmd)
	if err != nil {
		return err
	}
	var p pull
	if err := c.send(ctx, http.MethodPost, repo.path("/pulls"), map[string]string{"head": head, "base": base, "title": title, "body": body}, &p); err != nil {
		return describe(err, fmt.Sprintf("opening a pull request from %s into %s", head, base))
	}
	fmt.Println(p.HTMLURL)
	return nil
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

func prView(ctx context.Context, cmd *cli.Command) error {
	c, repo, n, err := pullArg(ctx, cmd)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("pull request %s#%d", repo, n)
	var raw, rawReadiness json.Value
	if err := c.get(ctx, repo.path("/pulls/%d", n), &raw); err != nil {
		return describe(err, what)
	}
	if err := c.get(ctx, repo.path("/pulls/%d/readiness", n), &rawReadiness); err != nil {
		return describe(err, what)
	}
	if cmd.Bool("json") {
		return printJSON(map[string]json.Value{"pull_request": raw, "readiness": rawReadiness})
	}
	var p pull
	var r readiness
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	if err := json.Unmarshal(rawReadiness, &r); err != nil {
		return err
	}
	fmt.Printf("#%d %s\n%s by %s, %s -> %s at %s\n%s\n", p.Number, p.Title, pullState(p), p.User.Login, p.Head.Ref, p.Base.Ref, short(r.HeadSHA), p.HTMLURL)
	if p.Body != "" {
		fmt.Printf("\n%s\n", p.Body)
	}
	if len(r.Checks) > 0 {
		fmt.Printf("\nChecks: %s\n", r.ChecksState)
		for _, check := range r.Checks {
			fmt.Printf("  %s\t%s\t%s\n", check.Status, check.Context, c.absolute(check.TargetURL))
		}
	}
	if r.ReviewDecision != "" {
		fmt.Printf("\nReview: %s\n", strings.ReplaceAll(r.ReviewDecision, "_", " "))
	}
	if p.State == "open" {
		printReadiness(p.Number, r)
	}
	return nil
}

func printReadiness(number int64, r readiness) {
	if r.Ready {
		fmt.Printf("\nReady to merge: `%s pr merge %d --head %s`\n", name, number, r.HeadSHA)
		return
	}
	fmt.Println("\nNot ready to merge:")
	for _, b := range r.Blockers {
		fmt.Printf("  - %s\n", describeBlocker(b, number, r.Base))
	}
}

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

func prReady(ctx context.Context, cmd *cli.Command) error {
	c, repo, n, err := pullArg(ctx, cmd)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("pull request %s#%d", repo, n)
	var p pull
	if err := c.get(ctx, repo.path("/pulls/%d", n), &p); err != nil {
		return describe(err, what)
	}
	if !p.Draft {
		fmt.Fprintf(os.Stderr, "#%d is already ready for review\n", n)
		return nil
	}
	title := p.Title
	for _, prefix := range draftPrefixes {
		if len(title) >= len(prefix) && strings.EqualFold(title[:len(prefix)], prefix) {
			title = strings.TrimSpace(title[len(prefix):])
			break
		}
	}
	if err := c.send(ctx, http.MethodPatch, repo.path("/pulls/%d", n), map[string]string{"title": title}, &p); err != nil {
		return describe(err, what)
	}
	if p.Draft {
		return fmt.Errorf("the server marks drafts with a prefix this CLI does not know. Remove it from the title %q on %s", p.Title, p.HTMLURL)
	}
	fmt.Fprintf(os.Stderr, "#%d is ready for review\n", n)
	return nil
}

func prMerge(ctx context.Context, cmd *cli.Command) error {
	c, repo, n, err := pullArg(ctx, cmd)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("pull request %s#%d", repo, n)
	var p pull
	if err := c.get(ctx, repo.path("/pulls/%d", n), &p); err != nil {
		return describe(err, what)
	}
	var r readiness
	if err := c.get(ctx, repo.path("/pulls/%d/readiness", n), &r); err != nil {
		return describe(err, what)
	}

	reviewed, source := cmd.String("head"), "--head"
	if reviewed != "" && len(reviewed) < 7 {
		return usageErrorf("--head needs at least 7 characters of the commit")
	}
	if reviewed == "" && currentBranch(ctx) == p.Head.Ref && p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, repo.String()) {
		if reviewed, err = git(ctx, "rev-parse", "HEAD"); err != nil {
			return err
		}
		source = "your checkout"
	}
	if reviewed == "" {
		reviewed, source = r.HeadSHA, "the server"
	}
	if !strings.HasPrefix(r.HeadSHA, reviewed) {
		return blockedErrorf("the head of #%d is %s but %s is at %s. Review the new commits with `%s pr diff %d`, then merge again", n, short(r.HeadSHA), source, short(reviewed), name, n)
	}
	expectedBase := cmp.Or(cmd.String("base"), r.Base)
	if expectedBase != r.Base {
		return blockedErrorf("#%d now targets %s, not %s. Check it with `%s pr view %d`", n, r.Base, expectedBase, name, n)
	}
	if !r.Ready && !cmd.Bool("auto") {
		fmt.Fprintf(os.Stderr, "#%d cannot merge yet:\n", n)
		for _, b := range r.Blockers {
			fmt.Fprintf(os.Stderr, "  - %s\n", describeBlocker(b, n, r.Base))
		}
		return &exitError{code: exitBlocked, err: errors.New("not merged")}
	}

	form := map[string]any{"head_commit_id": r.HeadSHA, "expected_base": expectedBase}
	if s := cmd.String("style"); s != "" {
		form["do"] = s
	}
	if m := cmd.String("message"); m != "" {
		form["merge_title_field"] = m
	}
	if cmd.Bool("auto") {
		form["merge_when_checks_succeed"] = true
	}
	if cmd.IsSet("delete-branch") {
		form["delete_branch_after_merge"] = cmd.Bool("delete-branch")
	}
	resp, err := c.do(ctx, http.MethodPost, repo.path("/pulls/%d/merge", n), jsonBody(form), nil)
	if err != nil {
		if e, ok := errors.AsType[*apiError](err); ok && e.Status == http.StatusConflict {
			return blockedErrorf("the server refused to merge #%d: %s. Check it with `%s pr view %d`", n, e.Message, name, n)
		}
		if e, ok := errors.AsType[*apiError](err); ok && e.Message == "User not allowed to merge PR" {
			return &exitError{code: exitPermission, err: fmt.Errorf("you are not allowed to merge #%d. Ask someone who can merge into %s", n, r.Base)}
		}
		if e, ok := errors.AsType[*apiError](err); ok && e.Status == http.StatusMethodNotAllowed {
			return blockedErrorf("#%d cannot merge: %s. See `%s pr view %d`", n, e.Message, name, n)
		}
		return describe(err, what)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusCreated {
		fmt.Fprintf(os.Stderr, "#%d will merge once it is ready, or is waiting in the merge queue\n", n)
		return nil
	}
	fmt.Fprintf(os.Stderr, "Merged #%d at %s into %s\n", n, short(r.HeadSHA), r.Base)
	return nil
}

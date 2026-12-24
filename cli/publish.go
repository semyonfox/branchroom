// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type publication struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	CommitID   string `json:"commit_id"`
	Message    string `json:"message"`
	Checks     []struct {
		Context   string `json:"context"`
		Status    string `json:"status"`
		TargetURL string `json:"target_url"`
	} `json:"checks"`
	MissingChecks []string   `json:"missing_checks"`
	Blocker       string     `json:"blocker"`
	Needs         []string   `json:"needs"`
	CanPublish    bool       `json:"can_publish"`
	Published     *time.Time `json:"published_at"`
}

var publishBlockerText = map[string]string{
	"closed":        "the private pull request is closed",
	"archived":      "the public repository is archived",
	"target_moved":  "the public branch has moved on since this commit was made. Prepare a new one",
	"head_moved":    "the private branch has changed since this commit was made. Prepare a new one",
	"no_tests":      "no tests ran for it. Workflows need the merge_group event, or report a status for it",
	"tests_failed":  "tests failed for it",
	"tests_running": "its tests have not finished",
}

var publishNeedsText = map[string]string{
	"approvals":         "more approvals. Someone in the private area can approve the private pull request, and that counts",
	"changes_requested": "an answer to a reviewer who asked for changes",
	"code_owners":       "an approval from the code owners",
	"dependencies":      "the issues and pull requests it depends on to be closed",
	"draft":             "the private pull request to be ready, it is a draft",
	"github":            "GitHub to be asked, it is in charge of merging for this repository",
	"latest_push":       "a moment, the latest push is still being processed",
	"merge_permission":  "someone who may merge into it has to publish",
	"path_reviews":      "an approval from the reviewers of the changed paths",
	"protected_files":   "no changes to protected files",
	"review_requests":   "answers from the people who were asked for a review",
}

func printPublicationNeeds(p publication) {
	if len(p.Needs) == 0 {
		return
	}
	terminal.Printf("\nThe rules of %s still ask for:\n", p.Branch)
	for _, need := range p.Needs {
		terminal.Printf("  %s\n", cmp.Or(publishNeedsText[need], strings.ReplaceAll(need, "_", " ")))
	}
}

func publishCommand() *cli.Command {
	return &cli.Command{
		Name:      "publish",
		Usage:     "Publish a private pull request as one public commit",
		ArgsUsage: "[NUMBER]",
		Description: "Without a flag it shows the commit that would become public and its tests. --prepare makes that commit and starts its tests. " +
			"--commit publishes it, and only it. NUMBER is the private pull request, which defaults to the one of the current private/ branch.",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "prepare", Usage: "make the public commit and test it"},
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "with --prepare, the message everyone will see, defaults to the title"},
			&cli.StringFlag{Name: "commit", Usage: "publish this prepared commit"},
			jsonFlag,
		},
		Action: prPublish,
	}
}

// privatePullArg is pullArg for numbers of private pull requests, which have their own repository
func privatePullArg(ctx context.Context, cmd *cli.Command) (*client, repoRef, int64, error) {
	c, repo, n, err := pullArg(ctx, cmd)
	if err != nil || !cmd.Args().Present() || rootCmd(ctx).String("repo") != "" {
		return c, repo, n, err
	}
	if branch := currentBranch(ctx); strings.HasPrefix(branch, "private/") {
		if hidden, err := c.branchRepo(ctx, repo, branch); err != nil || hidden != repo {
			return c, hidden, n, err
		}
	}
	areas, err := c.privateAreas(ctx, repo)
	if err != nil {
		return nil, repoRef{}, 0, describe(err, "private areas of "+repo.String())
	}
	var found []string
	for _, area := range areas {
		if area.Kind == "branch" {
			found = append(found, area.Repository)
		}
	}
	switch len(found) {
	case 0:
		return nil, repoRef{}, 0, &exitError{code: exitNotFound, err: fmt.Errorf("you are in no private area of %s", repo)}
	case 1:
		owner, repoName, _ := strings.Cut(found[0], "/")
		return c, repoRef{Owner: owner, Name: repoName}, n, nil
	}
	return nil, repoRef{}, 0, usageErrorf("you are in several private areas of %s. Check out the private branch, or pass --repo with one of: %s", repo, strings.Join(found, ", "))
}

func prPublish(ctx context.Context, cmd *cli.Command) error {
	commit := cmd.String("commit")
	if cmd.Bool("prepare") && commit != "" {
		return usageErrorf("prepare the commit first, then publish it once its tests passed")
	}
	if cmd.IsSet("message") && !cmd.Bool("prepare") {
		return usageErrorf("--message only goes with --prepare")
	}
	if cmd.IsSet("commit") && len(commit) < 7 {
		return usageErrorf("--commit needs at least 7 characters of the commit")
	}
	c, repo, n, err := privatePullArg(ctx, cmd)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("private pull request %s#%d", repo, n)
	command := fmt.Sprintf("%s --repo %s pr publish %d", name, repo, n)
	link := repo.path("/pulls/%d/publication", n)
	var raw json.Value
	if cmd.Bool("prepare") {
		err = c.send(ctx, http.MethodPost, link, map[string]string{"message": cmd.String("message")}, &raw)
	} else {
		err = c.get(ctx, link, &raw)
	}
	if err != nil {
		return describePublish(err, what)
	}
	var p publication
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	if commit != "" {
		if !strings.HasPrefix(p.CommitID, commit) {
			return blockedErrorf("the prepared commit is %s, not %s. Look at it with `%s` first", cmp.Or(short(p.CommitID), "missing"), commit, command)
		}
		if err := c.send(ctx, http.MethodPost, link+"/publish", map[string]string{"commit_id": p.CommitID}, &raw); err != nil {
			return describePublish(err, what)
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
	}
	if cmd.Bool("json") {
		return printRawJSON(raw)
	}
	if commit != "" {
		terminal.Statusf("Published %s to %s of %s\n", short(p.CommitID), p.Branch, p.Repository)
		return nil
	}
	printPublication(c, p, command)
	return nil
}

// describePublish keeps the server's reason, which already says what to do
func describePublish(err error, what string) error {
	if e, ok := errors.AsType[*apiError](err); ok && e.Status == http.StatusBadRequest {
		return blockedErrorf("%s", e.Message)
	}
	return describe(err, what)
}

func printPublication(c *client, p publication, command string) {
	if p.CommitID == "" {
		terminal.Printf("Nothing prepared yet for %s of %s. Make the commit with `%s --prepare`. Its message would be:\n\n%s\n", p.Branch, p.Repository, command, p.Message)
		printPublicationNeeds(p)
		return
	}
	terminal.Printf("%s for %s of %s\n\n%s\n", p.CommitID, p.Branch, p.Repository, p.Message)
	if p.Published != nil {
		fmt.Println("\nPublished")
		return
	}
	if len(p.Checks)+len(p.MissingChecks) > 0 {
		fmt.Println("\nChecks:")
	}
	for _, check := range p.Checks {
		terminal.Printf("  %s\t%s\t%s\n", check.Status, check.Context, c.absolute(check.TargetURL))
	}
	for _, check := range p.MissingChecks {
		terminal.Printf("  waiting\t%s\n", check)
	}
	printPublicationNeeds(p)
	switch {
	case p.Blocker != "":
		terminal.Printf("\nNot ready to publish: %s\n", cmp.Or(publishBlockerText[p.Blocker], strings.ReplaceAll(p.Blocker, "_", " ")))
	case len(p.Needs) > 0:
	case !p.CanPublish:
		fmt.Println("\nReady. Someone with the publish role has to publish it")
	default:
		terminal.Printf("\nReady to publish: `%s --commit %s`\n", command, p.CommitID)
	}
}

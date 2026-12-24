// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/cli/internal/terminal"

	"github.com/urfave/cli/v3"
)

type privateArea struct {
	Kind          string `json:"kind"`
	FolderPath    string `json:"folder_path"`
	Repository    string `json:"repository"`
	DefaultBranch string `json:"default_branch"`
	CloneURL      string `json:"clone_url"`
	SSHURL        string `json:"ssh_url"`
}

func cloneCommand() *cli.Command {
	return &cli.Command{
		Name:      "clone",
		Usage:     "Clone a repository with the private branches and folders you were given, and let git use your sign-in for it",
		ArgsUsage: "OWNER/NAME [DIRECTORY]",
		Flags:     []cli.Flag{&cli.BoolFlag{Name: "ssh", Usage: "clone over SSH with your own key"}},
		Action:    cloneRepo,
	}
}

// cloneConfig keeps our sign-in in the clone's own config, so pushes from it work without auth setup-git.
// It also makes git say who you are on every fetch. For a public repository it otherwise never does, and then
// the server can't show your private branches.
func cloneConfig(cloneURL, serverURL string) ([]string, error) {
	u, err := url.Parse(cloneURL)
	if err != nil || !sameServer(cloneURL, serverURL) {
		return nil, fmt.Errorf("the server gives %s as the address to clone from, which is not %s. Use --ssh, or ask an administrator to fix ROOT_URL", cloneURL, serverURL)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("cloneConfig: %w", err)
	}
	server := u.Scheme + "://" + u.Host
	helper := "credential." + server + ".helper="
	return []string{
		"--config", "http." + server + ".proactiveAuth=basic",
		"--config", "lfs." + server + ".access=basic",
		"--config", helper, "--config", helper + credentialHelper(exe),
	}, nil
}

func cloneRepo(ctx context.Context, cmd *cli.Command) error {
	owner, repoName, ok := strings.Cut(cmd.Args().First(), "/")
	if !ok || owner == "" || repoName == "" || strings.Contains(repoName, "/") {
		return usageErrorf("give the repository as OWNER/NAME, e.g. `%s clone alice/demo`", name)
	}
	c, err := newClient(ctx)
	if err != nil {
		return err
	}
	repo := repoRef{Owner: owner, Name: repoName}
	var r struct {
		Name     string `json:"name"`
		CloneURL string `json:"clone_url"`
		SSHURL   string `json:"ssh_url"`
	}
	if err := c.get(ctx, repo.path(""), &r); err != nil {
		return describe(err, "repository "+repo.String())
	}
	dir := cmd.Args().Get(1)
	if dir == "" {
		dir = r.Name
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return fmt.Errorf("cloneRepo: %w", err)
	}
	args, from := []string{"clone"}, r.SSHURL
	if !cmd.Bool("ssh") {
		config, err := cloneConfig(r.CloneURL, c.host.URL)
		if err != nil {
			return err
		}
		args, from = append(args, config...), r.CloneURL
	}
	if err := gitInteractive(ctx, append(slices.Clone(args), "--", from, dir)...); err != nil {
		return err
	}
	if err := addPrivateFolders(ctx, c, repo, dir, args, cmd.Bool("ssh")); err != nil {
		return fmt.Errorf("the clone in %s is ready to use, but its private folders are incomplete: %w", dir, err)
	}
	terminal.Printf("%s\n", dir)
	return nil
}

// addPrivateFolders clones the private folders the caller may see into place
func addPrivateFolders(ctx context.Context, c *client, repo repoRef, dir string, cloneArgs []string, ssh bool) error {
	areas, err := c.privateAreas(ctx, repo)
	if err != nil {
		return err
	}
	for _, area := range areas {
		if area.Kind != "folder" {
			continue
		}
		folder := filepath.FromSlash(area.FolderPath)
		if !filepath.IsLocal(folder) {
			return fmt.Errorf("the server sent a private folder outside the repository: %s", area.FolderPath)
		}
		// first, so that no command in between can add the folder to the public repository
		if err := excludeFolder(ctx, dir, area.FolderPath); err != nil {
			return err
		}
		from := area.CloneURL
		if ssh {
			from = area.SSHURL
		}
		if err := gitInteractive(ctx, append(slices.Clone(cloneArgs), "--", from, filepath.Join(dir, folder))...); err != nil {
			return fmt.Errorf("private folder %s: %w", area.FolderPath, err)
		}
	}
	return nil
}

func excludeFolder(ctx context.Context, dir, folder string) error {
	gitDir, err := git(ctx, "-C", dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(gitDir, "info", "exclude"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "\n/%s/\n", folder)
	return errors.Join(err, f.Close())
}

func (c *client) privateAreas(ctx context.Context, repo repoRef) ([]privateArea, error) {
	var areas []privateArea
	err := c.get(ctx, repo.path("/private-areas"), &areas)
	if e, ok := errors.AsType[*apiError](err); ok && e.Status == http.StatusNotFound {
		return nil, nil // an older server
	}
	return areas, err
}

// branchRepo finds where a branch keeps its pull requests and test runs, which for a private branch isn't the public repository
func (c *client) branchRepo(ctx context.Context, repo repoRef, branch string) (repoRef, error) {
	if !strings.HasPrefix(branch, "private/") {
		return repo, nil
	}
	areas, err := c.privateAreas(ctx, repo)
	if err != nil {
		return repo, describe(err, "private areas of "+repo.String())
	}
	for _, area := range areas {
		owner, repoName, _ := strings.Cut(area.Repository, "/")
		hidden := repoRef{Owner: owner, Name: repoName}
		var b struct{}
		err := c.get(ctx, hidden.path("/branches/%s", branch), &b)
		if err == nil {
			return hidden, nil
		}
		if e, ok := errors.AsType[*apiError](err); !ok || e.Status != http.StatusNotFound {
			return repo, err
		}
	}
	return repo, nil
}

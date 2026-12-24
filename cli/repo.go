// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"

	"gitea.dev/cli/internal/terminal"
)

type repoRef struct {
	Owner, Name string
	// the matching git remote, empty outside a clone
	Remote string
}

func (r repoRef) String() string { return r.Owner + "/" + r.Name }

func (r repoRef) path(format string, args ...any) string {
	return "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name) + fmt.Sprintf(format, args...)
}

type remote struct{ name, url string }

func git(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], cmp.Or(strings.TrimSpace(stderr.String()), err.Error()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// gitInteractive runs git with the terminal attached, for commands that print progress
func gitInteractive(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	output := terminal.Filter(os.Stderr)
	defer output.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, output, output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s failed: %w", args[0], err)
	}
	return nil
}

// gitRemotes lists remotes with origin first, then upstream, then the rest by name
func gitRemotes(ctx context.Context) []remote {
	out, err := git(ctx, "remote", "-v")
	if err != nil {
		return nil
	}
	var remotes []remote
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[2] == "(fetch)" {
			remotes = append(remotes, remote{name: fields[0], url: fields[1]})
		}
	}
	rank := func(r remote) int {
		return cmp.Or(map[string]int{"origin": 1, "upstream": 2}[r.name], 3)
	}
	slices.SortStableFunc(remotes, func(a, b remote) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.name, b.name))
	})
	return remotes
}

// parseRemote splits a git remote URL into its host name and repository path.
// It accepts https://user:token@host/sub/owner/repo.git, ssh://git@host:2222/owner/repo.git and git@host:owner/repo.git
func parseRemote(raw string) (scheme, hostname, path string, ok bool) {
	if !strings.Contains(raw, "://") {
		// scp-like syntax, a colon before any slash
		hostPart, p, found := strings.Cut(raw, ":")
		if !found || strings.Contains(hostPart, "/") {
			return "", "", "", false
		}
		_, h, hasUser := strings.Cut(hostPart, "@")
		if !hasUser {
			h = hostPart
		}
		return "ssh", strings.ToLower(h), "/" + strings.TrimPrefix(p, "/"), h != ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", "", "", false
	}
	return u.Scheme, strings.ToLower(u.Hostname()), u.Path, true
}

// matchRemote returns the repository a remote URL points at on the server, if it points at that server
func matchRemote(serverURL, remoteURL string) (owner, repo string, ok bool) {
	server, err := url.Parse(serverURL)
	if err != nil {
		return "", "", false
	}
	scheme, hostname, path, ok := parseRemote(remoteURL)
	if !ok || hostname != strings.ToLower(server.Hostname()) || (scheme != "ssh" && !sameServer(remoteURL, serverURL)) {
		return "", "", false
	}
	if scheme == "http" || scheme == "https" {
		// web remotes carry the install's subpath, SSH remotes never do
		path, ok = strings.CutPrefix(path, strings.TrimSuffix(server.Path, "/")+"/")
		if !ok {
			return "", "", false
		}
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	owner, repo, ok = strings.Cut(path, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	return owner, repo, true
}

// newClient finds the server for this command: --host, then the git remotes, then the only signed in server
func newClient(ctx context.Context) (*client, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	var h *host
	if flag := rootCmd(ctx).String("host"); flag != "" {
		serverURL, err := normalizeURL(flag)
		if err != nil {
			return nil, err
		}
		h = cmp.Or(cfg.find(serverURL), &host{URL: serverURL})
	} else {
		h = hostFromRemotes(ctx, cfg)
		if h == nil && len(cfg.Hosts) == 1 {
			h = cfg.Hosts[0]
		}
	}
	if h == nil {
		if len(cfg.Hosts) > 1 {
			return nil, usageErrorf("you are signed in to several servers and no git remote points at one of them. Pass --host URL")
		}
		return nil, notLoggedIn("")
	}
	if token := cfg.envTokenFor(h.URL); token != "" {
		h = &host{URL: h.URL, User: h.User, Token: token, fromEnv: true}
	}
	if h.Token == "" {
		return nil, notLoggedIn(h.URL)
	}
	if h, err = fresh(ctx, h); err != nil {
		return nil, err
	}
	return &client{host: h, http: newHTTPClient()}, nil
}

func hostFromRemotes(ctx context.Context, cfg *config) *host {
	for _, r := range gitRemotes(ctx) {
		for _, h := range cfg.Hosts {
			if _, _, ok := matchRemote(h.URL, r.url); ok {
				return h
			}
		}
	}
	return nil
}

// repo finds the repository for this command: --repo, then the first git remote that points at the server
func (c *client) repo(ctx context.Context) (repoRef, error) {
	return c.resolveRepo(ctx, rootCmd(ctx).String("repo"))
}

func (c *client) resolveRepo(ctx context.Context, flag string) (repoRef, error) {
	for _, r := range gitRemotes(ctx) {
		owner, repo, ok := matchRemote(c.host.URL, r.url)
		if ok && (flag == "" || strings.EqualFold(owner+"/"+repo, flag)) {
			return repoRef{Owner: owner, Name: repo, Remote: r.name}, nil
		}
	}
	if flag != "" {
		owner, repo, _ := strings.Cut(flag, "/")
		return repoRef{Owner: owner, Name: repo}, nil
	}
	return repoRef{}, usageErrorf("no git remote here points at %s. Run this inside a clone of the repository, or pass --repo OWNER/NAME", c.host.URL)
}

func (c *client) GitRemote(ctx context.Context, flag string) (string, error) {
	repo, err := c.resolveRepo(ctx, flag)
	if err != nil {
		return "", err
	}
	if repo.Remote == "" {
		return "", usageErrorf("no git remote here points at %s on %s. Run this inside a clone of %s", repo, c.host.URL, repo)
	}
	return repo.Remote, nil
}

func defaultBranch(ctx context.Context, c *client, repo repoRef) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, repo.path(""), &r); err != nil {
		return "", describe(err, "repository "+repo.String())
	}
	return r.DefaultBranch, nil
}

func currentBranch(ctx context.Context) string {
	branch, err := git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return branch
}

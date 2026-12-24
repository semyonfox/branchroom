// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"
)

func authCommand() *cli.Command {
	return &cli.Command{
		Name:  "auth",
		Usage: "Sign in to a server and let git use the same token",
		Commands: []*cli.Command{
			{
				Name:  "login",
				Usage: "Store an access token for a server",
				Description: "Create a token in Settings > Applications on the server. The token is read from standard input or a prompt, " +
					"never from the command line, and stored in a file only you can read.\n\n" +
					"  echo \"$TOKEN\" | " + name + " auth login --host https://git.example.com",
				Action: authLogin,
			},
			{
				Name:   "status",
				Usage:  "Show which servers you are signed in to and whether the tokens still work",
				Flags:  []cli.Flag{jsonFlag},
				Action: authStatus,
			},
			{
				Name:   "logout",
				Usage:  "Forget the token for a server",
				Action: authLogout,
			},
			{
				Name:   "setup-git",
				Usage:  "Make git use your token for HTTPS pushes and fetches to the server",
				Action: authSetupGit,
			},
			{
				Name:      "git-credential",
				Usage:     "Git credential helper, git runs this for you after setup-git",
				ArgsUsage: "get|store|erase",
				Hidden:    true,
				Action:    authGitCredential,
			},
		},
	}
}

var jsonFlag = &cli.BoolFlag{Name: "json", Usage: "print the server's JSON"}

type user struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	IsAdmin  bool   `json:"is_admin"`
}

func readToken() (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Paste an access token: ")
		data, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("readToken: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil {
		return "", fmt.Errorf("readToken: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

func authLogin(ctx context.Context, cmd *cli.Command) error {
	flag := rootCmd(ctx).String("host")
	if flag == "" {
		return usageErrorf("pass the server, e.g. `%s auth login --host https://git.example.com`", name)
	}
	serverURL, err := normalizeURL(flag)
	if err != nil {
		return err
	}
	token, err := readToken()
	if err != nil {
		return err
	}
	if token == "" {
		return usageErrorf("no token given. Create one in Settings > Applications on %s and pipe or paste it in", serverURL)
	}
	h := &host{URL: serverURL, Token: token}
	c := &client{host: h, http: newHTTPClient()}
	var u user
	if err := c.get(ctx, "/user", &u); err != nil {
		return describe(err, "signing in")
	}
	h.User = u.Login
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	cfg.put(h)
	if err := cfg.save(); err != nil {
		return err
	}
	path, _ := configPath()
	fmt.Fprintf(os.Stderr, "Signed in to %s as %s. The token is stored in %s\n", serverURL, u.Login, path)
	fmt.Fprintf(os.Stderr, "Run `%s auth setup-git --host %s` to let git push over HTTPS with it\n", name, serverURL)
	return nil
}

func authStatus(ctx context.Context, cmd *cli.Command) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	hosts := cfg.Hosts
	if flag := rootCmd(ctx).String("host"); flag != "" || os.Getenv(envToken) != "" {
		c, err := newClient(ctx)
		if err != nil {
			return err
		}
		hosts = []*host{c.host}
	}
	if len(hosts) == 0 {
		return notLoggedIn("")
	}
	type status struct {
		Host   string `json:"host"`
		User   string `json:"user,omitempty"`
		Source string `json:"source"`
		Error  string `json:"error,omitempty"`
	}
	var out []status
	var failed error
	for _, h := range hosts {
		s := status{Host: h.URL, Source: "config"}
		if h.fromEnv {
			s.Source = envToken
		}
		var u user
		if err := (&client{host: h, http: newHTTPClient()}).get(ctx, "/user", &u); err != nil {
			s.Error, failed = err.Error(), err
		} else {
			s.User = u.Login
		}
		out = append(out, s)
	}
	if cmd.Bool("json") {
		if err := printJSON(out); err != nil {
			return err
		}
	} else {
		for _, s := range out {
			if s.Error != "" {
				fmt.Printf("%s: %s\n", s.Host, s.Error)
			} else {
				fmt.Printf("%s: signed in as %s (token from %s)\n", s.Host, s.User, s.Source)
			}
		}
	}
	if failed != nil {
		return &exitError{code: exitAuth, err: errors.New("a token does not work")}
	}
	return nil
}

func authLogout(ctx context.Context, cmd *cli.Command) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var serverURL string
	if flag := rootCmd(ctx).String("host"); flag != "" {
		if serverURL, err = normalizeURL(flag); err != nil {
			return err
		}
	} else if len(cfg.Hosts) == 1 {
		serverURL = cfg.Hosts[0].URL
	} else {
		return usageErrorf("pass the server to sign out of with --host URL")
	}
	if !cfg.remove(serverURL) {
		return notLoggedIn(serverURL)
	}
	if err := cfg.save(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Signed out of %s. The token still works until you delete it in Settings > Applications\n", serverURL)
	return nil
}

func authSetupGit(ctx context.Context, cmd *cli.Command) error {
	c, err := newClient(ctx)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("authSetupGit: %w", err)
	}
	u, _ := url.Parse(c.host.URL)
	// git matches credential.<url> on scheme and host, a path would have to match exactly
	key := "credential." + u.Scheme + "://" + u.Host + ".helper"
	helper := "!'" + strings.ReplaceAll(exe, "\\", "/") + "' auth git-credential"
	_, _ = git(ctx, "config", "--global", "--unset-all", key)
	// the empty helper stops git from also asking helpers configured for every host
	if _, err := git(ctx, "config", "--global", "--add", key, ""); err != nil {
		return err
	}
	if _, err := git(ctx, "config", "--global", "--add", key, helper); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "git now uses your %s token for %s://%s\n", name, u.Scheme, u.Host)
	return nil
}

// authGitCredential speaks git's credential helper protocol on stdin and stdout
func authGitCredential(ctx context.Context, cmd *cli.Command) error {
	if cmd.Args().First() != "get" {
		return nil // nothing to store or erase, the token lives in our config
	}
	attrs := map[string]string{}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() && scanner.Text() != "" {
		k, v, _ := strings.Cut(scanner.Text(), "=")
		attrs[k] = v
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	hosts := cfg.Hosts
	if env := os.Getenv(envHost); env != "" && os.Getenv(envToken) != "" {
		if serverURL, err := normalizeURL(env); err == nil {
			hosts = append(hosts, &host{URL: serverURL, User: name})
		}
	}
	for _, h := range hosts {
		u, err := url.Parse(h.URL)
		if err != nil || u.Scheme != attrs["protocol"] || !strings.EqualFold(u.Host, attrs["host"]) {
			continue
		}
		fmt.Printf("username=%s\npassword=%s\n", h.User, cmp.Or(cfg.envTokenFor(h.URL), h.Token))
		return nil
	}
	return nil
}

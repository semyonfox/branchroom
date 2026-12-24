// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"gitea.dev/cli/internal/terminal"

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
				Usage: "Sign in to a server through a browser, or with an access token",
				Description: "Shows a link and a code. Approve it in a browser on any device, this machine does not need one. " +
					"To use a token from Settings > Applications instead, pipe it in or pass --with-token. " +
					"A token is never read from the command line, and is stored in a file only you can read.\n\n" +
					"  " + name + " auth login --host https://git.example.com\n" +
					"  echo \"$TOKEN\" | " + name + " auth login --host https://git.example.com",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "with-token", Usage: "ask for an access token instead of opening a browser"}},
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
	data, err := readAllLimited(os.Stdin, 4096)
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
	h := &host{URL: serverURL}
	browser := !cmd.Bool("with-token") && term.IsTerminal(int(os.Stdin.Fd()))
	if browser {
		token, err := deviceLogin(ctx, serverURL)
		if errors.Is(err, errNoDeviceFlow) {
			terminal.Statusf("%s has browser sign-in for command-line clients turned off. Create a token in Settings > Applications instead\n", serverURL)
			browser = false
		} else if err != nil {
			return err
		} else {
			token.apply(h)
		}
	}
	if !browser {
		if h.Token, err = readToken(); err != nil {
			return err
		}
		if h.Token == "" {
			return usageErrorf("no token given. Create one in Settings > Applications on %s and pipe or paste it in", serverURL)
		}
	}
	c := &client{host: h, http: newHTTPClient()}
	var u user
	if err := c.get(ctx, "/user", &u); err != nil {
		return describe(err, "signing in")
	}
	h.User = u.Login
	if err := updateConfig(ctx, func(cfg *config) error { cfg.put(h); return nil }); err != nil {
		return err
	}
	path, _ := configPath()
	terminal.Statusf("Signed in to %s as %s. The sign-in is stored in %s\n", serverURL, u.Login, path)
	terminal.Statusf("Clones made with `%s clone` push with it already. For any others run `%s auth setup-git --host %s`\n", name, name, serverURL)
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
		h, err := fresh(ctx, h)
		if err == nil {
			err = (&client{host: h, http: newHTTPClient()}).get(ctx, "/user", &u)
		}
		if err != nil {
			s.Error = err.Error()
			if failed == nil {
				failed = err
			}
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
				terminal.Printf("%s: %s\n", s.Host, s.Error)
			} else {
				terminal.Printf("%s: signed in as %s (token from %s)\n", s.Host, s.User, s.Source)
			}
		}
	}
	return failed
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
	} else if len(cfg.Hosts) == 0 {
		return notLoggedIn("")
	} else if len(cfg.Hosts) == 1 {
		serverURL = cfg.Hosts[0].URL
	} else {
		return usageErrorf("pass the server to sign out of with --host URL")
	}
	if err := updateConfig(ctx, func(cfg *config) error {
		if !cfg.remove(serverURL) {
			return notLoggedIn(serverURL)
		}
		return nil
	}); err != nil {
		return err
	}
	terminal.Statusf("Signed out of %s. The access stays valid until you remove it in Settings > Applications\n", serverURL)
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
	helper := credentialHelper(exe)
	_, _ = git(ctx, "config", "--global", "--unset-all", key)
	// the empty helper stops git from also asking helpers configured for every host
	if _, err := git(ctx, "config", "--global", "--add", key, ""); err != nil {
		return err
	}
	if _, err := git(ctx, "config", "--global", "--add", key, helper); err != nil {
		return err
	}
	terminal.Statusf("git now uses your %s token for %s://%s\n", name, u.Scheme, u.Host)
	return nil
}

func credentialHelper(exe string) string {
	return "!'" + strings.ReplaceAll(exe, "\\", "/") + "' auth git-credential"
}

// authGitCredential speaks git's credential helper protocol on stdin and stdout
func authGitCredential(ctx context.Context, cmd *cli.Command) error {
	switch cmd.Args().First() {
	case "store", "erase", "capability":
		return nil
	case "get":
	default:
		return usageErrorf("expected get, store or erase")
	}
	attrs := map[string]string{}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() && scanner.Text() != "" {
		k, v, _ := strings.Cut(scanner.Text(), "=")
		attrs[k] = v
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading Git credentials: %w", err)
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
		token := cfg.envTokenFor(h.URL)
		if token == "" {
			if h, err = fresh(ctx, h); err != nil {
				return err
			}
			token = h.Token
		}
		if strings.ContainsAny(h.User+token, "\n\t") || strings.IndexFunc(h.User+token, terminal.Control) >= 0 {
			return errors.New("invalid characters in Git credentials")
		}
		fmt.Printf("username=%s\npassword=%s\n", h.User, token)
		return nil
	}
	return nil
}

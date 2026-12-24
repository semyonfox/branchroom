// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Command cearta works with a Cearta server from the terminal.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"gitea.dev/cli/stack"

	"github.com/urfave/cli/v3"
)

// name is the binary, config directory, environment variable prefix and credential helper name
const name = "cearta"

// set by the build flags
var version = "development"

func main() {
	os.Exit(run(context.Background(), os.Args))
}

func run(ctx context.Context, args []string) int {
	err := newApp().Run(ctx, args)
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	if e, ok := errors.AsType[*exitError](err); ok {
		return e.code
	}
	if e, ok := errors.AsType[*apiError](err); ok {
		return e.exitCode()
	}
	if errors.Is(err, stack.ErrBlocked) {
		return exitBlocked
	}
	return exitError1
}

func newApp() *cli.Command {
	return &cli.Command{
		Name:    name,
		Usage:   "Work with Cearta issues, pull requests, CI and releases",
		Version: version,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "host", Usage: "server URL, defaults to the one the git remote points at", Sources: cli.EnvVars(envHost)},
			&cli.StringFlag{Name: "repo", Aliases: []string{"R"}, Usage: "repository as OWNER/NAME, defaults to the git remote"},
		},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			return context.WithValue(ctx, rootKey{}, cmd), nil
		},
		OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error {
			return &exitError{code: exitUsage, err: err}
		},
		// run picks the exit code. The default would exit with git's own code when git fails
		ExitErrHandler:                  func(context.Context, *cli.Command, error) {},
		EnableShellCompletion:           true,
		ConfigureShellCompletionCommand: func(c *cli.Command) { c.Hidden = false },
		Commands: []*cli.Command{
			authCommand(),
			cloneCommand(),
			inboxCommand(),
			cloneCommand(),
			startCommand(),
			issueCommand(),
			prCommand(),
			queueCommand(),
			agentCommand(),
			ciCommand(),
			releaseCommand(),
			apiCommand(),
			versionCommand(),
			stack.Command(connect),
		},
	}
}

type rootKey struct{}

func rootCmd(ctx context.Context) *cli.Command {
	cmd, _ := ctx.Value(rootKey{}).(*cli.Command)
	return cmd
}

// connect resolves the server and token for the current directory, the way every command does
func connect(ctx context.Context) (stack.API, error) {
	c, err := newClient(ctx)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func versionCommand() *cli.Command {
	return &cli.Command{
		Name:  "version",
		Usage: "Show the CLI version and, when signed in, the server version",
		Flags: []cli.Flag{jsonFlag},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			out := struct {
				CLI    string         `json:"cli"`
				Go     string         `json:"go"`
				Server *serverVersion `json:"server,omitempty"`
				Host   string         `json:"host,omitempty"`
			}{CLI: version, Go: runtime.Version()}
			if c, err := newClient(ctx); err == nil {
				var v serverVersion
				if err := c.get(ctx, "/version", &v); err == nil {
					out.Server, out.Host = &v, c.host.URL
				}
			}
			if cmd.Bool("json") {
				return printJSON(out)
			}
			fmt.Printf("%s %s (%s)\n", name, out.CLI, out.Go)
			if out.Server != nil {
				compat, _, _ := strings.Cut(out.Server.Version, "+")
				fmt.Printf("server %s: %s, Gitea %s compatible\n", out.Host, cmp.Or(out.Server.ProductVersion, out.Server.Version), compat)
			}
			return nil
		},
	}
}

type serverVersion struct {
	Version        string `json:"version"`
	ProductVersion string `json:"product_version,omitempty"`
}

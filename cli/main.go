// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Command cearta works with a Cearta server from the terminal.
package main

import (
	"cmp"
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/cli/internal/terminal"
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
	terminal.Statusf("error: %v\n", err)
	if e, ok := errors.AsType[*exitError](err); ok {
		return e.code
	}
	if e, ok := errors.AsType[*apiError](err); ok {
		return e.exitCode()
	}
	if errors.Is(err, stack.ErrUsage) {
		return exitUsage
	}
	if errors.Is(err, stack.ErrBlocked) {
		return exitBlocked
	}
	return exitError1
}

func newApp() *cli.Command {
	app := &cli.Command{
		Name:    name,
		Usage:   "Work with Cearta issues, pull requests, CI and releases",
		Version: version,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "host", Usage: "server URL, defaults to the one the git remote points at", Sources: cli.EnvVars(envHost)},
			&cli.StringFlag{Name: "repo", Aliases: []string{"R"}, Usage: "repository as OWNER/NAME, defaults to the git remote"},
		},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			if cmd.IsSet("repo") {
				owner, repo, ok := strings.Cut(cmd.String("repo"), "/")
				if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
					return ctx, usageErrorf("--repo must look like OWNER/NAME")
				}
			}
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
	_ = app.Walk(func(cmd *cli.Command) error {
		cmd.OnUsageError = app.OnUsageError
		if cmd.Action == nil {
			cmd.Action = func(_ context.Context, cmd *cli.Command) error {
				if cmd.Args().Present() {
					return usageErrorf("unknown command %q. Run `%s --help`", cmd.Args().First(), cmd.FullName())
				}
				return cli.ShowSubcommandHelp(cmd)
			}
		} else {
			cmd.Before = checkArguments
		}
		return nil
	})
	return app
}

func checkArguments(ctx context.Context, cmd *cli.Command) (context.Context, error) {
	// ArgsUsage uses brackets for optional arguments and ... for a repeated final argument
	args := strings.Fields(cmd.ArgsUsage)
	minArgs, maxArgs := len(args), len(args)
	if optional := slices.IndexFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "[") }); optional >= 0 {
		minArgs = optional
	}
	if strings.Contains(cmd.ArgsUsage, "...") {
		maxArgs = -1
	}
	if n := cmd.Args().Len(); n < minArgs || (maxArgs >= 0 && n > maxArgs) {
		return ctx, usageErrorf("usage: %s", strings.TrimSpace(cmd.FullName()+" "+cmd.ArgsUsage))
	}
	switch cmd.Name {
	case "create":
		for _, flag := range []string{"body", "notes"} {
			if cmd.IsSet(flag) && cmd.IsSet(flag+"-file") {
				return ctx, usageErrorf("choose either --%s or --%s-file", flag, flag)
			}
		}
	case "checkout":
		if cmd.Args().Len() > 1 && !cmd.Bool("worktree") {
			return ctx, usageErrorf("a directory only goes with --worktree")
		}
	case "list":
		if cmd.IsSet("all") && cmd.Bool("all") && cmd.IsSet("branch") {
			return ctx, usageErrorf("choose either --all or --branch")
		}
	case "logs":
		if cmd.Args().Present() {
			if id, err := strconv.ParseInt(cmd.Args().First(), 10, 64); err != nil || id < 1 {
				return ctx, usageErrorf("give a positive run ID from `%s ci list`", name)
			}
		}
	case "merge":
		if style := cmd.String("style"); style != "" && !slices.Contains([]string{"merge", "rebase", "rebase-merge", "squash", "fast-forward-only"}, style) {
			return ctx, usageErrorf("unknown merge style %q", style)
		}
		if cmd.FullName() == name+" pr merge" && cmd.IsSet("head") && len(cmd.String("head")) < 7 {
			return ctx, usageErrorf("--head needs at least 7 characters of the commit")
		}
	}
	if cmd.Args().Present() && (strings.Trim(args[0], "[]") == "NUMBER" || args[0] == "ISSUE") {
		_, err := numberArg(cmd, "issue or pull request")
		return ctx, err
	}
	return ctx, nil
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
				if err := c.get(ctx, "/version", &v); err != nil {
					return describe(err, "server version")
				}
				out.Server, out.Host = &v, c.host.URL
			} else if e, ok := errors.AsType[*exitError](err); !ok || e.code != exitAuth {
				return err
			}
			if cmd.Bool("json") {
				return printJSON(out)
			}
			terminal.Printf("%s %s (%s)\n", name, out.CLI, out.Go)
			if out.Server != nil {
				compat, _, _ := strings.Cut(out.Server.Version, "+")
				terminal.Printf("server %s: %s, Gitea %s compatible\n", out.Host, cmp.Or(out.Server.ProductVersion, out.Server.Version), compat)
			}
			return nil
		},
	}
}

type serverVersion struct {
	Version        string `json:"version"`
	ProductVersion string `json:"product_version,omitempty"`
}

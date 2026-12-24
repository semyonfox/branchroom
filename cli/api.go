// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"gitea.dev/cli/internal/terminal"

	"github.com/urfave/cli/v3"
	"golang.org/x/net/http/httpguts"
)

func apiCommand() *cli.Command {
	return &cli.Command{
		Name:      "api",
		Usage:     "Send a request to the REST API with your token",
		ArgsUsage: "PATH",
		Description: "PATH is relative to /api/v1, and {owner} and {repo} are filled in from the git remote.\n\n" +
			"  " + name + " api /repos/{owner}/{repo}/branches\n" +
			"  " + name + " api -X PATCH /repos/{owner}/{repo}/issues/3 -d '{\"state\":\"open\"}'",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "method", Aliases: []string{"X"}, Value: http.MethodGet},
			&cli.StringFlag{Name: "data", Aliases: []string{"d"}, Usage: "request body"},
			&cli.StringFlag{Name: "input", Usage: "read the request body from a file, - for standard input"},
			&cli.StringSliceFlag{Name: "header", Aliases: []string{"H"}, Usage: "extra header as 'Name: value'"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			path := cmd.Args().First()
			if path == "" {
				return usageErrorf("give the API path, e.g. `%s api /user`", name)
			}
			if cmd.IsSet("data") && cmd.IsSet("input") {
				return usageErrorf("choose either --data or --input")
			}
			if !httpguts.ValidHeaderFieldName(cmd.String("method")) {
				return usageErrorf("invalid HTTP method")
			}
			header := http.Header{}
			for _, h := range cmd.StringSlice("header") {
				k, v, ok := strings.Cut(h, ":")
				if !ok || !httpguts.ValidHeaderFieldName(strings.TrimSpace(k)) || !httpguts.ValidHeaderFieldValue(v) {
					return usageErrorf("--header must look like 'Name: value'")
				}
				header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
			}
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			if strings.Contains(path, "{owner}") || strings.Contains(path, "{repo}") {
				repo, err := c.repo(ctx)
				if err != nil {
					return err
				}
				path = strings.NewReplacer("{owner}", repo.Owner, "{repo}", repo.Name).Replace(path)
			}
			if !strings.HasPrefix(path, "/") {
				path = "/" + path
			}
			var body io.Reader
			if d := cmd.String("data"); d != "" {
				body = strings.NewReader(d)
			} else if f := cmd.String("input"); f != "" {
				data, err := readFileOrStdin(f)
				if err != nil {
					return err
				}
				body = strings.NewReader(string(data))
			}
			resp, err := c.do(ctx, strings.ToUpper(cmd.String("method")), path, body, header)
			if err != nil {
				if e, ok := errors.AsType[*apiError](err); ok {
					if len(e.Body) > 0 && !bytes.HasSuffix(e.Body, []byte("\n")) {
						e.Body = append(e.Body, '\n')
					}
					_ = terminal.Copy(bytes.NewReader(e.Body), true)
				}
				return err
			}
			defer resp.Body.Close()
			err = terminal.Copy(resp.Body, true)
			return err
		},
	}
}

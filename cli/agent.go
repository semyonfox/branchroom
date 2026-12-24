// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type agentRun struct {
	ID          int64  `json:"id"`
	Agent       *user  `json:"agent"`
	Status      string `json:"status"`
	Attempt     int    `json:"attempt"`
	Message     string `json:"message"`
	ActionRunID int64  `json:"action_run_id"`
}

func (r agentRun) name() string {
	if r.Agent == nil { // the account was deleted
		return "unknown agent"
	}
	return r.Agent.Login
}

func (r agentRun) active() bool {
	return r.Status == "queued" || r.Status == "working" || r.Status == "needs_input"
}

func agentCommand() *cli.Command {
	return &cli.Command{
		Name:  "agent",
		Usage: "See and stop the agents working on an issue",
		Description: "Assigning an issue to a connected agent starts it, for example with " +
			"`" + name + " api -X PATCH /repos/{owner}/{repo}/issues/42 -d '{\"assignees\":[\"helper\"]}'`.",
		Commands: []*cli.Command{
			{
				Name: "list", Usage: "List the agent runs of an issue", ArgsUsage: "ISSUE",
				Flags: []cli.Flag{jsonFlag},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					_, _, n, raw, runs, err := agentRuns(ctx, cmd)
					if err != nil {
						return err
					}
					if cmd.Bool("json") {
						return printRawJSON(raw)
					}
					if len(runs) == 0 {
						terminal.Statusf("No agent has worked on #%d\n", n)
					}
					for _, r := range runs {
						terminal.Printf("%s\t%s\tattempt %d\t%s\n", r.name(), strings.ReplaceAll(r.Status, "_", " "), r.Attempt, r.Message)
					}
					return nil
				},
			},
			{
				Name: "stop", Usage: "Stop the agents on an issue, their tokens and their workflow runs", ArgsUsage: "ISSUE",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return eachAgentRun(ctx, cmd, "cancel", "Stopped", agentRun.active)
				},
			},
			{
				Name: "retry", Usage: "Start the finished agents on an issue again", ArgsUsage: "ISSUE",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return eachAgentRun(ctx, cmd, "retry", "Started", func(r agentRun) bool { return !r.active() || r.Status == "needs_input" })
				},
			},
		},
	}
}

func agentRuns(ctx context.Context, cmd *cli.Command) (*client, repoRef, int64, json.Value, []agentRun, error) {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return nil, repo, 0, nil, nil, err
	}
	n, err := numberArg(cmd, "issue")
	if err != nil {
		return nil, repo, 0, nil, nil, err
	}
	var raw json.Value
	if err := c.get(ctx, repo.path("/issues/%d/agent_runs", n), &raw); err != nil {
		return nil, repo, n, nil, nil, describe(err, fmt.Sprintf("issue %s#%d", repo, n))
	}
	var runs []agentRun
	err = json.Unmarshal(raw, &runs)
	return c, repo, n, raw, runs, err
}

func eachAgentRun(ctx context.Context, cmd *cli.Command, action, done string, applies func(agentRun) bool) error {
	c, repo, n, _, runs, err := agentRuns(ctx, cmd)
	if err != nil {
		return err
	}
	count := 0
	var failed []error // one agent that can't start must not keep the others from starting
	for _, r := range runs {
		if !applies(r) {
			continue
		}
		if err := c.send(ctx, http.MethodPost, repo.path("/issues/%d/agent_runs/%d/%s", n, r.ID, action), nil, nil); err != nil {
			failed = append(failed, describe(err, fmt.Sprintf("the run of %s on #%d", r.name(), n)))
			continue
		}
		terminal.Statusf("%s %s on #%d\n", done, r.name(), n)
		count++
	}
	if len(failed) != 0 {
		return errors.Join(failed...)
	}
	if count == 0 {
		return blockedErrorf("no agent on #%d to %s", n, action)
	}
	return nil
}

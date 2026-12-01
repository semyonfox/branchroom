// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	actions_service "gitea.dev/services/actions"

	"github.com/urfave/cli/v3"
)

const envManifestPath = actions_service.EnvironmentManifestPath

// NewEnvCommand pulls environment values for people, agents and servers outside CI
func NewEnvCommand() *cli.Command {
	flags := []cli.Flag{
		&cli.StringFlag{Name: "url", Sources: cli.EnvVars("BRANCHROOM_URL"), Usage: "Branchroom address, like https://git.example.com"},
		&cli.StringFlag{Name: "token", Sources: cli.EnvVars("BRANCHROOM_TOKEN"), Usage: "access token, or an environment token starting with bre_"},
		&cli.StringFlag{Name: "repo", Usage: "owner/name, read from the origin remote when left out"},
		&cli.StringFlag{Name: "env", Aliases: []string{"e"}, Sources: cli.EnvVars("BRANCHROOM_ENV"), Usage: "environment name, not needed with an environment token"},
		&cli.BoolFlag{Name: "allow-missing", Usage: "carry on when " + envManifestPath + " names a value the environment lacks"},
	}
	return &cli.Command{
		Name:  "env",
		Usage: "Use a repository's environment values without keeping them in Git",
		Description: `Values live encrypted on the server. Pull them into an ignored file, or run a command with them,
and pull again whenever the file is gone. ` + envManifestPath + ` can list the names each environment needs.`,
		Commands: []*cli.Command{
			{
				Name:      "pull",
				Usage:     "Write the values to a file only you can read",
				ArgsUsage: " ",
				Flags: append(slices.Clone(flags),
					&cli.StringFlag{Name: "out", Aliases: []string{"o"}, Value: ".env", Usage: "file to write, - for stdout"},
					&cli.StringFlag{Name: "format", Value: "dotenv", Usage: "dotenv, shell or json"},
				),
				Action: runEnvPull,
			},
			{
				Name:      "run",
				Usage:     "Run a command with the values in its environment, writing nothing to disk",
				ArgsUsage: "-- command [args...]",
				Flags:     flags,
				Action:    runEnvRun,
			},
			{
				Name:   "check",
				Usage:  "Report names " + envManifestPath + " lists that the environment lacks",
				Flags:  flags,
				Action: runEnvCheck,
			},
		},
	}
}

type envClient struct {
	baseURL, token, repo, env string
	http                      *http.Client
}

func newEnvClient(c *cli.Command) (*envClient, error) {
	client := &envClient{
		baseURL: strings.TrimSuffix(c.String("url"), "/"),
		token:   c.String("token"),
		repo:    c.String("repo"),
		env:     c.String("env"),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
	if client.baseURL == "" || client.token == "" {
		return nil, errors.New("set --url and --token, or BRANCHROOM_URL and BRANCHROOM_TOKEN")
	}
	if client.isEnvironmentToken() {
		return client, nil
	}
	if client.env == "" {
		return nil, errors.New("name the environment with --env, or use an environment token")
	}
	if client.repo == "" {
		out, err := exec.Command("git", "remote", "get-url", "origin").Output()
		if err != nil {
			return nil, errors.New("pass --repo owner/name, there is no origin remote to read it from")
		}
		if client.repo, err = repoFromRemote(strings.TrimSpace(string(out))); err != nil {
			return nil, err
		}
	}
	return client, nil
}

func (c *envClient) isEnvironmentToken() bool {
	return strings.HasPrefix(c.token, "bre_")
}

// repoFromRemote reads owner/name from an HTTPS, ssh:// or scp-like remote
func repoFromRemote(remote string) (string, error) {
	path := remote
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" {
		path = u.Path
	} else if _, after, ok := strings.Cut(remote, ":"); ok {
		path = after
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(path, ".git"), "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] == "" || parts[len(parts)-1] == "" {
		return "", fmt.Errorf("can't read owner/name from remote %q, pass --repo", remote)
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1], nil
}

// values reads the decrypted values, or with namesOnly just which names are set, so nothing secret leaves the server.
// an environment token can only read values
func (c *envClient) values(ctx context.Context, namesOnly bool) (*api.EnvironmentValues, error) {
	if namesOnly && !c.isEnvironmentToken() {
		env := &api.Environment{}
		if err := c.get(ctx, fmt.Sprintf("%s/api/v1/repos/%s/environments/%s", c.baseURL, c.repo, url.PathEscape(c.env)), env); err != nil {
			return nil, err
		}
		names := &api.EnvironmentValues{Environment: env.Name, Revision: env.Revision, Values: map[string]string{}}
		for _, v := range env.Values {
			names.Values[v.Name] = ""
		}
		return names, nil
	}
	endpoint := c.baseURL + "/api/env/values"
	if !c.isEnvironmentToken() {
		endpoint = fmt.Sprintf("%s/api/v1/repos/%s/environments/%s/values", c.baseURL, c.repo, url.PathEscape(c.env))
	}
	values := &api.EnvironmentValues{}
	return values, c.get(ctx, endpoint, values)
}

func (c *envClient) get(ctx context.Context, endpoint string, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var apiErr struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &apiErr)
		return fmt.Errorf("the server answered %s: %s", resp.Status, apiErr.Message)
	}
	if err := json.Unmarshal(body, result); err != nil {
		return fmt.Errorf("unexpected answer from the server: %w", err)
	}
	return nil
}

// fetchChecked pulls the values and holds them against the manifest, if the repository has one
func fetchChecked(ctx context.Context, c *cli.Command, namesOnly bool) (*api.EnvironmentValues, error) {
	client, err := newEnvClient(c)
	if err != nil {
		return nil, err
	}
	values, err := client.values(ctx, namesOnly)
	if err != nil {
		return nil, err
	}
	manifest, err := os.ReadFile(filepath.Join(gitTopLevel(), envManifestPath))
	if errors.Is(err, os.ErrNotExist) {
		return values, nil
	} else if err != nil {
		return nil, err
	}
	missing, err := actions_service.MissingFromManifest(manifest, values.Environment, slices.Collect(maps.Keys(values.Values)))
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		msg := fmt.Sprintf("%s lacks %s, which %s lists", values.Environment, strings.Join(missing, ", "), envManifestPath)
		if !c.Bool("allow-missing") {
			return nil, errors.New(msg)
		}
		_, _ = fmt.Fprintln(os.Stderr, "warning: "+msg)
	}
	return values, nil
}

func gitTopLevel() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "."
	}
	return strings.TrimSpace(string(out))
}

func runEnvPull(ctx context.Context, c *cli.Command) error {
	values, err := fetchChecked(ctx, c, false)
	if err != nil {
		return err
	}
	var content []byte
	switch format := c.String("format"); format {
	case "json":
		if content, err = json.MarshalIndent(values.Values, "", "  "); err != nil {
			return err
		}
	case "dotenv", "shell":
		content = []byte(actions_service.FormatEnvironmentValues(format, values.Values))
	default:
		return fmt.Errorf("format must be dotenv, shell or json, not %q", format)
	}
	out := c.String("out")
	if out == "-" {
		_, err := os.Stdout.Write(content)
		return err
	}
	if err := writePrivateFile(out, content); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stderr, "wrote %d values of %s revision %d to %s\n", len(values.Values), values.Environment, values.Revision, out)
	if exec.Command("git", "check-ignore", "-q", out).Run() != nil {
		_, _ = fmt.Fprintf(os.Stderr, "warning: Git does not ignore %s, add it to .gitignore before committing\n", out)
	}
	return nil
}

// writePrivateFile replaces the file in one step, so a reader never sees half of it and others never can
func writePrivateFile(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".env-pull-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func runEnvRun(ctx context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) == 0 {
		return errors.New("name the command to run after --")
	}
	values, err := fetchChecked(ctx, c, false)
	if err != nil {
		return err
	}
	// same process group as the shell, so Ctrl+C and terminal input reach the command like they would without us
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	for name, value := range values.Values {
		cmd.Env = append(cmd.Env, name+"="+value) // later entries win, so the environment's values override the shell's
	}
	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return cli.Exit("", exitErr.ExitCode())
		}
		return err
	}
	return nil
}

func runEnvCheck(ctx context.Context, c *cli.Command) error {
	if _, err := fetchChecked(ctx, c, true); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(os.Stderr, "every name "+envManifestPath+" lists is set")
	return nil
}

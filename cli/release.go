// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"time"

	"gitea.dev/cli/internal/terminal"
	"gitea.dev/modules/json"

	"github.com/urfave/cli/v3"
)

type release struct {
	ID          int64     `json:"id"`
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []asset   `json:"assets"`
}

type asset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func releaseCommand() *cli.Command {
	return &cli.Command{
		Name:  "release",
		Usage: "List, download and publish releases",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List releases",
				Flags: []cli.Flag{limitFlag, jsonFlag},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					c, repo, err := clientAndRepo(ctx)
					if err != nil {
						return err
					}
					raw, err := c.list(ctx, repo.path("/releases?limit=%d", cmd.Int("limit")), "", cmd.Int("limit"))
					if err != nil {
						return describe(err, "releases of "+repo.String())
					}
					if cmd.Bool("json") {
						return printRawJSON(raw)
					}
					var releases []release
					if err := json.Unmarshal(raw, &releases); err != nil {
						return err
					}
					if len(releases) == 0 {
						terminal.Statusf("No releases in %s\n", repo)
					}
					for _, r := range releases {
						kind := "release"
						if r.Draft {
							kind = "draft"
						} else if r.Prerelease {
							kind = "prerelease"
						}
						terminal.Printf("%s\t%s\t%s\t%d files\t%s\n", r.TagName, kind, r.Name, len(r.Assets), r.PublishedAt.Format(time.DateOnly))
					}
					return nil
				},
			},
			{
				Name:      "download",
				Usage:     "Download a release's files",
				ArgsUsage: "TAG",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "pattern", Aliases: []string{"p"}, Usage: "only files whose names match this glob", Validator: func(pattern string) error {
						if _, err := path.Match(pattern, ""); err != nil {
							return usageErrorf("--pattern: %v", err)
						}
						return nil
					}},
					&cli.StringFlag{Name: "dir", Aliases: []string{"D"}, Value: ".", Usage: "directory to save into"},
				},
				Action: releaseDownload,
			},
			{
				Name:      "create",
				Usage:     "Publish a release and upload files to it",
				ArgsUsage: "TAG [FILE...]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "defaults to the tag"},
					&cli.StringFlag{Name: "notes", Aliases: []string{"n"}},
					&cli.StringFlag{Name: "notes-file", Aliases: []string{"F"}, Usage: "read the notes from a file, - for standard input"},
					&cli.StringFlag{Name: "target", Usage: "branch or commit to tag when the tag does not exist yet"},
					&cli.BoolFlag{Name: "draft", Aliases: []string{"d"}},
					&cli.BoolFlag{Name: "prerelease", Aliases: []string{"p"}},
				},
				Action: releaseCreate,
			},
		},
	}
}

func releaseByTag(ctx context.Context, c *client, repo repoRef, tag string) (*release, error) {
	var r release
	if err := c.get(ctx, repo.path("/releases/tags/%s", url.PathEscape(tag)), &r); err != nil {
		return nil, describe(err, fmt.Sprintf("release %s in %s", tag, repo))
	}
	return &r, nil
}

func releaseDownload(ctx context.Context, cmd *cli.Command) error {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return err
	}
	tag := cmd.Args().First()
	if tag == "" {
		return usageErrorf("give the release tag, see `%s release list`", name)
	}
	r, err := releaseByTag(ctx, c, repo, tag)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cmd.String("dir"), 0o755); err != nil {
		return fmt.Errorf("releaseDownload: %w", err)
	}
	downloaded := 0
	for _, a := range r.Assets {
		if p := cmd.String("pattern"); p != "" {
			if ok, _ := path.Match(p, a.Name); !ok {
				continue
			}
		}
		if err := downloadAsset(ctx, c, a, cmd.String("dir")); err != nil {
			return err
		}
		downloaded++
	}
	if downloaded == 0 {
		return &exitError{code: exitNotFound, err: fmt.Errorf("release %s has no matching files", tag)}
	}
	return nil
}

func downloadAsset(ctx context.Context, c *client, a asset, dir string) error {
	if a.Name != filepath.Base(a.Name) || a.Name == ".." {
		return fmt.Errorf("refusing to save a file named %q", a.Name)
	}
	resp, err := c.do(ctx, http.MethodGet, a.BrowserDownloadURL, nil, http.Header{"Accept": {"*/*"}})
	if err != nil {
		return describe(err, "file "+a.Name)
	}
	defer resp.Body.Close()
	tmp, err := os.CreateTemp(dir, "."+a.Name+".*")
	if err != nil {
		return fmt.Errorf("downloadAsset: %w", err)
	}
	defer os.Remove(tmp.Name())
	written, err := io.Copy(tmp, resp.Body)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("downloading %s: %w", a.Name, err)
	}
	if written != a.Size {
		return fmt.Errorf("downloading %s: got %d bytes, the server lists %d. Try again", a.Name, written, a.Size)
	}
	target := filepath.Join(dir, a.Name)
	if err := os.Rename(tmp.Name(), target); err != nil {
		return fmt.Errorf("downloadAsset: %w", err)
	}
	terminal.Statusf("Downloaded %s (%d bytes)\n", target, written)
	return nil
}

func releaseCreate(ctx context.Context, cmd *cli.Command) error {
	c, repo, err := clientAndRepo(ctx)
	if err != nil {
		return err
	}
	args := cmd.Args().Slice()
	if len(args) == 0 {
		return usageErrorf("give the tag, e.g. `%s release create v1.2.0 dist/app.tar.gz`", name)
	}
	tag, files := args[0], args[1:]
	for _, f := range files {
		if st, err := os.Stat(f); err != nil || st.IsDir() {
			return usageErrorf("%s is not a file", f)
		}
	}
	notes := cmd.String("notes")
	if f := cmd.String("notes-file"); f != "" {
		data, err := readFileOrStdin(f)
		if err != nil {
			return err
		}
		notes = string(data)
	}
	form := map[string]any{
		"tag_name": tag, "name": cmp.Or(cmd.String("title"), tag), "body": notes,
		"draft": cmd.Bool("draft"), "prerelease": cmd.Bool("prerelease"),
	}
	if t := cmd.String("target"); t != "" {
		form["target_commitish"] = t
	}
	var r release
	if err := c.send(ctx, http.MethodPost, repo.path("/releases"), form, &r); err != nil {
		return describe(err, fmt.Sprintf("creating release %s in %s", tag, repo))
	}
	for _, f := range files {
		if err := uploadAsset(ctx, c, repo, r.ID, f); err != nil {
			return fmt.Errorf("%w. The release exists, retry the upload by deleting it on %s and running create again", err, r.HTMLURL)
		}
	}
	terminal.Printf("%s\n", r.HTMLURL)
	return nil
}

func uploadAsset(ctx context.Context, c *client, repo repoRef, releaseID int64, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("uploadAsset: %w", err)
	}
	defer f.Close()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		part, err := mw.CreateFormFile("attachment", filepath.Base(file))
		if err == nil {
			_, err = io.Copy(part, f)
		}
		if err == nil {
			err = mw.Close()
		}
		pw.CloseWithError(err)
	}()
	q := url.Values{"name": {filepath.Base(file)}}
	resp, err := c.do(ctx, http.MethodPost, repo.path("/releases/%d/assets?%s", releaseID, q.Encode()), pr, http.Header{"Content-Type": {mw.FormDataContentType()}})
	if err != nil {
		pr.CloseWithError(err)
		return describe(err, "uploading "+file)
	}
	resp.Body.Close()
	terminal.Statusf("Uploaded %s\n", file)
	return nil
}

func readFileOrStdin(file string) ([]byte, error) {
	if file == "-" {
		return readAllLimited(os.Stdin, 16*1024*1024)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("readFileOrStdin: %w", err)
	}
	return data, nil
}

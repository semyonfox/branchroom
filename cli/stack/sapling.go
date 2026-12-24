// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// saplingBackend works with a Sapling clone of a Git server: one commit per layer, named by a bookmark that follows amends
type saplingBackend struct {
	work string
	g    *gitDir
}

func newSapling(work string) (backend, error) {
	dir := filepath.Join(work, ".sl", "store", "git")
	if _, err := os.Stat(dir); err != nil {
		return nil, errors.New("only Sapling clones of Git repositories are supported, clone with sl clone --git")
	}
	b := &saplingBackend{work: work, g: &gitDir{dir: dir, state: filepath.Join(work, ".sl", stateFile)}}
	url, err := b.remoteURL(context.Background())
	if err != nil {
		return nil, err
	}
	b.g.remote = url
	return b, nil
}

func (b *saplingBackend) kind() string { return "sl" }
func (b *saplingBackend) git() *gitDir { return b.g }

func (b *saplingBackend) sl(ctx context.Context, args ...string) (string, error) {
	path := os.Getenv("SL")
	if path == "" {
		path = "sl"
	}
	return run(ctx, b.work, []string{"HGPLAIN=1"}, path, args...)
}

func (b *saplingBackend) remoteURL(ctx context.Context) (string, error) {
	out, err := b.sl(ctx, "paths", "default")
	return strings.TrimSpace(out), err
}

func (b *saplingBackend) trunkRef(trunk string) string { return "remote/" + trunk }

func (b *saplingBackend) fetchTrunk(ctx context.Context, trunk string) error {
	_, err := b.sl(ctx, "pull", "-B", trunk)
	return err
}

func (b *saplingBackend) layers(ctx context.Context, _ string, _ map[string]string) ([]layer, error) {
	if out, err := b.sl(ctx, "log", "-r", "descendants(obsolete()) - obsolete()", "-T", "{node}\n"); err != nil {
		return nil, err
	} else if out != "" {
		return nil, &errRecover{hint: fmt.Sprintf("some commits sit on amended ones, run sl restack and resolve any conflicts, then run %s stack again", cliName)}
	}
	out, err := b.sl(ctx, "log", "-r", "(::. + .::) & draft()", "-T", "{node}\t{p1node}\t{p2node}\t{bookmarks}\t{desc}\\0")
	if err != nil {
		return nil, err
	}
	var nodes []chainNode
	for record := range strings.SplitSeq(out, "\x00") {
		fields := strings.SplitN(record, "\t", 5)
		if len(fields) < 5 {
			continue
		}
		if strings.Trim(fields[2], "0") != "" {
			return nil, fmt.Errorf("commit %s is a merge, a stack must be a single line of commits", short(fields[0]))
		}
		title, body, _ := strings.Cut(strings.TrimSpace(fields[4]), "\n")
		branch, _, _ := strings.Cut(fields[3], " ")
		nodes = append(nodes, chainNode{layer: layer{Branch: branch, Commit: fields[0], Title: title, Body: strings.TrimSpace(body), ID: short(fields[0])}, parent: fields[1]})
	}
	return orderChain(nodes)
}

func (b *saplingBackend) name(ctx context.Context, layers []layer, dryRun bool) error {
	for i := range layers {
		if layers[i].Branch != "" {
			continue
		}
		layers[i].Branch = "push-" + short(layers[i].Commit)
		if dryRun {
			printf("would create bookmark %s on %s\n", layers[i].Branch, short(layers[i].Commit))
			continue
		}
		if _, err := b.sl(ctx, "bookmark", "-r", layers[i].Commit, layers[i].Branch); err != nil {
			return err
		}
	}
	return nil
}

func (b *saplingBackend) fixup(context.Context, []layer, string, bool) (bool, error) {
	return false, nil // sl amend restacks descendants, layers reports the ones it couldn't
}

func (b *saplingBackend) restack(ctx context.Context, layers []layer, merged int, _, onto string) error {
	if _, err := b.sl(ctx, "rebase", "-s", layers[merged].Commit, "-d", onto); err != nil {
		return &errRecover{hint: fmt.Sprintf("the rebase stopped:\n%v\nresolve the conflicts and run sl rebase --continue, then run %s stack again, or run sl rebase --abort to put every commit back", err, cliName)}
	}
	for _, l := range layers[:merged] {
		if l.Branch != "" {
			if _, err := b.sl(ctx, "bookmark", "-d", l.Branch); err != nil {
				return err
			}
		}
		if _, err := b.sl(ctx, "hide", "-r", l.Commit); err != nil {
			return err
		}
		printf("hid merged commit %s, sl unhide restores it\n", short(l.Commit))
	}
	return nil
}

func (b *saplingBackend) afterPush(context.Context, []string) error { return nil }

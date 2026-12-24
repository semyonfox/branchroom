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

// jjBackend maps each jj change to a layer by change ID, so amending a change keeps its pull request
type jjBackend struct {
	work, remote string
	g            *gitDir
}

func newJJ(work string) (backend, error) {
	target, err := os.ReadFile(filepath.Join(work, ".jj", "repo", "store", "git_target"))
	if err != nil {
		return nil, fmt.Errorf("only jj repositories backed by Git are supported: %w", err)
	}
	dir := strings.TrimSpace(string(target))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(work, ".jj", "repo", "store", dir)
	}
	b := &jjBackend{work: work, remote: "origin"}
	b.g = &gitDir{dir: filepath.Clean(dir), remote: b.remote, state: filepath.Join(work, ".jj", "repo", stateFile)}
	return b, nil
}

func (b *jjBackend) kind() string { return "jj" }
func (b *jjBackend) git() *gitDir { return b.g }

func (b *jjBackend) jj(ctx context.Context, args ...string) (string, error) {
	return run(ctx, b.work, nil, jjPath(), append([]string{"--no-pager", "--color=never"}, args...)...)
}

func jjPath() string {
	if p := os.Getenv("JJ"); p != "" {
		return p
	}
	return "jj"
}

func (b *jjBackend) remoteURL(ctx context.Context) (string, error) {
	out, err := b.jj(ctx, "git", "remote", "list")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(out) {
		if name, url, ok := strings.Cut(strings.TrimSpace(line), " "); ok && name == b.remote {
			return strings.TrimSpace(url), nil
		}
	}
	return "", fmt.Errorf("no jj remote named %s", b.remote)
}

func (b *jjBackend) trunkRef(trunk string) string { return trunk + "@" + b.remote }

func (b *jjBackend) fetchTrunk(ctx context.Context, trunk string) error {
	_, err := b.jj(ctx, "git", "fetch", "--remote", b.remote, "--branch", trunk)
	return err
}

const jjTemplate = `change_id ++ "\t" ++ commit_id ++ "\t" ++ parents.map(|c| c.commit_id()).join(",") ++ "\t" ++ local_bookmarks.map(|b| b.name()).join(",") ++ "\t" ++ if(conflict, "conflict") ++ "\t" ++ if(empty && description == "", "placeholder") ++ "\t" ++ description ++ "\x00"`

func (b *jjBackend) layers(ctx context.Context, trunk string, _ map[string]string) ([]layer, error) {
	out, err := b.jj(ctx, "log", "--no-graph", "--reversed", "-r", "(::@ | @::) ~ ::"+b.trunkRef(trunk), "-T", jjTemplate)
	if err != nil {
		return nil, err
	}
	var nodes []chainNode
	for record := range strings.SplitSeq(out, "\x00") {
		fields := strings.SplitN(strings.TrimLeft(record, "\n"), "\t", 7)
		if len(fields) < 7 {
			continue
		}
		if fields[5] != "" {
			continue // the empty working-copy change on top isn't a layer
		}
		if fields[4] != "" {
			return nil, &errRecover{hint: fmt.Sprintf("change %s has conflicts, resolve them with jj resolve or undo with jj undo, then run %s stack again", short(fields[0]), cliName)}
		}
		if strings.Contains(fields[2], ",") {
			return nil, fmt.Errorf("change %s is a merge, a stack must be a single line of changes", short(fields[0]))
		}
		title, body, _ := strings.Cut(strings.TrimSpace(fields[6]), "\n")
		if title == "" {
			return nil, fmt.Errorf("change %s has no description, describe it with jj describe first", short(fields[0]))
		}
		branch, _, _ := strings.Cut(fields[3], ",")
		nodes = append(nodes, chainNode{layer: layer{Branch: branch, Commit: fields[1], Title: title, Body: strings.TrimSpace(body), ID: fields[0]}, parent: fields[2]})
	}
	return orderChain(nodes)
}

func (b *jjBackend) name(ctx context.Context, layers []layer, dryRun bool) error {
	for i := range layers {
		if layers[i].Branch != "" {
			continue
		}
		layers[i].Branch = "push-" + short(layers[i].ID) // jj git push --change names bookmarks the same way
		if dryRun {
			printf("would create bookmark %s on %s\n", layers[i].Branch, short(layers[i].ID))
			continue
		}
		if _, err := b.jj(ctx, "bookmark", "create", layers[i].Branch, "-r", layers[i].ID); err != nil {
			return err
		}
	}
	return nil
}

func (b *jjBackend) fixup(context.Context, []layer, string, bool) (bool, error) {
	return false, nil // jj rebases descendants of a rewritten change itself
}

func (b *jjBackend) restack(ctx context.Context, layers []layer, merged int, _, onto string) error {
	if _, err := b.jj(ctx, "rebase", "-s", layers[merged].ID, "-d", onto); err != nil {
		return err
	}
	if out, err := b.jj(ctx, "log", "--no-graph", "-r", fmt.Sprintf("conflicts() & %s::", layers[merged].ID), "-T", `change_id.short() ++ " "`); err != nil {
		return err
	} else if out != "" {
		return &errRecover{hint: fmt.Sprintf("the rebase left conflicts in %s, nothing was pushed. Resolve them with jj resolve and run %s stack sync again, or run jj undo to put the stack back", strings.TrimSpace(out), cliName)}
	}
	if merged > 0 {
		ids := make([]string, 0, merged)
		for _, l := range layers[:merged] {
			ids = append(ids, l.ID)
		}
		if _, err := b.jj(ctx, append([]string{"abandon"}, ids...)...); err != nil {
			return err
		}
		printf("abandoned merged changes %s, jj undo restores them\n", strings.Join(ids, " "))
	}
	return nil
}

// afterPush imports the pushed bookmarks as tracked, jj treats untracked remote bookmarks as immutable
func (b *jjBackend) afterPush(ctx context.Context, branches []string) error {
	if _, err := b.jj(ctx, "git", "import"); err != nil {
		return err
	}
	args := []string{"bookmark", "track", "--remote", "exact:" + b.remote}
	for _, branch := range branches {
		args = append(args, "exact:"+branch)
	}
	_, err := b.jj(ctx, args...)
	return err
}

type chainNode struct {
	layer
	parent string
}

func orderChain(nodes []chainNode) ([]layer, error) {
	byParent := map[string]chainNode{}
	commits := map[string]bool{}
	for _, n := range nodes {
		if _, dup := byParent[n.parent]; dup {
			return nil, errors.New("the stack splits, check out the top of one line of changes")
		}
		byParent[n.parent] = n
		commits[n.Commit] = true
	}
	var bottom *chainNode
	for _, n := range nodes {
		if !commits[n.parent] {
			if bottom != nil {
				return nil, errors.New("the changes don't form one stack")
			}
			bottom = &n
		}
	}
	if bottom == nil {
		return nil, nil
	}
	layers := []layer{bottom.layer}
	for n, ok := byParent[bottom.Commit]; ok; n, ok = byParent[n.Commit] {
		layers = append(layers, n.layer)
	}
	if len(layers) != len(nodes) {
		return nil, errors.New("the changes don't form one stack")
	}
	return layers, nil
}

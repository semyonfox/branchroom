// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/modules/json"
	"gitea.dev/modules/process"
)

type layer struct {
	Branch string
	Commit string
	Title  string
	Body   string
	ID     string // what the user calls the layer: the branch in Git, the change ID in jj, the commit in Sapling
}

type backend interface {
	kind() string
	git() *gitDir
	remoteURL(ctx context.Context) (string, error)
	trunkRef(trunk string) string
	fetchTrunk(ctx context.Context, trunk string) error
	// layers lists the stack through the current change, base first. parents holds the targets of open pull requests by head branch.
	layers(ctx context.Context, trunk string, parents map[string]string) ([]layer, error)
	name(ctx context.Context, layers []layer, dryRun bool) error
	// fixup restacks layers that no longer sit on the layer below, as after amending a Git branch
	fixup(ctx context.Context, layers []layer, trunk string, dryRun bool) (bool, error)
	restack(ctx context.Context, layers []layer, merged int, upstream, onto string) error
	afterPush(ctx context.Context, branches []string) error
}

type errRecover struct{ hint string }

func (e *errRecover) Error() string { return e.hint }

func run(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := process.CommandContext(ctx, name, args...) // SIGTERM on Ctrl-C, so git, jj and sl clean up their locks
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()+stdout.String()))
	}
	return stdout.String(), nil
}

func detect(dir string) (backend, error) {
	for d := dir; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(filepath.Join(d, ".jj")); err == nil && fi.IsDir() {
			return newJJ(d)
		}
		if fi, err := os.Stat(filepath.Join(d, ".sl")); err == nil && fi.IsDir() {
			return newSapling(d)
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return newGit(d)
		}
		if filepath.Dir(d) == d {
			return nil, errors.New("not inside a Git, jj or Sapling checkout")
		}
	}
}

// gitDir runs plumbing against the Git repository that stores the commits of any of the three backends
type gitDir struct {
	dir    string
	remote string
	state  string // file recording what was pushed
}

func (g *gitDir) run(ctx context.Context, args ...string) (string, error) {
	return run(ctx, "", []string{"GIT_DIR=" + g.dir}, "git", args...)
}

func (g *gitDir) isAncestor(ctx context.Context, ancestor, commit string) bool {
	_, err := g.run(ctx, "merge-base", "--is-ancestor", ancestor, commit)
	return err == nil
}

// remoteHeads reads the remote branches directly, so a stale fetch can't hide someone else's push
func (g *gitDir) remoteHeads(ctx context.Context, branches []string) (map[string]string, error) {
	args := []string{"ls-remote", "--heads", g.remote}
	for _, b := range branches {
		args = append(args, "refs/heads/"+b)
	}
	out, err := g.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	heads := map[string]string{}
	for line := range strings.Lines(out) {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok {
			heads[strings.TrimPrefix(ref, "refs/heads/")] = sha
		}
	}
	return heads, nil
}

func (g *gitDir) pushed() map[string][]string {
	record := map[string][]string{}
	if data, err := os.ReadFile(g.state); err == nil {
		_ = json.Unmarshal(data, &record) // a damaged record only makes the next push stricter
	}
	return record
}

func (g *gitDir) recordPush(updates map[string]string) error {
	record := g.pushed()
	for branch, sha := range updates {
		record[branch] = append(record[branch], sha)
		record[branch] = record[branch][max(0, len(record[branch])-20):]
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(g.state, data, 0o600)
}

// reflogHas tells whether a local branch ever pointed at sha, like git push --force-if-includes
func (g *gitDir) reflogHas(ctx context.Context, branch, sha string) bool {
	out, err := g.run(ctx, "rev-list", "--walk-reflogs", "refs/heads/"+branch)
	return err == nil && slices.Contains(strings.Fields(out), sha)
}

type gitBackend struct {
	work string
	g    *gitDir
}

func newGit(work string) (backend, error) {
	gitDirPath, err := run(context.Background(), work, nil, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(gitDirPath)
	return &gitBackend{work: work, g: &gitDir{dir: dir, remote: "origin", state: filepath.Join(dir, stateFile)}}, nil
}

func (b *gitBackend) kind() string { return "git" }
func (b *gitBackend) git() *gitDir { return b.g }

func (b *gitBackend) gitWork(ctx context.Context, args ...string) (string, error) {
	return run(ctx, b.work, nil, "git", args...)
}

func (b *gitBackend) remoteURL(ctx context.Context) (string, error) {
	out, err := b.gitWork(ctx, "remote", "get-url", b.g.remote)
	return strings.TrimSpace(out), err
}

func (b *gitBackend) trunkRef(trunk string) string { return "refs/remotes/" + b.g.remote + "/" + trunk }

func (b *gitBackend) fetchTrunk(ctx context.Context, trunk string) error {
	_, err := b.gitWork(ctx, "fetch", "--quiet", b.g.remote, "+refs/heads/"+trunk+":"+b.trunkRef(trunk))
	return err
}

func (b *gitBackend) branchTips(ctx context.Context) (map[string]string, error) {
	out, err := b.gitWork(ctx, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")
	if err != nil {
		return nil, err
	}
	tips := map[string]string{}
	for line := range strings.Lines(out) {
		if name, sha, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			tips[name] = sha
		}
	}
	return tips, nil
}

func (b *gitBackend) below(ctx context.Context, tips map[string]string, branch, trunk string) (string, error) {
	out, err := b.gitWork(ctx, "for-each-ref", "--format=%(refname:short)", "--merged="+tips[branch], "--no-merged="+b.trunkRef(trunk), "refs/heads")
	if err != nil {
		return "", err
	}
	var candidates []string
	for name := range strings.Lines(out) {
		if name = strings.TrimSpace(name); name != branch && name != trunk && tips[name] != tips[branch] {
			candidates = append(candidates, name)
		}
	}
	nearest := ""
	for _, c := range candidates {
		if nearest == "" || b.g.isAncestor(ctx, tips[nearest], tips[c]) {
			nearest = c
		}
	}
	for _, c := range candidates {
		if c != nearest && !b.g.isAncestor(ctx, tips[c], tips[nearest]) {
			return "", fmt.Errorf("%s sits on both %s and %s, open its pull request with the target you want first", branch, nearest, c)
		}
	}
	return nearest, nil
}

func (b *gitBackend) layers(ctx context.Context, trunk string, parents map[string]string) ([]layer, error) {
	current, err := b.gitWork(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return nil, errors.New("check out the branch of a layer first")
	}
	current = strings.TrimSpace(current)
	tips, err := b.branchTips(ctx)
	if err != nil {
		return nil, err
	}
	parent := func(branch string) (string, error) {
		base, ok := parents[branch]
		switch {
		case !ok:
			return b.below(ctx, tips, branch, trunk)
		case base == trunk:
			return "", nil
		case tips[base] == "":
			return "", fmt.Errorf("the pull request of %s targets %s, check out %s too", branch, base, base)
		}
		return base, nil
	}
	if current == trunk {
		return nil, fmt.Errorf("%s is the default branch, check out a layer", trunk)
	}
	chain := []string{current}
	for branch := current; ; {
		p, err := parent(branch)
		if err != nil {
			return nil, err
		}
		if p == "" {
			break
		}
		if slices.Contains(chain, p) {
			return nil, fmt.Errorf("cycle in pull request targets at %s, change a target first", p)
		}
		chain = append(chain, p)
		branch = p
	}
	slices.Reverse(chain)
	for top := current; ; {
		var children []string
		for name := range tips {
			if name == trunk || slices.Contains(chain, name) {
				continue
			}
			if p, err := parent(name); err == nil && p == top {
				children = append(children, name)
			}
		}
		if len(children) == 0 {
			break
		}
		if len(children) > 1 {
			slices.Sort(children)
			return nil, fmt.Errorf("the stack splits after %s into %s, check out the top of one chain", top, strings.Join(children, " and "))
		}
		chain = append(chain, children[0])
		top = children[0]
	}
	layers := make([]layer, 0, len(chain))
	for _, branch := range chain {
		msg, err := b.gitWork(ctx, "log", "-1", "--format=%B", tips[branch])
		if err != nil {
			return nil, err
		}
		title, body, _ := strings.Cut(strings.TrimSpace(msg), "\n")
		layers = append(layers, layer{Branch: branch, Commit: tips[branch], Title: title, Body: strings.TrimSpace(body), ID: branch})
	}
	return layers, nil
}

func (b *gitBackend) name(context.Context, []layer, bool) error { return nil }

func (b *gitBackend) clean(ctx context.Context) error {
	out, err := b.gitWork(ctx, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return errors.New("commit or stash your changes first")
	}
	return nil
}

func (b *gitBackend) rebase(ctx context.Context, upstream, onto, top string) error {
	if err := b.clean(ctx); err != nil {
		return err
	}
	current, _ := b.gitWork(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	// --update-refs skips checked out branches
	if _, err := b.gitWork(ctx, "checkout", "--quiet", "--detach"); err != nil {
		return err
	}
	if _, err := b.gitWork(ctx, "rebase", "--quiet", "--update-refs", "--onto", onto, upstream, top); err != nil {
		return &errRecover{hint: fmt.Sprintf("the rebase of %s stopped on a conflict:\n%v\nresolve it and run git rebase --continue, then run %s stack again, or run git rebase --abort to put every branch back", top, err, cliName)}
	}
	if current = strings.TrimSpace(current); current != "" && current != top {
		if _, err := b.gitWork(ctx, "checkout", "--quiet", current); err != nil {
			return err
		}
	}
	return nil
}

func (b *gitBackend) fixup(ctx context.Context, layers []layer, trunk string, dryRun bool) (bool, error) {
	for i := 1; i < len(layers); i++ {
		parent, child := layers[i-1], layers[i]
		if b.g.isAncestor(ctx, parent.Commit, child.Commit) {
			continue
		}
		forkPoint, err := b.gitWork(ctx, "merge-base", "--fork-point", parent.Branch, child.Branch)
		forkPoint = strings.TrimSpace(forkPoint)
		if err != nil || forkPoint == "" {
			for _, sha := range slices.Backward(b.g.pushed()[parent.Branch]) {
				if b.g.isAncestor(ctx, sha, child.Commit) {
					forkPoint = sha
					break
				}
			}
		}
		if forkPoint == "" || b.g.isAncestor(ctx, forkPoint, b.trunkRef(trunk)) {
			return false, fmt.Errorf("%s no longer contains %s and its old base is unknown, rebase it onto %s yourself", child.Branch, parent.Branch, parent.Branch)
		}
		if dryRun {
			printf("would rebase %s onto the amended %s\n", child.Branch, parent.Branch)
			return true, nil
		}
		return true, b.rebase(ctx, forkPoint, parent.Branch, layers[len(layers)-1].Branch)
	}
	return false, nil
}

func (b *gitBackend) restack(ctx context.Context, layers []layer, merged int, upstream, onto string) error {
	if err := b.rebase(ctx, upstream, onto, layers[len(layers)-1].Branch); err != nil {
		return err
	}
	current, _ := b.gitWork(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	tips, err := b.branchTips(ctx)
	if err != nil {
		return err
	}
	for name, tip := range tips {
		// the merged layer, which drops out of the chain when the server moved its child to trunk
		if tip != upstream || slices.ContainsFunc(layers[merged:], func(l layer) bool { return l.Branch == name }) {
			continue
		}
		if name == strings.TrimSpace(current) {
			if _, err := b.gitWork(ctx, "checkout", "--quiet", layers[merged].Branch); err != nil {
				return err
			}
		}
		if _, err := b.gitWork(ctx, "branch", "--quiet", "-D", name); err != nil {
			return err
		}
		printf("deleted merged branch %s (was %s)\n", name, short(tip))
	}
	return nil
}

func (b *gitBackend) afterPush(context.Context, []string) error { return nil }

func short(sha string) string { return sha[:min(len(sha), 12)] }

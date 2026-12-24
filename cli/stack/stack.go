// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package stack submits a line of changes from Git, jj or Sapling as stacked pull requests and keeps them in step.
package stack

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"

	"gitea.dev/cli/internal/terminal"
	api "gitea.dev/modules/structs"

	"github.com/urfave/cli/v3"
)

const (
	cliName   = "cearta"
	stateFile = "branchroom-stack.json"
)

// Command is the stack command. connect resolves the server and an access token with write:repository.
func Command(connect func(ctx context.Context) (API, error)) *cli.Command {
	flags := func(extra ...cli.Flag) []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{Name: "repo", Usage: "owner/name on the server, read from the remote by default"},
			&cli.BoolFlag{Name: "dry-run", Aliases: []string{"n"}, Usage: "show what would change without moving branches, pushing or editing pull requests"},
		}, extra...)
	}
	action := func(f func(*session, context.Context) error) cli.ActionFunc {
		return func(ctx context.Context, cmd *cli.Command) error {
			s, err := open(ctx, cmd, connect)
			if err != nil {
				return err
			}
			return f(s, ctx)
		}
	}
	return &cli.Command{
		Name:  "stack",
		Usage: "Stacked pull requests from Git, jj or Sapling",
		Description: "Each layer is one pull request that targets the layer below it. In Git a layer is a branch, " +
			"in jj a change and in Sapling a commit, each with a bookmark that follows amends. " +
			"Run " + cliName + " stack submit after every change and " + cliName + " stack sync after a layer merges.",
		Commands: []*cli.Command{
			{Name: "submit", Usage: "Push every layer and open or retarget one pull request per layer", Flags: flags(), Action: action((*session).submit)},
			{Name: "status", Usage: "Show the layers, their pull requests and the next step", Flags: flags(), Action: action((*session).status)},
			{Name: "sync", Usage: "Rebase what remains after a layer merges, then push and retarget", Flags: flags(), Action: action((*session).sync)},
			{
				Name: "merge", Usage: "Merge the bottom pull request at the head and target it was reviewed at",
				Flags:  flags(&cli.StringFlag{Name: "style", Usage: "merge, rebase, rebase-merge, squash or fast-forward-only, the repository default if empty"}),
				Action: action((*session).merge),
			},
		},
	}
}

type session struct {
	vcs   backend
	c     *client
	trunk string
	style string
	dry   bool

	mergedBranches []string
}

type gitRemoteResolver interface {
	GitRemote(context.Context, string) (string, error)
}

func open(ctx context.Context, cmd *cli.Command, connect func(context.Context) (API, error)) (*session, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	vcs, err := detect(wd)
	if err != nil {
		return nil, err
	}
	repo := cmd.String("repo")
	if repo == "" {
		repo = cmd.Root().String("repo")
	}
	owner, name, ok := strings.Cut(repo, "/")
	if repo != "" {
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("%w: --repo must be owner/name, got %q", ErrUsage, repo)
		}
	}
	server, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	if b, ok := vcs.(*gitBackend); ok {
		if resolver, ok := server.(gitRemoteResolver); ok {
			if b.g.remote, err = resolver.GitRemote(ctx, repo); err != nil {
				return nil, err
			}
		}
	}
	if repo == "" {
		remote, err := vcs.remoteURL(ctx)
		if err != nil {
			return nil, err
		}
		if repo, err = repoFromURL(remote); err != nil {
			return nil, err
		}
	} else {
		repo = url.PathEscape(owner) + "/" + url.PathEscape(name)
	}
	s := &session{vcs: vcs, c: &client{api: server, repo: repo}, dry: cmd.Bool("dry-run"), style: cmd.String("style")}
	info, err := s.c.repository(ctx)
	if err != nil {
		return nil, err
	}
	s.trunk = info.DefaultBranch
	if s.style == "" {
		s.style = info.DefaultMergeStyle
	}
	if err := vcs.fetchTrunk(ctx, s.trunk); err != nil {
		return nil, err
	}
	return s, nil
}

func repoFromURL(raw string) (string, error) {
	path := raw
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		path = u.Path
	} else if host, rest, ok := strings.Cut(raw, ":"); ok && !strings.Contains(host, "/") {
		path = rest // scp-like git@host:owner/name.git
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(path, "/"), ".git"), "/")
	if len(parts) < 2 || parts[len(parts)-2] == "" || parts[len(parts)-1] == "" {
		return "", fmt.Errorf("can't tell the repository from remote %q, pass --repo owner/name", raw)
	}
	return url.PathEscape(parts[len(parts)-2]) + "/" + url.PathEscape(parts[len(parts)-1]), nil
}

func (s *session) read(ctx context.Context) ([]layer, map[string]*api.PullRequest, error) {
	pulls, err := s.c.openPulls(ctx)
	if err != nil {
		return nil, nil, err
	}
	parents := make(map[string]string, len(pulls))
	for head, pr := range pulls {
		parents[head] = pr.Base.Ref
		if slices.Contains(s.mergedBranches, pr.Base.Ref) {
			parents[head] = s.trunk // publish retargets it, the server only does so when it deletes the merged branch
		}
	}
	layers, err := s.vcs.layers(ctx, s.trunk, parents)
	if err != nil {
		return nil, nil, err
	}
	if len(layers) == 0 {
		return nil, nil, fmt.Errorf("nothing above %s to submit", s.trunk)
	}
	return layers, pulls, nil
}

func (s *session) submit(ctx context.Context) error {
	layers, pulls, err := s.read(ctx)
	if err != nil {
		return err
	}
	if moved, err := s.vcs.fixup(ctx, layers, s.trunk, s.dry); err != nil || (moved && s.dry) {
		return err
	} else if moved {
		if layers, pulls, err = s.read(ctx); err != nil {
			return err
		}
	}
	return s.publish(ctx, layers, pulls)
}

func (s *session) sync(ctx context.Context) error {
	layers, pulls, err := s.read(ctx)
	if err != nil {
		return err
	}
	merged := 0
	var parent *api.PullRequest
	for i, l := range layers {
		if l.Branch == "" || pulls[l.Branch] != nil {
			continue
		}
		pr, err := s.mergedPull(ctx, l.Branch, i, layers)
		if errors.Is(err, errNoPull) {
			continue
		} else if err != nil {
			return err
		}
		if i != merged {
			return fmt.Errorf("%w: #%d merged out of order, check the target of %s before syncing", ErrBlocked, pr.Index, l.Branch)
		}
		if pr.Head.Sha != l.Commit {
			return fmt.Errorf("%w: %s differs from merged #%d, check your local changes before syncing", ErrBlocked, l.Branch, pr.Index)
		}
		printf("#%d %s merged\n", pr.Index, l.Branch)
		merged, parent = i+1, pr
		s.mergedBranches = append(s.mergedBranches, l.Branch)
	}
	if merged == len(layers) {
		printf("every layer has merged, switch back to %s\n", s.trunk)
		return nil
	}
	if merged == 0 {
		// the merged layer's branch may already be gone, the server still knows what it held
		if pr := pulls[layers[0].Branch]; pr != nil {
			st, err := s.c.stack(ctx, pr.Index)
			if err != nil {
				return err
			}
			if next := st.Next; next != nil && next.Action == api.StackRebase && next.Index == pr.Index && next.MergedIndex != 0 {
				parent, err = s.c.pull(ctx, next.MergedIndex)
				if err != nil {
					return err
				}
			}
		}
	}
	if parent == nil {
		return s.publish(ctx, layers, pulls)
	}
	first := layers[merged]
	g := s.vcs.git()
	// readiness reads the saved pull ref, the branch name may already point at new work
	reviewed, err := s.c.readiness(ctx, parent.Index)
	if err != nil {
		return err
	}
	if parent.Head == nil || reviewed.HeadSHA == "" || parent.MergedCommitID == nil {
		return fmt.Errorf("missing merge details for #%d", parent.Index)
	}
	upstream := reviewed.HeadSHA
	if merged > 0 && upstream != layers[merged-1].Commit {
		return fmt.Errorf("%w: %s changed since #%d merged, check its new commits before syncing", ErrBlocked, parent.Head.Name, parent.Index)
	}
	if g.isAncestor(ctx, upstream, first.Commit) {
		if s.dry {
			printf("would rebase %s and the layers above it onto %s without the merged commits\n", first.ID, s.trunk)
			return nil
		}
		if err := s.vcs.restack(ctx, layers, merged, upstream, s.vcs.trunkRef(s.trunk)); err != nil {
			return err
		}
	} else if !g.isAncestor(ctx, *parent.MergedCommitID, first.Commit) {
		return fmt.Errorf("%w: %s doesn't contain the commits of merged #%d, rebase it onto %s yourself", ErrBlocked, first.ID, parent.Index, s.trunk)
	}
	// a previous sync may have finished the local rebase but failed to push
	layers, pulls, err = s.read(ctx)
	if err != nil {
		return err
	}
	if err := s.publish(ctx, layers, pulls); err != nil || s.dry {
		return err
	}
	if b, ok := s.vcs.(*gitBackend); ok {
		return b.deleteMerged(ctx, parent.Head.Name, upstream)
	}
	return nil
}

func printf(format string, a ...any) { terminal.Printf(format, a...) }

var errNoPull = errors.New("no pull request")

func (s *session) mergedPull(ctx context.Context, branch string, i int, layers []layer) (*api.PullRequest, error) {
	bases := []string{s.trunk}
	if i > 0 && layers[i-1].Branch != "" {
		bases = append(bases, layers[i-1].Branch)
	}
	for _, base := range bases {
		pr, err := s.c.pullByBaseHead(ctx, base, branch)
		if errors.Is(err, errNoPull) {
			continue
		} else if err != nil {
			return nil, err
		}
		if pr.HasMerged {
			return pr, nil
		}
		if pr.State == api.StateClosed {
			return nil, fmt.Errorf("%w: #%d for %s was closed without merging, reopen it or run %s stack submit to open a new pull request", ErrBlocked, pr.Index, branch, cliName)
		}
	}
	return nil, errNoPull
}

type retarget struct {
	pr   *api.PullRequest
	base string
}

// publish pushes every layer in one atomic push and makes each pull request target the layer below
func (s *session) publish(ctx context.Context, layers []layer, pulls map[string]*api.PullRequest) error {
	if err := s.vcs.name(ctx, layers, s.dry); err != nil {
		return err
	}
	branches := make([]string, len(layers))
	for i, l := range layers {
		if l.Branch == s.trunk {
			return fmt.Errorf("%s is the default branch and can't be a layer", l.Branch)
		}
		branches[i] = l.Branch
	}
	g := s.vcs.git()
	remote, err := g.remoteHeads(ctx, branches)
	if err != nil {
		return err
	}
	known := g.pushed()
	updates := map[string]string{}
	for _, l := range layers {
		have := remote[l.Branch]
		if have == l.Commit {
			continue
		}
		history := known[l.Branch]
		switch {
		case have == "", len(history) > 0 && history[len(history)-1] == have:
		case g.isAncestor(ctx, have, l.Commit):
		case len(history) == 0 && g.reflogHas(ctx, l.Branch, have):
		default:
			return fmt.Errorf("%w: someone else pushed %s to %s, nothing was pushed. Fetch it and build on it, or rename your layer", ErrBlocked, short(have), l.Branch)
		}
		updates[l.Branch] = l.Commit
	}
	var early, late []retarget
	var create []int
	for i, l := range layers {
		base := s.trunk
		if i > 0 {
			base = layers[i-1].Branch
		}
		pr := pulls[l.Branch]
		switch {
		case pr == nil:
			create = append(create, i)
		case pr.Base.Ref == base:
		case base == s.trunk || remote[base] != "":
			early = append(early, retarget{pr, base}) // before the push, so approvals are compared with the new target
		default:
			late = append(late, retarget{pr, base})
		}
	}

	if s.dry {
		for _, l := range layers {
			if sha, ok := updates[l.Branch]; ok {
				printf("would push %s to %s (remote %s)\n", short(sha), l.Branch, orNone(short(remote[l.Branch])))
			}
		}
		for _, r := range slices.Concat(early, late) {
			printf("would retarget #%d to %s\n", r.pr.Index, r.base)
		}
		for _, i := range create {
			printf("would open a pull request for %s\n", layers[i].Branch)
		}
		if len(updates)+len(early)+len(late)+len(create) == 0 {
			printf("everything is up to date\n")
		}
		return nil
	}

	for _, r := range early {
		if err := s.c.retarget(ctx, r.pr.Index, r.base); err != nil {
			return fmt.Errorf("retarget #%d to %s: %w", r.pr.Index, r.base, err)
		}
		r.pr.Base.Ref = r.base
	}
	if len(updates) > 0 {
		args := []string{"push", "--atomic", "--porcelain", g.remote}
		for _, l := range layers {
			if sha, ok := updates[l.Branch]; ok {
				args = append(args, "--force-with-lease=refs/heads/"+l.Branch+":"+remote[l.Branch], sha+":refs/heads/"+l.Branch)
			}
		}
		if _, err := g.run(ctx, args...); err != nil {
			return fmt.Errorf("nothing was pushed: %w", err)
		}
		if err := g.recordPush(updates); err != nil {
			return err
		}
		if err := s.vcs.afterPush(ctx, slices.Sorted(maps.Keys(updates))); err != nil {
			return err
		}
	}
	for _, r := range late {
		if err := s.c.retarget(ctx, r.pr.Index, r.base); err != nil {
			return fmt.Errorf("retarget #%d to %s: %w", r.pr.Index, r.base, err)
		}
		r.pr.Base.Ref = r.base
	}
	for _, i := range create {
		l := layers[i]
		base := s.trunk
		if i > 0 {
			base = layers[i-1].Branch
		}
		pr, err := s.c.createPull(ctx, l.Branch, base, l.Title, l.Body)
		if err != nil {
			return fmt.Errorf("open a pull request for %s: %w", l.Branch, err)
		}
		pulls[l.Branch] = pr
	}
	for _, l := range layers {
		state := "up to date"
		if _, ok := updates[l.Branch]; ok {
			state = "pushed " + short(l.Commit)
		}
		pr := pulls[l.Branch]
		printf("#%d %s -> %s  %s  %s\n", pr.Index, l.Branch, pr.Base.Ref, state, pr.HTMLURL)
	}
	return nil
}

func (s *session) status(ctx context.Context) error {
	layers, pulls, err := s.read(ctx)
	if err != nil {
		return err
	}
	var named []string
	for _, l := range layers {
		if l.Branch != "" {
			named = append(named, l.Branch)
		}
	}
	remote := map[string]string{}
	if len(named) > 0 {
		if remote, err = s.vcs.git().remoteHeads(ctx, named); err != nil {
			return err
		}
	}
	var top *api.PullRequest
	for _, l := range layers {
		state := "not pushed"
		switch have := remote[l.Branch]; {
		case l.Branch == "":
		case have == l.Commit:
			state = "pushed"
		case have != "":
			state = "local changes, run submit"
		}
		pr, title := "", l.Title
		if p := pulls[l.Branch]; p != nil {
			top, title = p, p.Title
			pr = fmt.Sprintf("#%d -> %s  %s", p.Index, p.Base.Ref, p.HTMLURL)
		}
		printf("%s  %s  %s  %s\n", orNone(l.Branch), title, state, pr)
	}
	if top == nil {
		return nil
	}
	st, err := s.c.stack(ctx, top.Index)
	if err != nil {
		return err
	}
	for _, l := range st.Layers {
		if len(l.Blockers) > 0 {
			printf("#%d blocked: %s\n", l.Index, strings.Join(l.Blockers, ", "))
		}
	}
	if next := st.Next; next != nil {
		printf("next: %s #%d against %s\n", next.Action, next.Index, next.Base)
	}
	return nil
}

func (s *session) merge(ctx context.Context) error {
	layers, pulls, err := s.read(ctx)
	if err != nil {
		return err
	}
	pr := pulls[layers[0].Branch]
	if pr == nil {
		return fmt.Errorf("%w: the bottom layer has no open pull request, run submit first", ErrBlocked)
	}
	st, err := s.c.stack(ctx, pr.Index)
	if err != nil {
		return err
	}
	if next := st.Next; next != nil && next.Action != api.StackReview {
		return fmt.Errorf("%w: #%d needs %s first, run %s stack sync", ErrBlocked, pr.Index, next.Action, cliName)
	}
	bottom := api.PullRequestStackLayer{HeadSHA: pr.Head.Sha, Base: pr.Base.Ref} // the last layer is no stack to the server any more
	if len(st.Layers) > 0 {
		if st.Layers[0].Index != pr.Index {
			return fmt.Errorf("%w: #%d isn't the bottom of the stack on the server, check %s stack status", ErrBlocked, pr.Index, cliName)
		}
		bottom = st.Layers[0]
	}
	if bottom.Base != s.trunk || bottom.Base != pr.Base.Ref {
		return fmt.Errorf("%w: #%d must target %s, check %s stack status", ErrBlocked, pr.Index, s.trunk, cliName)
	}
	if bottom.HeadSHA != layers[0].Commit {
		return fmt.Errorf("%w: #%d on the server is at %s but your layer is at %s, run submit first", ErrBlocked, pr.Index, short(bottom.HeadSHA), short(layers[0].Commit))
	}
	if s.dry {
		ready, err := s.c.readiness(ctx, pr.Index)
		if err != nil {
			return err
		}
		// a merge queue takes it while the conflict check still runs, so the server decides that one
		if blockers := ready.Blockers; len(blockers) > 0 && !slices.Equal(blockers, []string{"mergeability_checking"}) {
			return fmt.Errorf("%w: #%d is blocked: %s", ErrBlocked, pr.Index, strings.Join(blockers, ", "))
		}
		printf("would %s #%d into %s at %s\n", s.style, pr.Index, bottom.Base, short(bottom.HeadSHA))
		return nil
	}
	merged, err := s.c.merge(ctx, pr.Index, s.style, bottom.HeadSHA, bottom.Base)
	if err != nil {
		return fmt.Errorf("merge #%d: %w", pr.Index, err)
	}
	if !merged {
		printf("#%d is waiting to merge into %s, run %s queue to see its place and %s stack sync once it has merged\n", pr.Index, bottom.Base, cliName, cliName)
		return nil
	}
	printf("merged #%d into %s, run %s stack sync to move the rest onto it\n", pr.Index, bottom.Base, cliName)
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

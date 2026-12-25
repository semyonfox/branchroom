// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/migrations"
	"gitea.dev/services/privatearea"
	pull_service "gitea.dev/services/pull"
	secret_service "gitea.dev/services/secrets"
)

// GitHub's refs land here first, the refs people see only ever move forward
const hiddenPrefix = git.GitHubSyncRefPrefix + "/"

func revParse(ctx context.Context, repo *repo_model.Repository, ref string) string {
	out, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func listRefs(ctx context.Context, repo *repo_model.Repository, prefixes ...string) (map[string]string, error) {
	out, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(objectname) %(refname)").AddDynamicArguments(prefixes...).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.Lines(out) {
		if oid, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			refs[name] = oid
		}
	}
	return refs, nil
}

func isAncestor(ctx context.Context, repo *repo_model.Repository, ancestor, descendant string) bool {
	_, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(ancestor, descendant).WithRepo(repo).RunStdString(ctx)
	return err == nil
}

type refSync struct {
	s        *repo_model.GitHubSync
	repo     *repo_model.Repository
	writes   bool
	env      []string
	doer     *user_model.User
	perm     access_model.Permission
	problems []string
	pulled   []pulledRef
}

type pulledRef struct {
	name, old, new string
	forced         bool
}

// syncRefs fast-forwards branches and tags whichever side is behind. A ref that moved on both sides stops and keeps
// both, nothing is force-pushed and nothing is deleted on GitHub.
func syncRefs(ctx context.Context, s *repo_model.GitHubSync, repo *repo_model.Repository, writes bool) ([]string, error) {
	addr := cloneURL(s)
	if err := migrations.IsMigrateURLAllowed(addr); err != nil {
		return nil, err
	}
	auth, err := gitAuthEnv(s)
	if err != nil {
		return nil, err
	}
	rs := &refSync{s: s, repo: repo, writes: writes, env: auth}
	if rs.doer, err = user_model.GetUserByID(ctx, s.ConnectedByID); err != nil {
		return nil, fmt.Errorf("the person who connected GitHub sync is gone, connect it again: %w", err)
	}
	if rs.perm, err = access_model.GetIndividualUserRepoPermission(ctx, repo, rs.doer); err != nil {
		return nil, err
	}
	if !rs.perm.CanWrite(unit.TypeCode) {
		return nil, util.NewPermissionDeniedErrorf("%s can no longer push to this repository, connect GitHub sync again", rs.doer.Name)
	}

	timeout := time.Duration(setting.Git.Timeout.Mirror) * time.Second
	_, stderr, err := gitcmd.NewCommand("fetch", "--prune", "--no-tags").AddDynamicArguments(addr,
		"+refs/heads/*:"+hiddenPrefix+"heads/*", "+refs/tags/*:"+hiddenPrefix+"tags/*", "+refs/pull/*/head:"+hiddenPrefix+"pull/*").
		WithEnv(auth).WithTimeout(timeout).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetching from GitHub failed: %s", util.SanitizeCredentialURLs(strings.TrimSpace(stderr)))
	}

	fetched, err := listRefs(ctx, repo, hiddenPrefix+"heads/", hiddenPrefix+"tags/")
	if err != nil {
		return nil, err
	}
	remote := make(map[string]string, len(fetched))
	for name, oid := range fetched {
		remote["refs/"+strings.TrimPrefix(name, hiddenPrefix)] = oid
	}
	local, err := listRefs(ctx, repo, git.BranchPrefix, git.TagPrefix)
	if err != nil {
		return nil, err
	}
	states, err := repo_model.FindGitHubSyncRefs(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	byName := map[string]*repo_model.GitHubSyncRef{}
	names := map[string]bool{}
	for _, st := range states {
		byName[st.RefName], names[st.RefName] = st, true
	}
	for name := range local {
		names[name] = true
	}
	for name := range remote {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	slices.Sort(sorted)
	for _, name := range sorted {
		st := byName[name]
		if st == nil {
			st = &repo_model.GitHubSyncRef{RepoID: repo.ID, RefName: name}
		}
		if err := rs.syncRef(ctx, st, local[name], remote[name]); err != nil {
			return rs.problems, errors.Join(err, rs.afterPull(context.WithoutCancel(ctx)))
		}
	}
	return rs.problems, rs.afterPull(context.WithoutCancel(ctx)) // a moved ref looks finished to the next sync
}

func (rs *refSync) save(ctx context.Context, st *repo_model.GitHubSyncRef, base string) error {
	if base == "" {
		if st.ID == 0 {
			return nil
		}
		return repo_model.DeleteGitHubSyncRef(ctx, st)
	}
	before := *st
	st.Base, st.LocalSHA, st.RemoteSHA, st.Problem = base, "", "", ""
	if st.ID != 0 && *st == before {
		return nil // a write per settled ref every round keeps SQLite busy for minutes
	}
	return repo_model.SaveGitHubSyncRef(ctx, st)
}

func (rs *refSync) stop(ctx context.Context, st *repo_model.GitHubSyncRef, problem, localSHA, remoteSHA string) error {
	if st.Problem != problem || st.LocalSHA != localSHA || st.RemoteSHA != remoteSHA {
		st.Problem, st.LocalSHA, st.RemoteSHA = problem, localSHA, remoteSHA
		if err := repo_model.SaveGitHubSyncRef(ctx, st); err != nil {
			return err
		}
	}
	rs.problems = append(rs.problems, fmt.Sprintf("%s: %s", git.RefName(st.RefName).ShortName(), problem))
	return nil
}

func (rs *refSync) syncRef(ctx context.Context, st *repo_model.GitHubSyncRef, l, r string) error {
	b := st.Base
	switch {
	case l == r:
		return rs.save(ctx, st, l)
	case l == "":
		if rs.writes && b == r {
			return nil // deleted here, GitHub keeps it until someone moves it there
		}
		return rs.pull(ctx, st, l, r)
	case r == "":
		switch {
		case b == l:
			return rs.deleteHere(ctx, st, l) // deleted on GitHub and unchanged here
		case b == "" && rs.writes:
			return rs.push(ctx, st, l, r)
		case b == "":
			return nil // a branch of this side only, nothing to follow
		}
		return rs.stop(ctx, st, repo_model.GitHubRefChangedAndGone, l, "")
	case strings.HasPrefix(st.RefName, git.TagPrefix):
		return rs.stop(ctx, st, repo_model.GitHubRefDiverged, l, r) // a tag never moves on its own
	case !rs.writes && b == l && !isAncestor(ctx, rs.repo, l, r):
		return rs.follow(ctx, st, l, r) // rewritten on GitHub, and nothing here would be lost
	case rs.writes && b != "" && ((l != b && isAncestor(ctx, rs.repo, l, b)) || (r != b && isAncestor(ctx, rs.repo, r, b))):
		// a rewind also looks like a fast-forward in the opposite direction
		return rs.stop(ctx, st, repo_model.GitHubRefDiverged, l, r)
	case isAncestor(ctx, rs.repo, l, r):
		return rs.pull(ctx, st, l, r)
	case isAncestor(ctx, rs.repo, r, l):
		if rs.writes {
			return rs.push(ctx, st, l, r)
		}
		return nil // ahead here and nothing is written to GitHub while following it
	}
	return rs.stop(ctx, st, repo_model.GitHubRefDiverged, l, r)
}

// follow takes a force-push made on GitHub, a protected branch here has to allow it
func (rs *refSync) follow(ctx context.Context, st *repo_model.GitHubSyncRef, l, r string) error {
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, rs.repo.ID, git.RefName(st.RefName).BranchName())
	if err != nil {
		return err
	}
	if rule != nil && !rule.CanUserForcePush(ctx, rs.doer, rs.perm) {
		return rs.stop(ctx, st, repo_model.GitHubRefDiverged, l, r)
	}
	before := len(rs.pulled)
	if err := rs.pull(ctx, st, l, r); err != nil {
		return err
	}
	if len(rs.pulled) > before {
		rs.pulled[before].forced = true
	}
	return nil
}

// pull moves a ref here as if the person who connected sync pushed it, with this side's push rules unless GitHub is in charge
func (rs *refSync) pull(ctx context.Context, st *repo_model.GitHubSyncRef, l, r string) error {
	name := git.RefName(st.RefName)
	if name.IsBranch() {
		rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, rs.repo.ID, name.BranchName())
		if err != nil {
			return err
		}
		// GitHub's own rules decide there while it is in charge, a protected main would never move here otherwise
		if rule != nil && !rs.s.Mode.OwnsMerges() && !rule.CanUserPush(ctx, rs.doer, rs.perm) {
			return rs.stop(ctx, st, repo_model.GitHubRefRefused, l, r)
		}
	}
	var old []string
	if l != "" {
		old = []string{l}
	}
	findings, err := secret_service.ScanPush(ctx, rs.repo, nil, []string{r}, old)
	if len(findings) > 0 || secret_service.IsIncompletePushScan(err) {
		return rs.stop(ctx, st, repo_model.GitHubRefSecret, l, r)
	} else if err != nil {
		return err
	}
	expect := l
	if expect == "" {
		expect = git.ObjectFormatFromName(rs.repo.ObjectFormatName).EmptyObjectID().String()
	}
	// compare and swap, so a push that landed here meanwhile is never overwritten
	if _, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(st.RefName, r, expect).WithRepo(rs.repo).RunStdString(ctx); err != nil {
		return nil // moved here meanwhile, the next sync looks again
	}
	rs.pulled = append(rs.pulled, pulledRef{name: st.RefName, old: l, new: r})
	return rs.save(ctx, st, r)
}

func (rs *refSync) deleteHere(ctx context.Context, st *repo_model.GitHubSyncRef, l string) error {
	name := git.RefName(st.RefName)
	if name.IsBranch() {
		protected, err := git_model.IsBranchProtected(ctx, rs.repo.ID, name.BranchName())
		if err != nil {
			return err
		}
		head, err := issues_model.HasUnmergedPullRequestsByHeadInfo(ctx, rs.repo.ID, name.BranchName())
		if err != nil {
			return err
		}
		base, err := issues_model.HasUnmergedPullRequestsByBaseInfo(ctx, rs.repo.ID, name.BranchName())
		if err != nil {
			return err
		}
		if protected || head || base || name.BranchName() == rs.repo.DefaultBranch {
			return rs.stop(ctx, st, repo_model.GitHubRefDeletedRemote, l, "")
		}
	}
	if _, _, err := gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(st.RefName, l).WithRepo(rs.repo).RunStdString(ctx); err != nil {
		return nil
	}
	rs.pulled = append(rs.pulled, pulledRef{name: st.RefName, old: l})
	return rs.save(ctx, st, "")
}

// push never forces, GitHub refuses anything that is not a fast-forward
func (rs *refSync) push(ctx context.Context, st *repo_model.GitHubSyncRef, l, r string) error {
	timeout := time.Duration(setting.Git.Timeout.Mirror) * time.Second
	_, stderr, err := gitcmd.NewCommand("push", "--porcelain").AddDynamicArguments(cloneURL(rs.s), l+":"+st.RefName).
		WithEnv(rs.env).WithTimeout(timeout).WithRepo(rs.repo).RunStdString(ctx)
	if err != nil {
		rs.problems = append(rs.problems, fmt.Sprintf("%s: GitHub refused the push: %s", git.RefName(st.RefName).ShortName(), util.SanitizeCredentialURLs(strings.TrimSpace(stderr))))
		st.Problem, st.LocalSHA, st.RemoteSHA = repo_model.GitHubRefRefused, l, r
		return repo_model.SaveGitHubSyncRef(ctx, st)
	}
	if _, _, err := gitcmd.NewCommand("update-ref").AddDynamicArguments(hiddenPrefix+strings.TrimPrefix(st.RefName, "refs/"), l).WithRepo(rs.repo).RunStdString(ctx); err != nil {
		return err
	}
	return rs.save(ctx, st, l)
}

// afterPull records what arrived like the mirror does, without starting workflows: commits written on GitHub
// must not run here with this repository's secrets
func (rs *refSync) afterPull(ctx context.Context) error {
	if len(rs.pulled) == 0 {
		return nil
	}
	gitRepo, err := git.OpenRepository(ctx, rs.repo)
	if err != nil {
		return err
	}
	defer gitRepo.Close()
	if _, _, err := repo_module.SyncRepoBranchesWithRepo(ctx, rs.repo, gitRepo, rs.doer.ID); err != nil {
		return err
	}
	if rs.repo.IsEmpty {
		if err := rs.leaveEmpty(ctx); err != nil {
			return err
		}
	}
	for _, p := range rs.pulled {
		name := git.RefName(p.name)
		if !name.IsBranch() || p.new == "" {
			continue
		}
		pull_service.AddTestPullRequestTask(pull_service.TestPullRequestOptions{
			RepoID: rs.repo.ID, Doer: user_model.NewActionsUser(), Branch: name.BranchName(),
			IsSync: true, IsForcePush: p.forced, OldCommitID: p.old, NewCommitID: p.new,
		})
	}
	return privatearea.SyncPublicAreas(ctx, rs.repo)
}

func (rs *refSync) leaveEmpty(ctx context.Context) error {
	for _, candidate := range []string{rs.repo.DefaultBranch, setting.Repository.DefaultBranch, "main", "master"} {
		if candidate != "" && revParse(ctx, rs.repo, git.BranchPrefix+candidate) != "" {
			rs.repo.DefaultBranch, rs.repo.IsEmpty = candidate, false
			if err := git.SetDefaultBranch(ctx, rs.repo, candidate); err != nil {
				return err
			}
			return repo_model.UpdateRepositoryColsWithAutoTime(ctx, rs.repo, "default_branch", "is_empty")
		}
	}
	return nil
}

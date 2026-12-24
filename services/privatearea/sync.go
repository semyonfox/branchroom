// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	repo_module "gitea.dev/modules/repository"
	branchroom_service "gitea.dev/services/branchroom"
	pull_service "gitea.dev/services/pull"
)

func listRefs(ctx context.Context, repo git.RepositoryFacade, prefix string) (map[string]string, error) {
	out, _, err := gitcmd.NewCommand("for-each-ref", "--format=%(objectname) %(refname)").AddDynamicArguments(prefix).WithRepo(repo).RunStdString(ctx)
	if err != nil {
		return nil, fmt.Errorf("listRefs: %w", err)
	}
	refs := make(map[string]string)
	for line := range strings.Lines(out) {
		oid, name, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		refs[name] = oid
	}
	return refs, nil
}

// SyncPublic copies the public refs into an area's store, where they are the base of its pull requests
// and tell the publishing guard which commits are public already.
func SyncPublic(ctx context.Context, parent *repo_model.Repository, area *branchroom_model.Area) error {
	return globallock.LockAndDo(ctx, "private-area-sync-"+strconv.FormatInt(area.ID, 10), func(ctx context.Context) error {
		hidden, err := repo_model.GetRepositoryByID(ctx, area.HiddenRepoID)
		if err != nil {
			return err
		}
		before, err := listRefs(ctx, hidden, branchroom_service.AreaPublicRefPrefix)
		if err != nil {
			return err
		}
		public, err := listRefs(ctx, parent, "refs/")
		if err != nil {
			return err
		}
		// a commit that was public once stays public, also after a force push or a deleted branch
		var keep strings.Builder
		kept := make(container.Set[string]) // git refuses to update the same ref twice
		for name, oid := range before {
			if public["refs/"+strings.TrimPrefix(name, branchroom_service.AreaPublicRefPrefix)] != oid && kept.Add(oid) {
				fmt.Fprintf(&keep, "update %s%s %s\n", branchroom_service.AreaOldPublicRefPrefix, oid, oid)
			}
		}
		if keep.Len() > 0 {
			if err := gitcmd.NewCommand("update-ref", "--stdin").WithRepo(hidden).WithStdinBytes([]byte(keep.String())).Run(ctx); err != nil {
				return fmt.Errorf("SyncPublic: %w", err)
			}
		}
		if err := gitcmd.NewCommand("fetch", "--prune", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance").
			AddDynamicArguments(gitrepo.RepoLocalPath(parent), "+refs/*:"+branchroom_service.AreaPublicRefPrefix+"*").
			WithRepo(hidden).RunWithStderr(ctx); err != nil {
			return fmt.Errorf("SyncPublic: %w", err)
		}

		baseRef := git.RefNameFromBranch(parent.DefaultBranch)
		base, exists := public[baseRef.String()]
		if !exists {
			return nil
		}
		current, err := listRefs(ctx, hidden, baseRef.String())
		if err != nil || current[baseRef.String()] == base && !hidden.IsEmpty && hidden.DefaultBranch == parent.DefaultBranch {
			return err
		}
		if err := git.UpdateRef(ctx, hidden, baseRef.String(), base); err != nil {
			return err
		}
		if hidden.IsEmpty || hidden.DefaultBranch != parent.DefaultBranch {
			if !hidden.IsEmpty { // an area only publishes to the public default branch, so its open pull requests move along
				if err := moveOpenPulls(ctx, hidden, parent.DefaultBranch); err != nil {
					return fmt.Errorf("SyncPublic: %w", err)
				}
			}
			hidden.IsEmpty, hidden.DefaultBranch = false, parent.DefaultBranch
			if err := repo_model.UpdateRepositoryColsNoAutoTime(ctx, hidden, "is_empty", "default_branch"); err != nil {
				return err
			}
			if err := git.SetDefaultBranch(ctx, hidden, hidden.DefaultBranch); err != nil {
				return err
			}
		}
		if _, err := repo_module.SyncRepoBranches(ctx, hidden.ID, hidden.OwnerID); err != nil {
			return err
		}
		holder, err := user_model.GetUserByID(ctx, hidden.OwnerID)
		if err != nil {
			return err
		}
		pull_service.AddTestPullRequestTask(pull_service.TestPullRequestOptions{RepoID: hidden.ID, Doer: holder, Branch: parent.DefaultBranch, NewCommitID: base})
		return nil
	})
}

// SyncPublicAreas follows a push to the public repository.
func SyncPublicAreas(ctx context.Context, parent *repo_model.Repository) error {
	areas, err := branchroom_model.FindAreasByRepoID(ctx, parent.ID)
	if err != nil {
		return err
	}
	for _, area := range areas {
		if area.Kind == branchroom_model.AreaKindBranch {
			if err := SyncPublic(ctx, parent, area); err != nil {
				return err
			}
		}
	}
	return nil
}

func moveOpenPulls(ctx context.Context, hidden *repo_model.Repository, branch string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		var pulls []*issues_model.PullRequest
		if err := db.GetEngine(ctx).Where("base_repo_id = ? AND base_branch = ? AND has_merged = ?", hidden.ID, hidden.DefaultBranch, false).Find(&pulls); err != nil {
			return err
		}
		for _, pr := range pulls {
			pr.BaseBranch = branch
			if err := pr.UpdateCols(ctx, "base_branch"); err != nil {
				return err
			}
			if err := pr.LoadIssue(ctx); err != nil {
				return err
			}
			if err := issues_model.RecalculateReviewsOfficial(ctx, pr.Issue); err != nil {
				return err
			}
		}
		return nil
	})
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mirror

import (
	"context"
	"errors"
	"fmt"
	"slices"

	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	repo_service "gitea.dev/services/repository"
)

var (
	ErrFinalPullFailed     = errors.New("the last pull from the mirror source failed")
	ErrGitHubSyncConnected = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.settings.make_primary_github_sync")
)

// MakePrimary turns a pull mirror into a regular repository that pushes to pushAddr, the source it used to pull from
func MakePrimary(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pushAddr string) error {
	if err := repo.LoadOwner(ctx); err != nil {
		return err
	}
	if _, err := repo_service.UseOwnerSSHKey(ctx, doer, repo.Owner, pushAddr); err != nil {
		return err
	}
	if s, err := repo_model.GetGitHubSync(ctx, repo.ID); err != nil {
		return err
	} else if s.Connected() {
		return ErrGitHubSyncConnected
	}
	// the push mirror overwrites the source, so nothing there may be newer than what is here
	if !SyncPullMirror(ctx, repo.ID) {
		return ErrFinalPullFailed
	}

	if err := ConvertToRegular(ctx, repo); err != nil {
		return fmt.Errorf("MakePrimary: %w", err)
	}

	pushMirror, err := CreatePushMirror(ctx, doer, repo, pushAddr, setting.Mirror.DefaultInterval, true)
	if err != nil {
		return fmt.Errorf("MakePrimary: %w", err)
	}
	AddPushMirrorToQueue(pushMirror.ID)
	return nil
}

// ConvertToRegular stops pulling and makes the mirror a repository that takes pushes, with the units a mirror lacks
func ConvertToRegular(ctx context.Context, repo *repo_model.Repository) error {
	repo.IsMirror = false
	if _, err := repo_service.CleanUpMigrateInfo(ctx, repo); err != nil {
		return fmt.Errorf("ConvertToRegular: %w", err)
	}
	if err := repo_model.DeleteRepoPullMirror(ctx, repo.ID); err != nil {
		return fmt.Errorf("ConvertToRegular: %w", err)
	}
	audit.Record(ctx, audit_model.RepositoryConvertMirror, repo)

	// a mirror is created without the units only a writable repository needs, such as pull requests
	var units []repo_model.RepoUnit
	for _, tp := range unit.DefaultRepoUnits {
		switch {
		case slices.Contains(unit.DefaultMirrorRepoUnits, tp), repo.UnitEnabled(ctx, tp):
		case tp == unit.TypePullRequests:
			units = append(units, repo_model.DefaultPullRequestsUnit(repo.ID))
		default:
			units = append(units, repo_model.RepoUnit{RepoID: repo.ID, Type: tp})
		}
	}
	if len(units) > 0 {
		if err := repo_service.UpdateRepositoryUnits(ctx, repo, units, nil); err != nil {
			return fmt.Errorf("ConvertToRegular: %w", err)
		}
	}
	return nil
}

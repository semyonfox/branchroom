// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/container"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// ActionRunnerRequirement limits every job of a repository to the runners of one group.
// It has its own table because the settings of the Actions unit are lost when Actions is turned off
type ActionRunnerRequirement struct {
	RepoID  int64 `xorm:"pk"`
	GroupID int64 `xorm:"INDEX NOT NULL"`
}

func (ActionRunnerRequirement) TableName() string { return "branchroom_runner_requirement" }

func init() {
	db.RegisterModel(new(ActionRunnerRequirement))
}

// noOtherGroupRequiredCond skips the waiting jobs whose repository requires a group other than groupID
func noOtherGroupRequiredCond(groupID int64) builder.Cond {
	return builder.NotExists(builder.Select("1").From("branchroom_runner_requirement").
		Where(builder.Expr("branchroom_runner_requirement.repo_id = `action_run_job`.repo_id").
			And(builder.Neq{"branchroom_runner_requirement.group_id": groupID})))
}

// RequiredRunnerGroupID returns the group the repository's jobs must run on, 0 if any runner will do.
// The group may no longer exist or serve the repository, then no runner may take its jobs
func RequiredRunnerGroupID(ctx context.Context, repoID int64) (int64, error) {
	var requirement ActionRunnerRequirement
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Get(&requirement)
	return requirement.GroupID, err
}

func FindReposRequiringRunnerGroup(ctx context.Context, group *ActionRunnerGroup) (repo_model.RepositoryList, error) {
	var repos repo_model.RepositoryList
	return repos, db.GetEngine(ctx).Cols("repository.id", "repository.owner_name", "repository.name").
		Join("INNER", "branchroom_runner_requirement", "branchroom_runner_requirement.repo_id = repository.id").
		Where("branchroom_runner_requirement.group_id = ?", group.ID).Asc("repository.lower_name").Find(&repos)
}

// SetReposRequiringRunnerGroup makes the group the only one the repositories may use and lifts that rule from all others requiring the group.
// Only call it for someone who manages the group
func SetReposRequiringRunnerGroup(ctx context.Context, group *ActionRunnerGroup, repoIDs []int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		var current []int64
		if err := db.GetEngine(ctx).Table("branchroom_runner_requirement").Where("group_id = ?", group.ID).Cols("repo_id").Find(&current); err != nil {
			return err
		}
		added, removed := container.SetOf(repoIDs...), container.SetOf(current...)
		added.RemoveFromSlice(current)
		removed.RemoveFromSlice(repoIDs)
		for repoID := range removed {
			if _, err := db.GetEngine(ctx).Where("repo_id = ? AND group_id = ?", repoID, group.ID).Delete(new(ActionRunnerRequirement)); err != nil {
				return err
			}
		}
		for repoID := range added {
			if err := requireRunnerGroup(ctx, group, repoID); err != nil {
				return err
			}
		}
		changed := append(added.Values(), removed.Values()...)
		if len(changed) == 0 {
			return nil
		}
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, changed)
		if err != nil {
			return err
		}
		for _, repo := range repos {
			if err := IncreaseTaskVersion(ctx, repo.OwnerID, repo.ID); err != nil { // other runners may take its jobs now
				return err
			}
		}
		return nil
	})
}

func requireRunnerGroup(ctx context.Context, group *ActionRunnerGroup, repoID int64) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return err
	}
	granted, err := db.Exist[ActionRunnerGroup](ctx, builder.Eq{"id": group.ID}.And(groupGrantsCond(builder.Eq{"repo_id": repoID})))
	if err != nil {
		return err
	}
	if !granted || group.OwnerID != 0 && group.OwnerID != repo.OwnerID {
		return util.NewPermissionDeniedErrorf("the repository can't use the runner group")
	}
	currentID, err := RequiredRunnerGroupID(ctx, repoID)
	if err != nil {
		return err
	}
	if currentID != 0 {
		current, exists, err := db.GetByID[ActionRunnerGroup](ctx, currentID)
		if err != nil {
			return err
		}
		if exists && current.OwnerID == 0 && group.OwnerID != 0 {
			return util.NewPermissionDeniedErrorf("the site requires another runner group for the repository")
		}
		_, err = db.GetEngine(ctx).ID(repoID).Cols("group_id").Update(&ActionRunnerRequirement{GroupID: group.ID})
		return err
	}
	return db.Insert(ctx, &ActionRunnerRequirement{RepoID: repoID, GroupID: group.ID})
}

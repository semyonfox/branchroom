// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"context"
	"fmt"
	"slices"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/models/webhook"
	"gitea.dev/modules/git/gitcmd"
)

func setUpHiddenRepository(ctx context.Context, parent, hidden *repo_model.Repository, holder *user_model.User) error {
	if err := parent.LoadUnits(ctx); err != nil {
		return err
	}
	units := make([]repo_model.RepoUnit, 0, 4)
	for _, parentUnit := range parent.Units {
		switch parentUnit.Type {
		case unit.TypeActions:
			cfg := *parentUnit.ActionsConfig()
			cfg.CollaborativeOwnerIDs = nil
			units = append(units, repo_model.RepoUnit{RepoID: hidden.ID, Type: parentUnit.Type, Config: &cfg})
		case unit.TypeIssues, unit.TypePullRequests:
			units = append(units, repo_model.RepoUnit{RepoID: hidden.ID, Type: parentUnit.Type, Config: parentUnit.Config})
		}
	}
	units = append(units, repo_model.RepoUnit{RepoID: hidden.ID, Type: unit.TypeCode})
	for _, tp := range []unit.Type{unit.TypeIssues, unit.TypePullRequests} { // private work needs both even where the repository switched them off
		if !slices.ContainsFunc(units, func(u repo_model.RepoUnit) bool { return u.Type == tp }) {
			newUnit := repo_model.RepoUnit{RepoID: hidden.ID, Type: tp, Config: &repo_model.IssuesConfig{EnableTimetracker: false, EnableDependencies: true}}
			if tp == unit.TypePullRequests {
				newUnit = repo_model.DefaultPullRequestsUnit(hidden.ID)
			}
			units = append(units, newUnit)
		}
	}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", hidden.ID).Delete(new(repo_model.RepoUnit)); err != nil {
			return err
		}
		if err := db.Insert(ctx, units); err != nil {
			return err
		}
		// an administrator's default webhooks must not hear about private work
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", hidden.ID).Delete(new(webhook.Webhook)); err != nil {
			return err
		}
		return repo_model.WatchRepoAuto(ctx, holder, hidden, false)
	}); err != nil {
		return fmt.Errorf("setUpHiddenRepository: %w", err)
	}
	hidden.Units = nil
	// the publishing guard recognises private commits by finding them here, so a deleted branch must leave them behind
	return gitcmd.NewCommand("config", "gc.pruneExpire", "never").WithRepo(hidden).Run(ctx)
}

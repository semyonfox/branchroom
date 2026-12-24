// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"maps"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/audit"
)

// the audit log is readable by more people than the values, so entries only carry names

func recordEnvironmentRules(ctx context.Context, doer *user_model.User, action audit_model.Action, repo *repo_model.Repository, env *actions_model.ActionEnvironment) {
	audit.RecordAs(ctx, doer, action, repo, "environment", env.Name, "require_approval", env.RequireApproval, "branches", env.Branches, "pull_access", env.PullAccess.ToString())
}

func CreateEnvironment(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment) error {
	if err := actions_model.CreateEnvironment(ctx, env); err != nil {
		return err
	}
	recordEnvironmentRules(ctx, doer, audit_model.EnvironmentCreate, repo, env)
	return nil
}

func UpdateEnvironmentRules(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment) error {
	if err := actions_model.UpdateEnvironmentSettings(ctx, env); err != nil {
		return err
	}
	recordEnvironmentRules(ctx, doer, audit_model.EnvironmentRules, repo, env)
	return nil
}

func DeleteEnvironment(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment) error {
	if err := actions_model.DeleteEnvironment(ctx, env); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.EnvironmentDelete, repo, "environment", env.Name)
	return nil
}

func ChangeEnvironmentValues(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment, set map[string]string, remove []string) error {
	if _, err := actions_model.ChangeEnvironmentValues(ctx, env, doer.ID, set, remove); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.EnvironmentValues, repo, "environment", env.Name,
		"set", strings.Join(slices.Sorted(maps.Keys(set)), ", "), "removed", strings.Join(remove, ", "), "revision", env.Revision)
	return nil
}

func RollbackEnvironment(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment, revision int64) error {
	if _, err := actions_model.RollbackEnvironment(ctx, env, doer.ID, revision); err != nil {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.EnvironmentRollback, repo, "environment", env.Name, "revision", revision)
	return nil
}

func CreateEnvironmentToken(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment, name string, expires timeutil.TimeStamp) (*actions_model.ActionEnvironmentToken, string, error) {
	t, token, err := actions_model.CreateEnvironmentToken(ctx, env, doer.ID, name, expires)
	if err != nil {
		return nil, "", err
	}
	audit.RecordAs(ctx, doer, audit_model.EnvironmentTokenAdd, repo, "environment", env.Name, "token", t.Name)
	return t, token, nil
}

func DeleteEnvironmentToken(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, env *actions_model.ActionEnvironment, tokenID int64) error {
	tokens, err := actions_model.FindEnvironmentTokens(ctx, env.ID)
	if err != nil {
		return err
	}
	if err := actions_model.DeleteEnvironmentToken(ctx, env.ID, tokenID); err != nil {
		return err
	}
	name := ""
	if i := slices.IndexFunc(tokens, func(t *actions_model.ActionEnvironmentToken) bool { return t.ID == tokenID }); i >= 0 {
		name = tokens[i].Name
	}
	audit.RecordAs(ctx, doer, audit_model.EnvironmentTokenRemove, repo, "environment", env.Name, "token", name)
	return nil
}

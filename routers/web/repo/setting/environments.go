// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/perm"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
)

const tplRepoActions templates.TplName = "repo/settings/actions/actions"

func environmentsLink(ctx *context.Context) string {
	return ctx.Repo.RepoLink + "/settings/actions/environments"
}

func Environments(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("environments.title")
	ctx.Data["PageType"] = "environments"
	ctx.Data["PageIsActionsSettingsEnvironments"] = true
	envs, err := actions_model.FindEnvironments(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	counts := make(map[int64]int, len(envs))
	for _, env := range envs {
		names, err := actions_model.EnvironmentValueNames(ctx, env)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		counts[env.ID] = len(names)
	}
	ctx.Data["Environments"] = envs
	ctx.Data["ValueCounts"] = counts
	ctx.HTML(http.StatusOK, tplRepoActions)
}

// EnvironmentsNewPost creates an environment that only admins read outside CI and only the default branch deploys to, until its rules say otherwise
func EnvironmentsNewPost(ctx *context.Context) {
	name, err := actions_model.NormalizeEnvironmentName(ctx.FormString("name"))
	if err == nil {
		err = actions_service.CreateEnvironment(ctx, ctx.Doer, ctx.Repo.Repository, &actions_model.ActionEnvironment{RepoID: ctx.Repo.Repository.ID, Name: name, PullAccess: perm.AccessModeAdmin, Branches: ctx.Repo.Repository.DefaultBranch})
	}
	if err != nil {
		ctx.Flash.Error(environmentError(ctx, err))
		ctx.Redirect(environmentsLink(ctx))
		return
	}
	ctx.Redirect(environmentsLink(ctx) + "/" + name)
}

// environmentError shows what a person can fix and hides the rest
func environmentError(ctx *context.Context, err error) string {
	if msg, _ := util.ErrorUnwrapForUser(err); msg != "" {
		return msg
	}
	log.Error("environment settings: %v", err)
	return ctx.Locale.TrString("environments.error")
}

func environmentFromPath(ctx *context.Context) *actions_model.ActionEnvironment {
	env, err := actions_model.GetEnvironment(ctx, ctx.Repo.Repository.ID, ctx.PathParam("environment"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound()
		return nil
	} else if err != nil {
		ctx.ServerErrorAuto(err)
		return nil
	}
	return env
}

type environmentRevisionRow struct {
	*actions_model.EnvironmentRevision
	Author *user_model.User
}

type environmentAccessRow struct {
	*actions_model.ActionEnvironmentAccess
	Doer *user_model.User
}

func Environment(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	ctx.Data["Title"] = env.Name
	ctx.Data["PageType"] = "environment"
	ctx.Data["PageIsActionsSettingsEnvironments"] = true
	ctx.Data["Environment"] = env
	ctx.Data["EnvironmentLink"] = environmentsLink(ctx) + "/" + env.Name
	ctx.Data["ValueMaxLength"] = actions_model.EnvironmentValueMaxLength
	ctx.Data["CanEncryptValues"] = setting.HasSecretKey()

	values, err := actions_model.EnvironmentValueNames(ctx, env)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Values"] = values
	names := make([]string, 0, len(values))
	for _, v := range values {
		names = append(names, v.Name)
	}
	missing, err := actions_service.MissingFromRepoManifest(ctx, ctx.Repo.Repository, env.Name, names)
	if err != nil {
		// a broken manifest must not hide the page that fixes the values
		ctx.Data["ManifestError"] = err.Error()
	}
	ctx.Data["Missing"] = missing
	ctx.Data["ManifestPath"] = actions_service.EnvironmentManifestPath

	revisions, err := actions_model.EnvironmentRevisions(ctx, env)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	accesses, err := actions_model.FindEnvironmentAccesses(ctx, env.ID, 50)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	userIDs := make([]int64, 0, len(revisions)+len(accesses))
	for _, r := range revisions {
		userIDs = append(userIDs, r.CreatedByID)
	}
	for _, a := range accesses {
		userIDs = append(userIDs, a.DoerID)
	}
	users, err := user_model.GetUsersMapByIDs(ctx, userIDs)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	revisionRows := make([]*environmentRevisionRow, 0, len(revisions))
	for _, r := range revisions {
		revisionRows = append(revisionRows, &environmentRevisionRow{EnvironmentRevision: r, Author: users[r.CreatedByID]})
	}
	accessRows := make([]*environmentAccessRow, 0, len(accesses))
	for _, a := range accesses {
		accessRows = append(accessRows, &environmentAccessRow{ActionEnvironmentAccess: a, Doer: users[a.DoerID]})
	}
	ctx.Data["Revisions"] = revisionRows
	ctx.Data["Accesses"] = accessRows

	tokens, err := actions_model.FindEnvironmentTokens(ctx, env.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["Tokens"] = tokens
	ctx.Data["Now"] = timeutil.TimeStampNow()
	ctx.HTML(http.StatusOK, tplRepoActions)
}

func redirectToEnvironment(ctx *context.Context, env *actions_model.ActionEnvironment, err error, success string) {
	if err != nil {
		ctx.Flash.Error(environmentError(ctx, err))
	} else if success != "" {
		ctx.Flash.Success(success)
	}
	ctx.Redirect(environmentsLink(ctx) + "/" + env.Name)
}

func EnvironmentRulesPost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	env.RequireApproval = ctx.FormBool("require_approval")
	env.Branches = strings.TrimSpace(ctx.FormString("branches"))
	mode, ok := map[string]perm.AccessMode{"none": perm.AccessModeNone, "read": perm.AccessModeRead, "write": perm.AccessModeWrite, "admin": perm.AccessModeAdmin}[ctx.FormString("pull_access")]
	err := actions_model.ValidateEnvironmentBranches(env.Branches)
	if err == nil && !ok {
		err = util.NewInvalidArgumentErrorf("choose who can pull values")
	}
	if err == nil {
		env.PullAccess = mode
		err = actions_service.UpdateEnvironmentRules(ctx, ctx.Doer, ctx.Repo.Repository, env)
	}
	redirectToEnvironment(ctx, env, err, ctx.Locale.TrString("environments.rules.saved"))
}

func EnvironmentValuePost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	name, value := strings.TrimSpace(ctx.FormString("name")), ctx.FormString("value")
	set := map[string]string{name: value}
	err := actions_service.ValidateEnvironmentChange(set, nil)
	if err == nil {
		err = actions_service.ChangeEnvironmentValues(ctx, ctx.Doer, ctx.Repo.Repository, env, set, nil)
	}
	redirectToEnvironment(ctx, env, err, ctx.Locale.TrString("environments.values.saved", name))
}

// EnvironmentValueRemovePost removes one value as a new revision, the history keeps it for a rollback
func EnvironmentValueRemovePost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	err := actions_service.ChangeEnvironmentValues(ctx, ctx.Doer, ctx.Repo.Repository, env, nil, []string{ctx.FormString("name")})
	if err != nil {
		ctx.Flash.Error(environmentError(ctx, err))
	}
	ctx.JSONRedirect(environmentsLink(ctx) + "/" + env.Name)
}

// EnvironmentRollbackPost restores an earlier revision's values as a new revision
func EnvironmentRollbackPost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	revision := ctx.FormInt64("revision")
	if err := actions_service.RollbackEnvironment(ctx, ctx.Doer, ctx.Repo.Repository, env, revision); err != nil {
		ctx.Flash.Error(environmentError(ctx, err))
	} else {
		ctx.Flash.Success(ctx.Locale.TrString("environments.history.restored", revision))
	}
	ctx.JSONRedirect(environmentsLink(ctx) + "/" + env.Name)
}

// EnvironmentTokenPost creates a token and shows it once
func EnvironmentTokenPost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	var expires timeutil.TimeStamp
	if days := ctx.FormInt("expires_in_days"); days > 0 {
		expires = timeutil.TimeStamp(time.Now().AddDate(0, 0, days).Unix())
	}
	_, token, err := actions_service.CreateEnvironmentToken(ctx, ctx.Doer, ctx.Repo.Repository, env, ctx.FormString("name"), expires)
	if err == nil {
		ctx.Flash.Info(ctx.Locale.TrString("environments.tokens.created", token))
	}
	redirectToEnvironment(ctx, env, err, "")
}

// EnvironmentTokenDeletePost revokes a token at once
func EnvironmentTokenDeletePost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if err := actions_service.DeleteEnvironmentToken(ctx, ctx.Doer, ctx.Repo.Repository, env, ctx.FormInt64("id")); err != nil {
		ctx.Flash.Error(environmentError(ctx, err))
	}
	ctx.JSONRedirect(environmentsLink(ctx) + "/" + env.Name)
}

// EnvironmentDeletePost deletes the environment with its values and history
func EnvironmentDeletePost(ctx *context.Context) {
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if err := actions_service.DeleteEnvironment(ctx, ctx.Doer, ctx.Repo.Repository, env); err != nil {
		ctx.Flash.Error(environmentError(ctx, err))
		ctx.JSONRedirect(environmentsLink(ctx) + "/" + env.Name)
		return
	}
	ctx.Flash.Success(ctx.Locale.TrString("environments.deleted", env.Name))
	ctx.JSONRedirect(environmentsLink(ctx))
}

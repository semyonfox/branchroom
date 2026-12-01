// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/perm"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

var pullAccessNames = map[string]perm.AccessMode{"none": perm.AccessModeNone, "read": perm.AccessModeRead, "write": perm.AccessModeWrite, "admin": perm.AccessModeAdmin}

func pullAccessName(mode perm.AccessMode) string {
	for name, m := range pullAccessNames {
		if m == mode {
			return name
		}
	}
	return "admin" // owner access is stored as admin, nothing else is accepted
}

func toAPIEnvironment(ctx *context.APIContext, env *actions_model.ActionEnvironment) *api.Environment {
	names, err := actions_model.EnvironmentValueNames(ctx, env)
	if err != nil {
		ctx.APIErrorInternal(err)
		return nil
	}
	values := make([]*api.EnvironmentValueName, 0, len(names))
	for _, n := range names {
		values = append(values, &api.EnvironmentValueName{Name: n.Name, Revision: n.Revision, Updated: n.CreatedUnix.AsTime()})
	}
	missing, err := actions_service.MissingFromRepoManifest(ctx, ctx.Repo.Repository, env.Name, valueNames(names))
	if err != nil {
		ctx.APIErrorInternal(err)
		return nil
	}
	branches := []string{}
	for line := range strings.SplitSeq(env.Branches, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			branches = append(branches, line)
		}
	}
	return &api.Environment{
		Name:            env.Name,
		RequireApproval: env.RequireApproval,
		Branches:        branches,
		PullAccess:      pullAccessName(env.PullAccess),
		Revision:        env.Revision,
		Values:          values,
		Missing:         nonNil(missing),
		Created:         env.CreatedUnix.AsTime(),
		Updated:         env.UpdatedUnix.AsTime(),
	}
}

// environmentFromPath loads the environment named in the path, writing a 404 when there is none
func environmentFromPath(ctx *context.APIContext) *actions_model.ActionEnvironment {
	env, err := actions_model.GetEnvironment(ctx, ctx.Repo.Repository.ID, ctx.PathParam("environment"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return nil
	}
	return env
}

// ListEnvironments lists a repository's environments
func ListEnvironments(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/environments repository repoListEnvironments
	// ---
	// summary: List a repository's environments
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/EnvironmentList"
	//   default:
	//     "$ref": "#/responses/error"
	envs, err := actions_model.FindEnvironments(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	result := make([]*api.Environment, 0, len(envs))
	for _, env := range envs {
		apiEnv := toAPIEnvironment(ctx, env)
		if ctx.Written() {
			return
		}
		result = append(result, apiEnv)
	}
	ctx.JSON(http.StatusOK, result)
}

// GetEnvironment returns one environment and the names of its values
func GetEnvironment(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/environments/{environment} repository repoGetEnvironment
	// ---
	// summary: Get an environment and the names of its values
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/Environment"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	apiEnv := toAPIEnvironment(ctx, env)
	if ctx.Written() {
		return
	}
	ctx.JSON(http.StatusOK, apiEnv)
}

// CreateOrUpdateEnvironment creates an environment or changes its rules
func CreateOrUpdateEnvironment(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/environments/{environment} repository repoCreateOrUpdateEnvironment
	// ---
	// summary: Create an environment or change its rules
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/CreateOrUpdateEnvironmentOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Environment"
	//   "201":
	//     "$ref": "#/responses/Environment"
	//   default:
	//     "$ref": "#/responses/error"
	opts := web.GetForm[*api.CreateOrUpdateEnvironmentOption](ctx)
	name, err := actions_model.NormalizeEnvironmentName(ctx.PathParam("environment"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	env, err := actions_model.GetEnvironment(ctx, ctx.Repo.Repository.ID, name)
	created := false
	switch {
	case err == nil:
	case errors.Is(err, util.ErrNotExist):
		created = true
		// only the default branch may deploy until someone widens it, so a branch an agent pushed can't read values
		env = &actions_model.ActionEnvironment{RepoID: ctx.Repo.Repository.ID, Name: name, PullAccess: perm.AccessModeAdmin, Branches: ctx.Repo.Repository.DefaultBranch}
	default:
		ctx.APIErrorInternal(err)
		return
	}
	if opts.RequireApproval != nil {
		env.RequireApproval = *opts.RequireApproval
	}
	if opts.Branches != nil {
		env.Branches = strings.Join(*opts.Branches, "\n")
		if err := actions_model.ValidateEnvironmentBranches(env.Branches); err != nil {
			ctx.APIErrorAuto(err)
			return
		}
	}
	if opts.PullAccess != nil {
		mode, ok := pullAccessNames[*opts.PullAccess]
		if !ok {
			ctx.APIError(http.StatusUnprocessableEntity, "pull_access must be none, read, write or admin")
			return
		}
		env.PullAccess = mode
	}
	if created {
		err = actions_model.CreateEnvironment(ctx, env)
	} else {
		err = actions_model.UpdateEnvironmentSettings(ctx, env)
	}
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	apiEnv := toAPIEnvironment(ctx, env)
	if ctx.Written() {
		return
	}
	ctx.JSON(util.Iif(created, http.StatusCreated, http.StatusOK), apiEnv)
}

// DeleteEnvironment deletes an environment with its values and history
func DeleteEnvironment(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/environments/{environment} repository repoDeleteEnvironment
	// ---
	// summary: Delete an environment with its values and history
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if err := actions_model.DeleteEnvironment(ctx, env); err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// PullEnvironmentValues returns the decrypted values
func PullEnvironmentValues(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/environments/{environment}/values repository repoPullEnvironmentValues
	// ---
	// summary: Read an environment's values. Every read is recorded
	// produces:
	// - application/json
	// - text/plain
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// - name: revision
	//   in: query
	//   description: an earlier revision, the current one when left out
	//   type: integer
	// - name: format
	//   in: query
	//   description: json, dotenv or shell
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/EnvironmentValues"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	allowed, err := actions_service.CanPullEnvironment(ctx, env, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if !allowed {
		ctx.APIError(http.StatusForbidden, "you may not read the values of this environment")
		return
	}
	revision := ctx.FormInt64("revision")
	values, err := actions_service.PullEnvironmentValues(ctx, env, ctx.Doer, revision)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	WriteEnvironmentValues(ctx.Base, ctx.FormString("format"), env.Name, util.Iif(revision == 0, env.Revision, revision), values)
}

// WriteEnvironmentValues answers in the format a tool asked for, so curl can feed a file or a shell directly
func WriteEnvironmentValues(ctx *context.Base, format, envName string, revision int64, values map[string]string) {
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	switch format {
	case "", "json":
		ctx.JSON(http.StatusOK, &api.EnvironmentValues{Environment: envName, Revision: revision, Values: values})
	case "dotenv", "shell":
		ctx.PlainText(http.StatusOK, actions_service.FormatEnvironmentValues(format, values))
	default:
		ctx.HTTPError(http.StatusUnprocessableEntity, "format must be json, dotenv or shell")
	}
}

// ChangeEnvironmentValues sets and removes values as one new revision
func ChangeEnvironmentValues(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/environments/{environment}/values repository repoChangeEnvironmentValues
	// ---
	// summary: Set and remove values as one new revision
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/ChangeEnvironmentValuesOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Environment"
	//   default:
	//     "$ref": "#/responses/error"
	opts := web.GetForm[*api.ChangeEnvironmentValuesOption](ctx)
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if opts.Revision != 0 && opts.Revision != env.Revision {
		ctx.APIError(http.StatusConflict, "the environment changed since that revision")
		return
	}
	if err := actions_service.ValidateEnvironmentChange(opts.Set, opts.Remove); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	if _, err := actions_model.ChangeEnvironmentValues(ctx, env, ctx.Doer.ID, opts.Set, opts.Remove); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	apiEnv := toAPIEnvironment(ctx, env)
	if ctx.Written() {
		return
	}
	ctx.JSON(http.StatusOK, apiEnv)
}

// ListEnvironmentRevisions lists what each revision changed, without values
func ListEnvironmentRevisions(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/environments/{environment}/revisions repository repoListEnvironmentRevisions
	// ---
	// summary: List what each revision of an environment changed, without values
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/EnvironmentRevisionList"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	revisions, err := actions_model.EnvironmentRevisions(ctx, env)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	users, err := loadUsers(ctx, revisions, func(r *actions_model.EnvironmentRevision) int64 { return r.CreatedByID })
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	result := make([]*api.EnvironmentRevision, 0, len(revisions))
	for _, r := range revisions {
		result = append(result, &api.EnvironmentRevision{
			Revision: r.Revision, Set: nonNil(r.Set), Removed: nonNil(r.Removed), Author: convert.ToUser(ctx, users[r.CreatedByID], ctx.Doer), Created: r.CreatedUnix.AsTime(),
		})
	}
	ctx.JSON(http.StatusOK, result)
}

func valueNames(values []*actions_model.ActionEnvironmentValue) []string {
	names := make([]string, 0, len(values))
	for _, v := range values {
		names = append(names, v.Name)
	}
	return names
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func loadUsers[T any](ctx *context.APIContext, items []T, id func(T) int64) (map[int64]*user_model.User, error) {
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		if n := id(item); n > 0 && !slices.Contains(ids, n) {
			ids = append(ids, n)
		}
	}
	return user_model.GetUsersMapByIDs(ctx, ids)
}

// RollbackEnvironment restores an earlier revision's values as a new revision
func RollbackEnvironment(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/environments/{environment}/rollback repository repoRollbackEnvironment
	// ---
	// summary: Restore an earlier revision's values as a new revision
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/RollbackEnvironmentOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Environment"
	//   default:
	//     "$ref": "#/responses/error"
	opts := web.GetForm[*api.RollbackEnvironmentOption](ctx)
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if _, err := actions_model.RollbackEnvironment(ctx, env, ctx.Doer.ID, opts.Revision); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	apiEnv := toAPIEnvironment(ctx, env)
	if ctx.Written() {
		return
	}
	ctx.JSON(http.StatusOK, apiEnv)
}

// ListEnvironmentAccess lists the latest times values left the server
func ListEnvironmentAccess(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/environments/{environment}/access repository repoListEnvironmentAccess
	// ---
	// summary: List the latest 200 times an environment's values were read
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/EnvironmentAccessList"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	accesses, err := actions_model.FindEnvironmentAccesses(ctx, env.ID, 200)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	users, err := loadUsers(ctx, accesses, func(a *actions_model.ActionEnvironmentAccess) int64 { return a.DoerID })
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	result := make([]*api.EnvironmentAccess, 0, len(accesses))
	for _, a := range accesses {
		var doer *api.User
		if u := users[a.DoerID]; u != nil {
			doer = convert.ToUser(ctx, u, ctx.Doer)
		}
		result = append(result, &api.EnvironmentAccess{Kind: a.Kind, Revision: a.Revision, Doer: doer, TokenID: a.TokenID, TaskID: a.TaskID, Created: a.CreatedUnix.AsTime()})
	}
	ctx.JSON(http.StatusOK, result)
}

func toAPIEnvironmentToken(t *actions_model.ActionEnvironmentToken) *api.EnvironmentToken {
	result := &api.EnvironmentToken{ID: t.ID, Name: t.Name, LastEight: t.TokenLastEight, Created: t.CreatedUnix.AsTime()}
	if t.ExpiresUnix != 0 {
		expires := t.ExpiresUnix.AsTime()
		result.Expires = &expires
	}
	if t.LastUsedUnix != 0 {
		used := t.LastUsedUnix.AsTime()
		result.LastUsed = &used
	}
	return result
}

// ListEnvironmentTokens lists the tokens that can read an environment
func ListEnvironmentTokens(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/environments/{environment}/tokens repository repoListEnvironmentTokens
	// ---
	// summary: List the tokens that can read an environment
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/EnvironmentTokenList"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	tokens, err := actions_model.FindEnvironmentTokens(ctx, env.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	result := make([]*api.EnvironmentToken, 0, len(tokens))
	for _, t := range tokens {
		result = append(result, toAPIEnvironmentToken(t))
	}
	ctx.JSON(http.StatusOK, result)
}

// CreateEnvironmentToken creates a token for a server or another CI to read the environment
func CreateEnvironmentToken(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/environments/{environment}/tokens repository repoCreateEnvironmentToken
	// ---
	// summary: Create a token that can read one environment, for a server or another CI
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/CreateEnvironmentTokenOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/EnvironmentToken"
	//   default:
	//     "$ref": "#/responses/error"
	opts := web.GetForm[*api.CreateEnvironmentTokenOption](ctx)
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if opts.ExpiresInDays < 0 {
		ctx.APIError(http.StatusUnprocessableEntity, "expires_in_days can't be negative")
		return
	}
	var expires timeutil.TimeStamp
	if opts.ExpiresInDays > 0 {
		expires = timeutil.TimeStamp(time.Now().AddDate(0, 0, opts.ExpiresInDays).Unix())
	}
	t, token, err := actions_model.CreateEnvironmentToken(ctx, env, ctx.Doer.ID, opts.Name, expires)
	if err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	result := toAPIEnvironmentToken(t)
	result.Token = token
	ctx.JSON(http.StatusCreated, result)
}

// DeleteEnvironmentToken revokes an environment token
func DeleteEnvironmentToken(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/environments/{environment}/tokens/{id} repository repoDeleteEnvironmentToken
	// ---
	// summary: Revoke an environment token
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: environment
	//   in: path
	//   description: name of the environment
	//   type: string
	//   required: true
	// - name: id
	//   in: path
	//   description: id of the token
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	env := environmentFromPath(ctx)
	if ctx.Written() {
		return
	}
	if err := actions_model.DeleteEnvironmentToken(ctx, env.ID, ctx.PathParamInt64("id")); err != nil {
		ctx.APIErrorAuto(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

func runFromPath(ctx *context.APIContext) *actions_model.ActionRun {
	run, err := actions_model.GetRunByRepoAndID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("run"))
	if err != nil {
		ctx.APIErrorAuto(err)
		return nil
	}
	return run
}

// ListPendingDeployments lists the environments a run waits on for approval
func ListPendingDeployments(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/actions/runs/{run}/pending_deployments repository repoListPendingDeployments
	// ---
	// summary: List the environments a run waits on for approval
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: run
	//   in: path
	//   description: id of the run
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PendingDeploymentList"
	//   default:
	//     "$ref": "#/responses/error"
	run := runFromPath(ctx)
	if ctx.Written() {
		return
	}
	pending, err := actions_model.FindPendingDeployments(ctx, run)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	canDecide, err := actions_service.CanDecideDeployment(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	result := make([]*api.PendingDeployment, 0, len(pending))
	for _, p := range pending {
		ids := make([]int64, 0, len(p.Jobs))
		for _, job := range p.Jobs {
			ids = append(ids, job.ID)
		}
		result = append(result, &api.PendingDeployment{Environment: p.Environment.Name, JobIDs: ids, CanDecide: canDecide})
	}
	ctx.JSON(http.StatusOK, result)
}

// ReviewPendingDeployments approves or rejects the deployments a run waits on
func ReviewPendingDeployments(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/actions/runs/{run}/pending_deployments repository repoReviewPendingDeployments
	// ---
	// summary: Approve or reject the deployments a run waits on. Agents can't
	// consumes:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: run
	//   in: path
	//   description: id of the run
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/ReviewPendingDeploymentsOption"
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   default:
	//     "$ref": "#/responses/error"
	opts := web.GetForm[*api.ReviewPendingDeploymentsOption](ctx)
	run := runFromPath(ctx)
	if ctx.Written() {
		return
	}
	allowed, err := actions_service.CanDecideDeployment(ctx, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if !allowed {
		ctx.APIError(http.StatusForbidden, "only a person with write access can approve deployments")
		return
	}
	for _, name := range opts.Environments {
		if err := actions_service.DecideDeployment(ctx, run, name, ctx.Doer, opts.State == "approved", opts.Comment); err != nil {
			ctx.APIErrorAuto(err)
			return
		}
	}
	ctx.Status(http.StatusNoContent)
}

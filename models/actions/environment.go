// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	"gitea.dev/modules/git"
	"gitea.dev/modules/glob"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// ActionEnvironment is a named deploy target of a repository, like production, with its own encrypted values
type ActionEnvironment struct {
	ID              int64
	RepoID          int64  `xorm:"UNIQUE(repo_name) NOT NULL"`
	Name            string `xorm:"UNIQUE(repo_name) NOT NULL"` // lower case, names are case insensitive like on GitHub
	RequireApproval bool   `xorm:"NOT NULL DEFAULT false"`
	Branches        string `xorm:"TEXT"` // one glob per line, empty lets every ref use the environment
	// the lowest repository access that may read values outside CI, none keeps them to CI and environment tokens
	PullAccess  perm.AccessMode    `xorm:"NOT NULL DEFAULT 0"`
	Revision    int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated NOT NULL"`
}

func (ActionEnvironment) TableName() string { return "branchroom_environment" }

// ActionEnvironmentValue is one change to one value. Rows are never updated, so any revision can be rebuilt
type ActionEnvironmentValue struct {
	ID            int64
	EnvironmentID int64              `xorm:"UNIQUE(env_name_revision) INDEX NOT NULL"`
	Name          string             `xorm:"UNIQUE(env_name_revision) NOT NULL"`
	Revision      int64              `xorm:"UNIQUE(env_name_revision) NOT NULL"`
	Data          string             `xorm:"LONGTEXT"` // encrypted, empty when the change removed the name
	Removed       bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedByID   int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (ActionEnvironmentValue) TableName() string { return "branchroom_environment_value" }

type EnvironmentApprovalState int

const (
	EnvironmentApproved EnvironmentApprovalState = iota + 1
	EnvironmentRejected
)

// ActionEnvironmentApproval is a person's decision on the jobs of one run attempt that deploy to an environment
type ActionEnvironmentApproval struct {
	ID            int64
	RunID         int64                    `xorm:"UNIQUE(attempt_env) NOT NULL"`
	RunAttemptID  int64                    `xorm:"UNIQUE(attempt_env) NOT NULL"`
	EnvironmentID int64                    `xorm:"UNIQUE(attempt_env) INDEX NOT NULL"`
	State         EnvironmentApprovalState `xorm:"NOT NULL"`
	DecidedByID   int64                    `xorm:"NOT NULL"`
	Comment       string                   `xorm:"TEXT"`
	CreatedUnix   timeutil.TimeStamp       `xorm:"created NOT NULL"`
}

func (ActionEnvironmentApproval) TableName() string { return "branchroom_environment_approval" }

const (
	EnvironmentAccessCI    = "ci"
	EnvironmentAccessPull  = "pull"
	EnvironmentAccessToken = "token"
)

// ActionEnvironmentAccess records every time values left the server
type ActionEnvironmentAccess struct {
	ID            int64
	EnvironmentID int64              `xorm:"INDEX NOT NULL"`
	Revision      int64              `xorm:"NOT NULL"`
	Kind          string             `xorm:"VARCHAR(16) NOT NULL"`
	DoerID        int64              `xorm:"NOT NULL DEFAULT 0"`
	TokenID       int64              `xorm:"NOT NULL DEFAULT 0"` // the access token or environment token used
	TaskID        int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created INDEX NOT NULL"`
}

func (ActionEnvironmentAccess) TableName() string { return "branchroom_environment_access" }

// ActionEnvironmentToken lets a server or another CI read one environment without a user account
type ActionEnvironmentToken struct {
	ID             int64
	EnvironmentID  int64              `xorm:"INDEX NOT NULL"`
	Name           string             `xorm:"NOT NULL"`
	TokenHash      string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	TokenLastEight string             `xorm:"VARCHAR(8) NOT NULL"`
	CreatedByID    int64              `xorm:"NOT NULL"`
	ExpiresUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"` // 0 never expires
	LastUsedUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix    timeutil.TimeStamp `xorm:"created NOT NULL"`
}

func (ActionEnvironmentToken) TableName() string { return "branchroom_environment_token" }

func init() {
	db.RegisterModel(new(ActionEnvironment))
	db.RegisterModel(new(ActionEnvironmentValue))
	db.RegisterModel(new(ActionEnvironmentApproval))
	db.RegisterModel(new(ActionEnvironmentAccess))
	db.RegisterModel(new(ActionEnvironmentToken))
}

const (
	EnvironmentValueMaxLength = 64 * 1024
	EnvironmentMaxValues      = 500
	EnvironmentTokenPrefix    = "bre_"
)

// ErrEnvironmentUndecryptable means the values were encrypted with another SECRET_KEY
var ErrEnvironmentUndecryptable = errors.New("environment values can't be decrypted")

var environmentNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// NormalizeEnvironmentName lowercases a name and checks it can be used in a URL path segment
func NormalizeEnvironmentName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !environmentNamePattern.MatchString(name) {
		return "", util.NewInvalidArgumentErrorf("environment names use up to 64 letters, digits, dots, dashes and underscores, starting with a letter or digit")
	}
	return name, nil
}

// ValidateEnvironmentBranches rejects a pattern that can't compile, so a typo can't silently block every deploy
func ValidateEnvironmentBranches(branches string) error {
	for _, pattern := range environmentBranchPatterns(branches) {
		if _, err := glob.Compile(pattern, '/'); err != nil {
			return util.NewInvalidArgumentErrorf("branch pattern %q is invalid: %v", pattern, err)
		}
	}
	return nil
}

func environmentBranchPatterns(branches string) []string {
	var patterns []string
	for line := range strings.SplitSeq(branches, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			patterns = append(patterns, line)
		}
	}
	return patterns
}

// AllowsRef reports whether a run on ref may use the environment. Patterns match branch names,
// or a full ref such as refs/tags/v* for anything else
func (env *ActionEnvironment) AllowsRef(ref string) bool {
	patterns := environmentBranchPatterns(env.Branches)
	if len(patterns) == 0 {
		return true
	}
	refName := git.RefName(ref)
	for _, pattern := range patterns {
		g, err := glob.Compile(pattern, '/')
		if err != nil {
			continue
		}
		if refName.IsBranch() && g.Match(refName.BranchName()) || g.Match(ref) {
			return true
		}
	}
	return false
}

func GetEnvironment(ctx context.Context, repoID int64, name string) (*ActionEnvironment, error) {
	env := &ActionEnvironment{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND name = ?", repoID, strings.ToLower(name)).Get(env)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, util.NewNotExistErrorf("environment %q does not exist", name)
	}
	return env, nil
}

func GetEnvironmentByID(ctx context.Context, id int64) (*ActionEnvironment, error) {
	env, has, err := db.GetByID[ActionEnvironment](ctx, id)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, util.NewNotExistErrorf("environment %d does not exist", id)
	}
	return env, nil
}

func FindEnvironments(ctx context.Context, repoID int64) ([]*ActionEnvironment, error) {
	var envs []*ActionEnvironment
	return envs, db.GetEngine(ctx).Where("repo_id = ?", repoID).Asc("name").Find(&envs)
}

func CreateEnvironment(ctx context.Context, env *ActionEnvironment) error {
	if _, err := GetEnvironment(ctx, env.RepoID, env.Name); err == nil {
		return util.NewAlreadyExistErrorf("environment %q already exists", env.Name)
	} else if !errors.Is(err, util.ErrNotExist) {
		return err
	}
	return db.Insert(ctx, env)
}

func UpdateEnvironmentSettings(ctx context.Context, env *ActionEnvironment) error {
	_, err := db.GetEngine(ctx).ID(env.ID).Cols("require_approval", "branches", "pull_access").Update(env)
	return err
}

// DeleteEnvironment removes the environment with its whole history, so its values can't be read again.
// Jobs waiting for approval would otherwise lose their gate and run unapproved
func DeleteEnvironment(ctx context.Context, env *ActionEnvironment) error {
	var blocked []*ActionRunJob
	if err := db.GetEngine(ctx).Where("repo_id = ? AND status = ?", env.RepoID, StatusBlocked).Find(&blocked); err != nil {
		return err
	}
	for _, job := range blocked {
		jobEnv, hold, _, err := CheckJobEnvironment(ctx, job)
		if err != nil {
			return err
		}
		if hold && jobEnv.ID == env.ID {
			return util.NewInvalidArgumentErrorf("deployments are waiting on %s, approve, reject or cancel them first", env.Name)
		}
	}
	return deleteEnvironment(ctx, env)
}

func deleteEnvironment(ctx context.Context, env *ActionEnvironment) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, bean := range []any{new(ActionEnvironmentValue), new(ActionEnvironmentApproval), new(ActionEnvironmentAccess), new(ActionEnvironmentToken)} {
			if _, err := db.GetEngine(ctx).Where("environment_id = ?", env.ID).Delete(bean); err != nil {
				return err
			}
		}
		_, err := db.GetEngine(ctx).ID(env.ID).Delete(new(ActionEnvironment))
		return err
	})
}

// DeleteRepoEnvironments is called when the repository goes away
func DeleteRepoEnvironments(ctx context.Context, repoID int64) error {
	envs, err := FindEnvironments(ctx, repoID)
	if err != nil {
		return err
	}
	for _, env := range envs {
		if err := deleteEnvironment(ctx, env); err != nil { // the runs go with the repository
			return err
		}
	}
	return nil
}

// valueRows returns the latest row of every name at or before revision, removed names included
func valueRows(ctx context.Context, envID, revision int64) (map[string]*ActionEnvironmentValue, error) {
	var rows []*ActionEnvironmentValue
	if err := db.GetEngine(ctx).Where("environment_id = ? AND revision <= ?", envID, revision).Asc("revision").Find(&rows); err != nil {
		return nil, err
	}
	latest := make(map[string]*ActionEnvironmentValue, len(rows))
	for _, row := range rows {
		latest[row.Name] = row
	}
	return latest, nil
}

// EnvironmentValueNames lists the names set at the current revision, without decrypting anything
func EnvironmentValueNames(ctx context.Context, env *ActionEnvironment) ([]*ActionEnvironmentValue, error) {
	latest, err := valueRows(ctx, env.ID, env.Revision)
	if err != nil {
		return nil, err
	}
	var names []*ActionEnvironmentValue
	for _, row := range latest {
		if !row.Removed {
			names = append(names, &ActionEnvironmentValue{Name: row.Name, Revision: row.Revision, CreatedByID: row.CreatedByID, CreatedUnix: row.CreatedUnix})
		}
	}
	slices.SortFunc(names, func(a, b *ActionEnvironmentValue) int { return strings.Compare(a.Name, b.Name) })
	return names, nil
}

// EnvironmentValues decrypts the values at a revision, 0 meaning the current one
func EnvironmentValues(ctx context.Context, env *ActionEnvironment, revision int64) (map[string]string, error) {
	if revision == 0 {
		revision = env.Revision
	}
	if revision < 0 || revision > env.Revision {
		return nil, util.NewNotExistErrorf("environment %q has no revision %d", env.Name, revision)
	}
	latest, err := valueRows(ctx, env.ID, revision)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(latest))
	for name, row := range latest {
		if row.Removed {
			continue
		}
		v, err := secret_module.DecryptSecret(setting.SecretKey, row.Data)
		if err != nil {
			return nil, fmt.Errorf("EnvironmentValues: %w: %s in %s: %w", ErrEnvironmentUndecryptable, name, env.Name, err)
		}
		values[name] = v
	}
	return values, nil
}

// ChangeEnvironmentValues writes all the changes as one new revision, so readers never see half of them
func ChangeEnvironmentValues(ctx context.Context, env *ActionEnvironment, doerID int64, set map[string]string, remove []string) (int64, error) {
	var revision int64
	return revision, db.WithTx(ctx, func(ctx context.Context) error {
		// bump first, the conditional update serialises writers that read the same revision
		affected, err := db.GetEngine(ctx).Exec("UPDATE `branchroom_environment` SET `revision` = `revision` + 1 WHERE `id` = ? AND `revision` = ?", env.ID, env.Revision)
		if err != nil {
			return err
		}
		if n, _ := affected.RowsAffected(); n != 1 {
			return util.NewInvalidArgumentErrorf("environment %q changed meanwhile, reload and try again", env.Name)
		}
		revision = env.Revision + 1

		latest, err := valueRows(ctx, env.ID, env.Revision)
		if err != nil {
			return err
		}
		present := func(name string) bool { return latest[name] != nil && !latest[name].Removed }
		var rows []*ActionEnvironmentValue
		count := 0
		for name := range latest {
			if present(name) {
				count++
			}
		}
		for name, value := range set {
			if len(value) > EnvironmentValueMaxLength {
				return util.NewInvalidArgumentErrorf("value of %s is longer than %d bytes", name, EnvironmentValueMaxLength)
			}
			if slices.Contains(remove, name) {
				return util.NewInvalidArgumentErrorf("%s is both set and removed", name)
			}
			encrypted, err := secret_module.EncryptSecret(setting.SecretKey, value)
			if err != nil {
				return err
			}
			if !present(name) {
				count++
			}
			rows = append(rows, &ActionEnvironmentValue{EnvironmentID: env.ID, Name: name, Revision: revision, Data: encrypted, CreatedByID: doerID})
		}
		for _, name := range remove {
			if !present(name) {
				return util.NewNotExistErrorf("%s is not set in environment %q", name, env.Name)
			}
			count--
			rows = append(rows, &ActionEnvironmentValue{EnvironmentID: env.ID, Name: name, Revision: revision, Removed: true, CreatedByID: doerID})
		}
		if len(rows) == 0 {
			return util.NewInvalidArgumentErrorf("no values to change")
		}
		if count > EnvironmentMaxValues {
			return util.NewInvalidArgumentErrorf("an environment holds at most %d values", EnvironmentMaxValues)
		}
		if err := db.Insert(ctx, rows); err != nil {
			return err
		}
		env.Revision = revision
		return nil
	})
}

// RollbackEnvironment makes a new revision with the values of an earlier one, keeping the history in between
func RollbackEnvironment(ctx context.Context, env *ActionEnvironment, doerID, revision int64) (int64, error) {
	if revision < 1 || revision >= env.Revision {
		return 0, util.NewInvalidArgumentErrorf("revision %d is not an earlier revision of environment %q", revision, env.Name)
	}
	target, err := valueRows(ctx, env.ID, revision)
	if err != nil {
		return 0, err
	}
	current, err := valueRows(ctx, env.ID, env.Revision)
	if err != nil {
		return 0, err
	}
	set := map[string]string{}
	var remove []string
	for name, row := range current {
		if !row.Removed && (target[name] == nil || target[name].Removed) {
			remove = append(remove, name)
		}
	}
	for name, row := range target {
		if !row.Removed && (current[name] == nil || current[name].Data != row.Data) {
			v, err := secret_module.DecryptSecret(setting.SecretKey, row.Data)
			if err != nil {
				return 0, fmt.Errorf("RollbackEnvironment: decrypt %s: %w", name, err)
			}
			set[name] = v
		}
	}
	return ChangeEnvironmentValues(ctx, env, doerID, set, remove)
}

// EnvironmentRevision summarises one revision without its values
type EnvironmentRevision struct {
	Revision    int64
	CreatedByID int64
	CreatedUnix timeutil.TimeStamp
	Set         []string
	Removed     []string
}

func EnvironmentRevisions(ctx context.Context, env *ActionEnvironment) ([]*EnvironmentRevision, error) {
	var rows []*ActionEnvironmentValue
	if err := db.GetEngine(ctx).Where("environment_id = ?", env.ID).Cols("name", "revision", "removed", "created_by_id", "created_unix").Desc("revision").Asc("name").Find(&rows); err != nil {
		return nil, err
	}
	var revisions []*EnvironmentRevision
	for _, row := range rows {
		if len(revisions) == 0 || revisions[len(revisions)-1].Revision != row.Revision {
			revisions = append(revisions, &EnvironmentRevision{Revision: row.Revision, CreatedByID: row.CreatedByID, CreatedUnix: row.CreatedUnix})
		}
		r := revisions[len(revisions)-1]
		if row.Removed {
			r.Removed = append(r.Removed, row.Name)
		} else {
			r.Set = append(r.Set, row.Name)
		}
	}
	return revisions, nil
}

func RecordEnvironmentAccess(ctx context.Context, access *ActionEnvironmentAccess) error {
	return db.Insert(ctx, access)
}

func FindEnvironmentAccesses(ctx context.Context, envID int64, limit int) ([]*ActionEnvironmentAccess, error) {
	var accesses []*ActionEnvironmentAccess
	return accesses, db.GetEngine(ctx).Where("environment_id = ?", envID).Desc("id").Limit(limit).Find(&accesses)
}

// DeleteEnvironmentAccessesBefore keeps the access log from growing with every CI job forever
func DeleteEnvironmentAccessesBefore(ctx context.Context, before timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).Where("created_unix < ?", before).Delete(new(ActionEnvironmentAccess))
	return err
}

func hashEnvironmentToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateEnvironmentToken returns the token itself, which is only shown once
func CreateEnvironmentToken(ctx context.Context, env *ActionEnvironment, doerID int64, name string, expires timeutil.TimeStamp) (*ActionEnvironmentToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 255 {
		return nil, "", util.NewInvalidArgumentErrorf("token name must have 1 to 255 characters")
	}
	token := EnvironmentTokenPrefix + util.CryptoRandomString(40)
	t := &ActionEnvironmentToken{
		EnvironmentID:  env.ID,
		Name:           name,
		TokenHash:      hashEnvironmentToken(token),
		TokenLastEight: token[len(token)-8:],
		CreatedByID:    doerID,
		ExpiresUnix:    expires,
	}
	return t, token, db.Insert(ctx, t)
}

func FindEnvironmentTokens(ctx context.Context, envID int64) ([]*ActionEnvironmentToken, error) {
	var tokens []*ActionEnvironmentToken
	return tokens, db.GetEngine(ctx).Where("environment_id = ?", envID).Desc("id").Find(&tokens)
}

func DeleteEnvironmentToken(ctx context.Context, envID, tokenID int64) error {
	affected, err := db.GetEngine(ctx).Where("environment_id = ? AND id = ?", envID, tokenID).Delete(new(ActionEnvironmentToken))
	if err != nil {
		return err
	}
	if affected == 0 {
		return util.NewNotExistErrorf("environment token %d does not exist", tokenID)
	}
	return nil
}

// GetEnvironmentByToken returns the token and its environment, refusing expired tokens
func GetEnvironmentByToken(ctx context.Context, token string) (*ActionEnvironmentToken, *ActionEnvironment, error) {
	if !strings.HasPrefix(token, EnvironmentTokenPrefix) {
		return nil, nil, util.NewNotExistErrorf("not an environment token")
	}
	t := &ActionEnvironmentToken{}
	has, err := db.GetEngine(ctx).Where("token_hash = ?", hashEnvironmentToken(token)).Get(t)
	if err != nil {
		return nil, nil, err
	}
	if !has || t.ExpiresUnix != 0 && t.ExpiresUnix <= timeutil.TimeStampNow() {
		return nil, nil, util.NewNotExistErrorf("environment token is unknown or expired")
	}
	env, err := GetEnvironmentByID(ctx, t.EnvironmentID)
	if err != nil {
		return nil, nil, err
	}
	t.LastUsedUnix = timeutil.TimeStampNow()
	if _, err := db.GetEngine(ctx).ID(t.ID).Cols("last_used_unix").Update(t); err != nil {
		return nil, nil, err
	}
	return t, env, nil
}

// JobEnvironment returns the environment a job deploys to. Like on GitHub, naming an environment nobody created
// doesn't hold the job back, so found is false then too
func JobEnvironment(ctx context.Context, job *ActionRunJob) (env *ActionEnvironment, found bool, err error) {
	parsed, err := job.ParseJob()
	if err != nil {
		return nil, false, err
	}
	name := parsed.EnvironmentName()
	if name == "" {
		return nil, false, nil
	}
	env, err = GetEnvironment(ctx, job.RepoID, name)
	if errors.Is(err, util.ErrNotExist) {
		return nil, false, nil
	}
	return env, err == nil, err
}

// CheckJobEnvironment decides whether a job may start: hold while an approval is outstanding,
// deny when its ref may not use the environment or a person rejected the deployment
func CheckJobEnvironment(ctx context.Context, job *ActionRunJob) (_ *ActionEnvironment, hold bool, deny, err error) {
	env, found, err := JobEnvironment(ctx, job)
	if err != nil || !found {
		return nil, false, nil, err
	}
	if job.Run == nil {
		if err := job.LoadRun(ctx); err != nil {
			return nil, false, nil, err
		}
	}
	if !env.AllowsRef(job.Run.Ref) {
		return env, false, fmt.Errorf("%s is not allowed to deploy to the %s environment", git.RefName(job.Run.Ref).ShortName(), env.Name), nil
	}
	if !env.RequireApproval {
		return env, false, nil, nil
	}
	approval, err := GetEnvironmentApproval(ctx, job.RunID, job.RunAttemptID, env.ID)
	if err != nil {
		return nil, false, nil, err
	}
	switch {
	case approval == nil:
		return env, true, nil, nil
	case approval.State == EnvironmentRejected:
		return env, false, fmt.Errorf("the deployment to the %s environment was rejected", env.Name), nil
	}
	return env, false, nil, nil
}

func GetEnvironmentApproval(ctx context.Context, runID, runAttemptID, envID int64) (*ActionEnvironmentApproval, error) {
	approval := &ActionEnvironmentApproval{}
	has, err := db.GetEngine(ctx).Where("run_id = ? AND run_attempt_id = ? AND environment_id = ?", runID, runAttemptID, envID).Get(approval)
	if err != nil || !has {
		return nil, err
	}
	return approval, nil
}

// DecideEnvironmentApproval records the first decision, a later one can't overturn it
func DecideEnvironmentApproval(ctx context.Context, approval *ActionEnvironmentApproval) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		existing, err := GetEnvironmentApproval(ctx, approval.RunID, approval.RunAttemptID, approval.EnvironmentID)
		if err != nil {
			return err
		}
		if existing != nil {
			return util.NewAlreadyExistErrorf("this deployment was already decided")
		}
		return db.Insert(ctx, approval)
	})
}

// PendingDeployment is an environment that held jobs of a run are waiting on
type PendingDeployment struct {
	Environment *ActionEnvironment
	Jobs        []*ActionRunJob
}

// FindPendingDeployments returns the environments the latest attempt of a run waits on for approval
func FindPendingDeployments(ctx context.Context, run *ActionRun) ([]*PendingDeployment, error) {
	jobs, err := GetRunJobsByRunAndAttemptID(ctx, run.ID, run.LatestAttemptID)
	if err != nil {
		return nil, err
	}
	var pending []*PendingDeployment
	for _, job := range jobs {
		if job.Status != StatusBlocked {
			continue
		}
		job.Run = run
		env, hold, _, err := CheckJobEnvironment(ctx, job)
		if err != nil {
			return nil, err
		}
		if !hold {
			continue
		}
		i := slices.IndexFunc(pending, func(p *PendingDeployment) bool { return p.Environment.ID == env.ID })
		if i < 0 {
			pending = append(pending, &PendingDeployment{Environment: env})
			i = len(pending) - 1
		}
		pending[i].Jobs = append(pending[i].Jobs, job)
	}
	return pending, nil
}

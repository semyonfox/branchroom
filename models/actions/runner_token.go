// Copyright 2022 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/base"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// ActionRunnerToken represents runner tokens
//
// It can be:
//  1. global token, OwnerID, RepoID and GroupID are 0
//  2. org/user level token, OwnerID is org/user ID and RepoID is 0
//  3. repo level token, OwnerID is 0 and RepoID is repo ID
//  4. runner group token, OwnerID is 0, RepoID is 0 and GroupID is the group ID
//
// Please note that it's not acceptable to have more than one of OwnerID, RepoID and GroupID to be non-zero,
// or it will be complicated to find tokens belonging to a specific owner.
// For example, conditions like `OwnerID = 1` will also return token {OwnerID: 1, RepoID: 1},
// but it's a repo level token, not an org/user level token.
// To avoid this, make it clear with {OwnerID: 0, RepoID: 1} for repo level tokens.
type ActionRunnerToken struct {
	ID        int64
	Token     string                 `xorm:"UNIQUE"`
	TokenHash string                 `xorm:"VARCHAR(64) INDEX NOT NULL DEFAULT ''"`
	OwnerID   int64                  `xorm:"index"`
	Owner     *user_model.User       `xorm:"-"`
	RepoID    int64                  `xorm:"index"`
	Repo      *repo_model.Repository `xorm:"-"`
	GroupID   int64                  `xorm:"NOT NULL DEFAULT 0"` // runners registered with the token join this group
	IsActive  bool                   // true means it can be used

	// a one-time token registers a single runner before it expires, it is not the scope's reusable token
	ExpiresUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	RunnerID    int64              `xorm:"NOT NULL DEFAULT 0"` // the runner a one-time token registered

	Created timeutil.TimeStamp `xorm:"created"`
	Updated timeutil.TimeStamp `xorm:"updated"`
	Deleted timeutil.TimeStamp `xorm:"deleted"`
}

func init() {
	db.RegisterModel(new(ActionRunnerToken))
}

// GetRunnerToken returns a action runner via token
func GetRunnerToken(ctx context.Context, token string) (*ActionRunnerToken, error) {
	runnerToken, has, err := db.Get[ActionRunnerToken](ctx, builder.Eq{"token_hash": base.EncodeSha256(token)})
	if err != nil {
		return nil, err
	} else if !has {
		return nil, fmt.Errorf(`runner token "%s...": %w`, util.TruncateRunes(token, 3), util.ErrNotExist)
	}
	return runnerToken, nil
}

// NewRunnerTokenWithValue creates a new active runner token and invalidate all old tokens of its scope, group tokens excluded
// ownerID will be ignored and treated as 0 if repoID is non-zero.
func NewRunnerTokenWithValue(ctx context.Context, ownerID, repoID int64, token string) (*ActionRunnerToken, error) {
	if ownerID != 0 && repoID != 0 {
		// It's trying to create a runner token that belongs to a repository, but OwnerID has been set accidentally.
		// Remove OwnerID to avoid confusion; it's not worth returning an error here.
		ownerID = 0
	}
	return newRunnerToken(ctx, &ActionRunnerToken{OwnerID: ownerID, RepoID: repoID, Token: token})
}

func NewRunnerToken(ctx context.Context, ownerID, repoID int64) (*ActionRunnerToken, error) {
	token := util.CryptoRandomString(40)
	return NewRunnerTokenWithValue(ctx, ownerID, repoID, token)
}

// NewRunnerGroupToken creates a new active token registering runners into the group and invalidates the group's old tokens
func NewRunnerGroupToken(ctx context.Context, group *ActionRunnerGroup) (*ActionRunnerToken, error) {
	return newRunnerToken(ctx, &ActionRunnerToken{GroupID: group.ID, Token: util.CryptoRandomString(40)})
}

func newRunnerToken(ctx context.Context, runnerToken *ActionRunnerToken) (*ActionRunnerToken, error) {
	runnerToken.IsActive = true
	runnerToken.TokenHash = base.EncodeSha256(runnerToken.Token)
	return runnerToken, db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where(runnerToken.scopeCond()).Cols("is_active").Update(&ActionRunnerToken{
			IsActive: false,
		}); err != nil {
			return err
		}

		_, err := db.GetEngine(ctx).Insert(runnerToken)
		return err
	})
}

// scopeCond matches the reusable tokens registering runners into the same scope and group as the token
func (token *ActionRunnerToken) scopeCond() builder.Cond {
	return builder.Eq{"owner_id": token.OwnerID, "repo_id": token.RepoID, "group_id": token.GroupID, "expires_unix": 0}
}

// RunnerTokenOneTimeLifetime is how long a one-time token can register its runner
const RunnerTokenOneTimeLifetime = time.Hour

func (token *ActionRunnerToken) IsOneTime() bool {
	return token.ExpiresUnix > 0
}

// NewOneTimeRunnerToken creates a token that registers one runner in the scope within RunnerTokenOneTimeLifetime, leaving the scope's reusable token valid
func NewOneTimeRunnerToken(ctx context.Context, ownerID, repoID int64) (*ActionRunnerToken, error) {
	if repoID != 0 {
		ownerID = 0
	}
	return insertOneTimeRunnerToken(ctx, &ActionRunnerToken{OwnerID: ownerID, RepoID: repoID})
}

func insertOneTimeRunnerToken(ctx context.Context, token *ActionRunnerToken) (*ActionRunnerToken, error) {
	token.Token = util.CryptoRandomString(40)
	token.TokenHash = base.EncodeSha256(token.Token)
	token.IsActive = true
	token.ExpiresUnix = timeutil.TimeStampNow().AddDuration(RunnerTokenOneTimeLifetime)
	return token, db.Insert(ctx, token)
}

// GetOneTimeRunnerToken returns the one-time token with the ID if it registers runners into the scope
func GetOneTimeRunnerToken(ctx context.Context, id, ownerID, repoID int64) (*ActionRunnerToken, error) {
	if repoID != 0 {
		ownerID = 0
	}
	var token ActionRunnerToken
	has, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "owner_id": ownerID, "repo_id": repoID, "group_id": 0}.And(builder.Gt{"expires_unix": 0})).Get(&token)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, fmt.Errorf("one-time runner token %d: %w", id, util.ErrNotExist)
	}
	return &token, nil
}

var (
	ErrRunnerTokenUsed    = errors.New("runner registration token has already been used")
	ErrRunnerTokenExpired = errors.New("runner registration token has expired")
)

// useOneTimeRunnerToken marks the token as used by the runner, it fails if another registration used it first
func useOneTimeRunnerToken(ctx context.Context, token *ActionRunnerToken, runnerID int64) error {
	if time.Now().Unix() >= int64(token.ExpiresUnix) {
		return ErrRunnerTokenExpired
	}
	affected, err := db.GetEngine(ctx).Where(builder.Eq{"id": token.ID, "is_active": true, "runner_id": 0}).Cols("is_active", "runner_id").
		Update(&ActionRunnerToken{IsActive: false, RunnerID: runnerID})
	if err != nil {
		return err
	} else if affected != 1 {
		return ErrRunnerTokenUsed
	}
	token.IsActive, token.RunnerID = false, runnerID
	return nil
}

// GetLatestRunnerToken returns the latest runner token
func GetLatestRunnerToken(ctx context.Context, ownerID, repoID int64) (*ActionRunnerToken, error) {
	if ownerID != 0 && repoID != 0 {
		// It's trying to get a runner token that belongs to a repository, but OwnerID has been set accidentally.
		// Remove OwnerID to avoid confusion; it's not worth returning an error here.
		ownerID = 0
	}
	return getLatestRunnerToken(ctx, &ActionRunnerToken{OwnerID: ownerID, RepoID: repoID})
}

func getLatestRunnerToken(ctx context.Context, scope *ActionRunnerToken) (*ActionRunnerToken, error) {
	var runnerToken ActionRunnerToken
	has, err := db.GetEngine(ctx).Where(scope.scopeCond()).OrderBy("id DESC").Get(&runnerToken)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, fmt.Errorf("runner token: %w", util.ErrNotExist)
	}
	return &runnerToken, nil
}

// GetOrCreateActiveRunnerToken returns the latest runner token, or a new one if there is none or it is no longer active
func GetOrCreateActiveRunnerToken(ctx context.Context, ownerID, repoID int64) (*ActionRunnerToken, error) {
	token, err := GetLatestRunnerToken(ctx, ownerID, repoID)
	if errors.Is(err, util.ErrNotExist) || (token != nil && !token.IsActive) {
		return NewRunnerToken(ctx, ownerID, repoID)
	}
	return token, err
}

// GetOrCreateActiveRunnerGroupToken is GetOrCreateActiveRunnerToken for the token registering runners into the group
func GetOrCreateActiveRunnerGroupToken(ctx context.Context, group *ActionRunnerGroup) (*ActionRunnerToken, error) {
	token, err := getLatestRunnerToken(ctx, &ActionRunnerToken{GroupID: group.ID})
	if errors.Is(err, util.ErrNotExist) || (token != nil && !token.IsActive) {
		return NewRunnerGroupToken(ctx, group)
	}
	return token, err
}

// CreateRunnerWithToken creates the runner registered with the token, using up a one-time token
func CreateRunnerWithToken(ctx context.Context, runner *ActionRunner, token *ActionRunnerToken) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := CreateRunner(ctx, runner); err != nil {
			return err
		}
		if token.IsOneTime() {
			return useOneTimeRunnerToken(ctx, token, runner.ID)
		}
		return nil
	})
}

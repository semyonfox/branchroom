// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// GitHubAccount lets a person act on GitHub from here as themselves
type GitHubAccount struct {
	UserID      int64              `xorm:"pk"`
	RemoteID    int64              `xorm:"UNIQUE NOT NULL"` // the account's id on GitHub
	Login       string             `xorm:"VARCHAR(100) NOT NULL"`
	Token       string             `xorm:"TEXT"` // encrypted like GitHubSync.Token
	Rejected    bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (GitHubAccount) TableName() string { return "branchroom_github_account" }

// GitHubPull is what only GitHub knows about a pull request
type GitHubPull struct {
	PullID         int64  `xorm:"pk"`
	RepoID         int64  `xorm:"INDEX NOT NULL"`
	Draft          bool   `xorm:"NOT NULL DEFAULT false"`
	MergeableState string `xorm:"VARCHAR(20) NOT NULL DEFAULT ''"`
	StackNumber    int    `xorm:"NOT NULL DEFAULT 0"`
	StackPosition  int    `xorm:"NOT NULL DEFAULT 0"` // 1 is the bottom
}

func (GitHubPull) TableName() string { return "branchroom_github_pull" }

type GitHubMergeState string

const (
	GitHubMergeSending  GitHubMergeState = "sending"  // the request may or may not have reached GitHub
	GitHubMergePending  GitHubMergeState = "pending"  // GitHub is working on it
	GitHubMergeEnqueued GitHubMergeState = "enqueued" // in GitHub's merge queue
	GitHubMergeFailed   GitHubMergeState = "failed"
)

// GitHubMerge is a person's request to GitHub to merge a pull request. The row goes away once GitHub reports the merge.
type GitHubMerge struct {
	PullID      int64              `xorm:"pk"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	AskedPullID int64              `xorm:"INDEX NOT NULL"` // the pull request that was asked for, another one when this is a layer below it in a stack
	DoerID      int64              `xorm:"NOT NULL"`
	UUID        string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	HeadSHA     string             `xorm:"VARCHAR(64) NOT NULL"`
	State       GitHubMergeState   `xorm:"VARCHAR(16) NOT NULL"`
	Message     string             `xorm:"TEXT"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (GitHubMerge) TableName() string { return "branchroom_github_merge" }

// Waiting says whether GitHub may still merge because of this request
func (m *GitHubMerge) Waiting() bool { return m != nil && m.State != GitHubMergeFailed }

func init() {
	db.RegisterModel(new(GitHubAccount))
	db.RegisterModel(new(GitHubPull))
	db.RegisterModel(new(GitHubMerge))
}

func GetGitHubAccount(ctx context.Context, userID int64) (*GitHubAccount, error) {
	account, has, err := db.Get[GitHubAccount](ctx, builder.Eq{"user_id": userID})
	if err != nil || !has {
		return nil, err
	}
	return account, nil
}

func GetGitHubAccountByRemoteID(ctx context.Context, remoteID int64) (*GitHubAccount, error) {
	account, has, err := db.Get[GitHubAccount](ctx, builder.Eq{"remote_id": remoteID})
	if err != nil || !has {
		return nil, err
	}
	return account, nil
}

func SaveGitHubAccount(ctx context.Context, account *GitHubAccount) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := DeleteGitHubAccount(ctx, account.UserID); err != nil {
			return err
		}
		return db.Insert(ctx, account)
	})
}

// RejectGitHubAccount remembers that GitHub no longer takes this token, unless it was replaced meanwhile
func RejectGitHubAccount(ctx context.Context, account *GitHubAccount) error {
	_, err := db.GetEngine(ctx).Where("user_id = ? AND created_unix = ?", account.UserID, account.CreatedUnix).Cols("rejected").Update(&GitHubAccount{Rejected: true})
	return err
}

func DeleteGitHubAccount(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where("user_id = ?", userID).Delete(new(GitHubAccount))
	return err
}

func GetGitHubPull(ctx context.Context, pullID int64) (*GitHubPull, error) {
	pull, has, err := db.Get[GitHubPull](ctx, builder.Eq{"pull_id": pullID})
	if err != nil || !has {
		return nil, err
	}
	return pull, nil
}

func SaveGitHubPull(ctx context.Context, pull *GitHubPull) error {
	existing, err := GetGitHubPull(ctx, pull.PullID)
	if err != nil {
		return err
	}
	if existing == nil {
		return db.Insert(ctx, pull)
	}
	if *existing == *pull {
		return nil
	}
	_, err = db.GetEngine(ctx).ID(pull.PullID).AllCols().Update(pull)
	return err
}

// FindGitHubPullsBelow lists the unmerged layers GitHub merges together with this one, from the bottom
func FindGitHubPullsBelow(ctx context.Context, pull *GitHubPull) ([]int64, error) {
	if pull == nil || pull.StackNumber == 0 {
		return nil, nil
	}
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(GitHubPull)).
		Where("repo_id = ? AND stack_number = ? AND stack_position < ?", pull.RepoID, pull.StackNumber, pull.StackPosition).
		And("pull_id IN (SELECT id FROM pull_request WHERE has_merged = ?)", false).
		OrderBy("stack_position").Cols("pull_id").Find(&ids)
}

func GetGitHubMerge(ctx context.Context, pullID int64) (*GitHubMerge, error) {
	merge, has, err := db.Get[GitHubMerge](ctx, builder.Eq{"pull_id": pullID})
	if err != nil || !has {
		return nil, err
	}
	return merge, nil
}

func FindWaitingGitHubMerges(ctx context.Context, repoID int64) ([]*GitHubMerge, error) {
	merges := make([]*GitHubMerge, 0, 4)
	return merges, db.GetEngine(ctx).Where("repo_id = ?", repoID).And(builder.Neq{"state": GitHubMergeFailed}).OrderBy("pull_id").Find(&merges)
}

// InsertGitHubMerges replaces what is left of failed requests. The primary key refuses a second request for the same pull request.
func InsertGitHubMerges(ctx context.Context, merges []*GitHubMerge) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, m := range merges {
			if err := ForgetFailedGitHubMerge(ctx, m.PullID); err != nil {
				return err
			}
			if err := db.Insert(ctx, m); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateGitHubMerge stores GitHub's answer for the request and the layers it covers
func UpdateGitHubMerge(ctx context.Context, askedPullID int64, state GitHubMergeState, uuid, message string) error {
	_, err := db.GetEngine(ctx).Where("asked_pull_id = ?", askedPullID).Cols("state", "uuid", "message").Update(&GitHubMerge{State: state, UUID: uuid, Message: message})
	return err
}

// ForgetFailedGitHubMerge drops GitHub's reason once it may no longer apply
func ForgetFailedGitHubMerge(ctx context.Context, pullID int64) error {
	_, err := db.GetEngine(ctx).Where("pull_id = ? AND state = ?", pullID, GitHubMergeFailed).Delete(new(GitHubMerge))
	return err
}

func DeleteGitHubMerge(ctx context.Context, pullID int64) error {
	_, err := db.GetEngine(ctx).Where("pull_id = ?", pullID).Delete(new(GitHubMerge))
	return err
}

// ForgetGitHubPulls drops what only matters while the repository is connected
func ForgetGitHubPulls(ctx context.Context, repoID int64) error {
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(GitHubMerge)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(GitHubPull))
	return err
}

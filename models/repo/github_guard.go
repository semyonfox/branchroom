// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

var (
	// ErrGitHubFollowed refuses local issues while GitHub is in charge of them, because GitHub's next number would collide
	ErrGitHubFollowed  = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.issues.github_followed")
	ErrGitHubMerges    = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.pulls.github_in_charge")
	ErrGitHubOwnsCode  = util.ErrorWrapTranslatable(util.ErrInvalidArgument, "repo.github_owns_code")
	errAccountNotFound = "repo.github_account_needed"
	errAccountRejected = "repo.github_account_rejected"
)

func GetGitHubSyncMode(ctx context.Context, repoID int64) (GitHubSyncMode, error) {
	var mode string // on MySQL xorm fills a named string type with a pointer's address
	_, err := db.GetEngine(ctx).Table(new(GitHubSync)).Where("repo_id = ?", repoID).Cols("mode").Get(&mode)
	return GitHubSyncMode(mode), err
}

func CheckLocalIssueAllowed(ctx context.Context, repoID int64) error {
	mode, err := GetGitHubSyncMode(ctx, repoID)
	if err == nil && mode.OwnsMerges() {
		return ErrGitHubFollowed
	}
	return err
}

// CheckLocalMergeAllowed refuses every way of landing a pull request here while GitHub merges them
func CheckLocalMergeAllowed(ctx context.Context, repoID int64) error {
	mode, err := GetGitHubSyncMode(ctx, repoID)
	if err == nil && mode.OwnsMerges() {
		return ErrGitHubMerges
	}
	return err
}

// CheckLocalCodeAllowed refuses changes to branches and tags here while only GitHub writes them
func CheckLocalCodeAllowed(ctx context.Context, repoID int64) error {
	mode, err := GetGitHubSyncMode(ctx, repoID)
	if err == nil && mode.OwnsMerges() && !mode.WritesCode() {
		return ErrGitHubOwnsCode
	}
	return err
}

// CheckGitHubActor refuses to accept something that has to appear on GitHub from a person who can't act there as themselves
func CheckGitHubActor(ctx context.Context, repoID, doerID int64) error {
	mode, err := GetGitHubSyncMode(ctx, repoID)
	if err != nil || mode != GitHubSyncWork {
		return err
	}
	_, err = GetUsableGitHubAccount(ctx, doerID)
	return err
}

// GetUsableGitHubAccount returns an error that tells the person what to do when GitHub would not take a request from them
func GetUsableGitHubAccount(ctx context.Context, userID int64) (*GitHubAccount, error) {
	account, err := GetGitHubAccount(ctx, userID)
	if err != nil {
		return nil, err
	}
	link := setting.AppURL + "user/settings/github"
	if account == nil {
		return nil, util.ErrorWrapTranslatable(util.ErrPermissionDenied, errAccountNotFound, link)
	}
	if account.Rejected {
		return nil, util.ErrorWrapTranslatable(util.ErrPermissionDenied, errAccountRejected, link)
	}
	return account, nil
}

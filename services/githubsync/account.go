// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githubsync

import (
	"context"
	"fmt"
	"strings"

	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"

	"github.com/google/go-github/v93/github"
)

var ErrAccountTaken = util.NewAlreadyExistErrorf("this GitHub account is linked to somebody else here")

// LinkAccount checks a person's own token with GitHub and keeps it, so what they do here appears there as theirs
func LinkAccount(ctx context.Context, doer *user_model.User, token string) (*repo_model.GitHubAccount, error) {
	if !setting.Mirror.Enabled {
		return nil, ErrDisabled
	}
	if !setting.HasSecretKey() {
		return nil, ErrNoSecretKey
	}
	token = strings.TrimSpace(token)
	client, err := newClient(token)
	if err != nil {
		return nil, err
	}
	me, _, err := client.Users.Get(ctx, "")
	if err != nil {
		return nil, classify(err)
	}
	if taken, err := repo_model.GetGitHubAccountByRemoteID(ctx, me.GetID()); err != nil {
		return nil, err
	} else if taken != nil && taken.UserID != doer.ID {
		return nil, ErrAccountTaken
	}
	account := &repo_model.GitHubAccount{UserID: doer.ID, RemoteID: me.GetID(), Login: me.GetLogin()}
	if account.Token, err = encrypt(token); err != nil {
		return nil, err
	}
	if err := repo_model.SaveGitHubAccount(ctx, account); err != nil {
		return nil, err
	}
	audit.Record(ctx, audit_model.UserGitHubAccountLink, doer, "github_account", account.Login)
	return account, Update(ctx) // connected repositories give them what they wrote on GitHub before
}

func UnlinkAccount(ctx context.Context, doer *user_model.User) error {
	if err := repo_model.DeleteGitHubAccount(ctx, doer.ID); err != nil {
		return err
	}
	audit.Record(ctx, audit_model.UserGitHubAccountUnlink, doer)
	return nil
}

func accountClient(account *repo_model.GitHubAccount) (*github.Client, error) {
	token, err := decrypt(account.Token)
	if err != nil {
		return nil, fmt.Errorf("accountClient: %w", err)
	}
	return newClient(token)
}

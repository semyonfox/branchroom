// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"context"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	notify_service "gitea.dev/services/notify"
)

type areaNotifier struct {
	notify_service.NullNotifier
}

var _ notify_service.Notifier = &areaNotifier{}

func Init(ctx context.Context) error {
	notify_service.RegisterNotifier(&areaNotifier{})
	if setting.Branchroom.PrivateAreas {
		if _, err := ensureHolder(ctx); err != nil { // a runner can be registered for it before the first area exists
			log.Error("Init: private areas can't be used: %v", err)
		}
	}
	return nil
}

func syncAfterPush(ctx context.Context, repo *repo_model.Repository) {
	if repo.IsPrivateArea() {
		return
	}
	if err := SyncPublicAreas(ctx, repo); err != nil {
		log.Error("syncAfterPush: repository %d: %v", repo.ID, err)
	}
}

func (*areaNotifier) PushCommits(ctx context.Context, _ *user_model.User, repo *repo_model.Repository, _ *repository.PushUpdateOptions, _ *repository.PushCommits) {
	syncAfterPush(ctx, repo)
}

func (*areaNotifier) ChangeDefaultBranch(ctx context.Context, repo *repo_model.Repository) {
	syncAfterPush(ctx, repo)
}

func (*areaNotifier) CreateRef(ctx context.Context, _ *user_model.User, repo *repo_model.Repository, _ git.RefName, _ string) {
	syncAfterPush(ctx, repo)
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/util"
)

// checkGitHubOwnsRefs refuses pushes and merges that belong on GitHub. The sync itself moves refs without this hook.
func checkGitHubOwnsRefs(ctx *preReceiveContext) error {
	mode, err := repo_model.GetGitHubSyncMode(ctx, ctx.Repo.ID)
	if err != nil {
		return err
	}
	if mode.OwnsMerges() && (!mode.WritesCode() || ctx.PullRequestID != 0) {
		return util.NewPermissionDeniedErrorf("GitHub is in charge of this repository. Push and merge there, the change arrives here by itself.")
	}
	return nil
}

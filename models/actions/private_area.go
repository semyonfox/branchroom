// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"errors"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// PrivateAreaRunnerCond keeps private work off shared runners: its jobs only go to runners registered to the holder account.
func PrivateAreaRunnerCond(ctx context.Context, runner *ActionRunner) (builder.Cond, error) {
	holder, err := user_model.GetUserByName(ctx, repo_model.PrivateAreaOwner)
	if errors.Is(err, util.ErrNotExist) {
		return builder.NewCond(), nil
	} else if err != nil {
		return nil, err
	}
	if runner.OwnerID == holder.ID {
		return builder.NewCond(), nil
	}
	return builder.Neq{"action_run_job.owner_id": holder.ID}, nil
}

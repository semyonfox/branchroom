// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"fmt"

	issues_model "gitea.dev/models/issues"
)

// BlockerPrivatePublish is set where only publishing can land the work
const BlockerPrivatePublish ReadinessBlocker = "private_publish"

func (r *Readiness) addPrivateArea(ctx context.Context, pr *issues_model.PullRequest) error {
	area, err := pr.BaseRepo.PrivateArea(ctx)
	if err != nil {
		return fmt.Errorf("addPrivateArea: %w", err)
	}
	if area != nil && area.Publishes(pr.BaseBranch) && !pr.HasMerged {
		r.Blockers = append(r.Blockers, BlockerPrivatePublish)
	}
	return nil
}

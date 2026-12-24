// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/container"
	"gitea.dev/services/context"
)

// replacing needs every requested label to exist, or a typo would clear the others. Adding skips unknown ones like Gitea does
func validIssueLabels(ctx *context.APIContext, requested []any, labels []*issues_model.Label, complete bool) bool {
	if complete && requested == nil {
		return false
	}
	missing := container.SetOf(requested...)
	for _, label := range labels {
		if label.RepoID != ctx.Repo.Repository.ID && !(ctx.Repo.Owner.IsOrganization() && label.OrgID == ctx.Repo.Owner.ID) {
			return false
		}
		missing.Remove(label.Name)
		missing.Remove(float64(label.ID))
	}
	return !complete || len(missing) == 0
}

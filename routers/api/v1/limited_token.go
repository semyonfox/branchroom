// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"net/http"
	"strings"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/services/context"
)

// limitedTokenOwnerProfile lets a repository-limited token read the profile of the organisation that owns one of its repositories.
// Renovate asks for it before anything else.
func limitedTokenOwnerProfile(ctx *context.APIContext, doer *user_model.User) bool {
	org := ctx.PathParam("org")
	if org == "" || ctx.Req.Method != http.MethodGet || ctx.Req.URL.Path != "/api/v1/orgs/"+org {
		return false
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, user_model.GetDoerRepositoryIDs(doer))
	if err != nil {
		log.Error("limitedTokenOwnerProfile: %v", err)
		return false
	}
	for _, repo := range repos {
		if strings.EqualFold(repo.OwnerName, org) {
			return true
		}
	}
	return false
}

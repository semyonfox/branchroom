// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"fmt"

	branchroom_model "gitea.dev/models/branchroom"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
)

// CheckPullOpener applies the repository's rule for who may open pull requests.
// An agent is a bot account or a token with an agent identity, one using a person's plain token can't be told apart from them
func CheckPullOpener(ctx context.Context, repo *repo_model.Repository, perm access_model.Permission, poster *user_model.User) error {
	restriction := repo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig().CreationRestriction
	if err := CheckCreationRestriction(perm, unit.TypePullRequests, restriction); err != nil {
		return err
	}
	switch restriction {
	case repo_model.CreationRestrictionPeople:
		if perm.CanWrite(unit.TypePullRequests) { // a maintainer's own agents answer to that maintainer
			return nil
		}
		_, identity, err := branchroom_model.CredentialIdentity(ctx, user_model.GetDoerCredential(poster))
		if err != nil {
			return fmt.Errorf("CheckPullOpener: %w", err)
		}
		if identity != nil || poster.IsTypeBot() {
			return util.ErrorWrapTranslatable(util.ErrPermissionDenied, "repo.pulls.open_people_only")
		}
	case repo_model.CreationRestrictionKnown:
		if perm.IsMemberOrCollaborator() {
			return nil
		}
		known, err := issues_model.HasMergedPullRequestInRepo(ctx, repo.ID, poster.ID)
		if err != nil {
			return fmt.Errorf("CheckPullOpener: %w", err)
		}
		if !known {
			return util.ErrorWrapTranslatable(util.ErrPermissionDenied, "repo.pulls.open_known_only")
		}
	}
	return nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"fmt"
	"strings"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/util"
)

// checkCommentPath accepts a file the pull request touched in any of its commits, or a file at its head for people who can read the code.
// Everybody else gets the same answer as for a file that doesn't exist, because the stored comment quotes the lines above it.
func checkCommentPath(ctx context.Context, doer *user_model.User, gitRepo *git.Repository, issue *issues_model.Issue, treePath string, line int64) error {
	// a reply stays possible after the file has left the pull request
	if isReply, err := issues_model.ReviewExists(ctx, issue, treePath, line); err != nil || isReply {
		return err
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		return fmt.Errorf("checkCommentPath: %w", err)
	}
	pr := issue.PullRequest
	head, err := gitRepo.GetCommit(ctx, pr.GetGitHeadRefName())
	if err != nil {
		return fmt.Errorf("checkCommentPath: %w", err)
	}
	if pr.MergeBase != "" {
		stdout, _, err := gitcmd.NewCommand("rev-list", "--max-count=1").
			AddDynamicArguments(pr.MergeBase + ".." + head.ID.String()).
			AddDashesAndLiteralPaths(treePath).WithRepo(gitRepo).RunStdString(ctx)
		if err != nil {
			return fmt.Errorf("checkCommentPath: %w", err)
		}
		if strings.TrimSpace(stdout) != "" {
			return nil
		}
	}
	notFound := util.ErrorWrapTranslatable(util.NewInvalidArgumentErrorf("file does not exist in this pull request: %s", treePath), "repo.pulls.comment_path_missing", treePath)
	perm, err := access_model.GetDoerRepoPermission(ctx, issue.Repo, doer)
	if err != nil {
		return fmt.Errorf("checkCommentPath: %w", err)
	}
	if !perm.CanRead(unit.TypeCode) {
		return notFound
	}
	entry, err := head.GetTreeEntryByPath(ctx, gitRepo, treePath)
	if err != nil {
		if git.IsErrNotExist(err) {
			return notFound
		}
		return fmt.Errorf("checkCommentPath: %w", err)
	}
	if entry.IsDir() || entry.IsSubModule() {
		return notFound
	}
	return nil
}

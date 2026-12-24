// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"time"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// resyncLostPushes repeats the pull request update of recent pushes that a restart cut off, the branch row is saved first
func resyncLostPushes(ctx context.Context) {
	var branches []*git_model.Branch
	if err := db.GetEngine(ctx).Table("branch").
		Where(builder.Eq{"branch.is_deleted": false}).
		And(builder.Gte{"branch.updated_unix": timeutil.TimeStampNow().AddDuration(-24 * time.Hour)}).
		And("EXISTS (SELECT 1 FROM pull_request INNER JOIN issue ON issue.id = pull_request.issue_id WHERE pull_request.head_repo_id = branch.repo_id AND pull_request.head_branch = branch.name AND pull_request.has_merged = ? AND issue.is_closed = ?)", false, false).
		Find(&branches); err != nil {
		log.Error("resyncLostPushes: %v", err)
		return
	}
	for _, branch := range branches {
		if ctx.Err() != nil {
			return
		}
		if err := resyncLostPush(ctx, branch); err != nil {
			log.Error("resyncLostPush of repo %d branch %s: %v", branch.RepoID, branch.Name, err)
		}
	}
}

func resyncLostPush(ctx context.Context, branch *git_model.Branch) error {
	prs, err := issues_model.GetUnmergedPullRequestsByHeadInfo(ctx, branch.RepoID, branch.Name)
	if err != nil {
		return err
	}
	for _, pr := range prs {
		if pr.Flow != issues_model.PullRequestFlowGithub {
			continue
		}
		if err := pr.LoadBaseRepo(ctx); err != nil {
			return err
		}
		synced, err := git.GetFullCommitID(ctx, pr.BaseRepo, pr.GetGitHeadRefName())
		if err != nil {
			return err
		}
		if synced == branch.CommitID {
			continue
		}
		headRepo, err := repo_model.GetRepositoryByID(ctx, branch.RepoID)
		if err != nil {
			return err
		}
		if head, err := git.GetBranchCommitID(ctx, headRepo, branch.Name); err != nil || head != branch.CommitID {
			return err // the branch row itself is behind, its own push is still being processed
		}
		if err := branch.LoadPusher(ctx); err != nil {
			return err
		}
		// a missing old commit was rewritten away
		err = gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(synced, branch.CommitID).WithRepo(headRepo).RunWithStderr(ctx)
		if err != nil && !gitcmd.IsErrorExitCode(err, 1) && !gitcmd.IsErrorExitCode(err, 128) {
			return err
		}
		log.Info("Repeating the lost push of %s to %-v", branch.CommitID, pr)
		return SyncPullRequestPush(TestPullRequestOptions{
			RepoID: branch.RepoID, Doer: branch.Pusher, Branch: branch.Name, IsSync: true,
			IsForcePush: err != nil, OldCommitID: synced, NewCommitID: branch.CommitID,
		})
	}
	return nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"fmt"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unit"
	"gitea.dev/modules/container"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/system"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// missingRunsState keeps the push comments already looked at, a pull request that rightly has no run is only asked once
type missingRunsState struct {
	Handled []int64 `json:"handled"`
}

func (*missingRunsState) StateName() string {
	return "branchroom-missing-runs"
}

// StartMissingPullRuns starts the runs of pull requests whose event was lost, the push comment is saved before the event is sent
func StartMissingPullRuns(ctx context.Context) error {
	now := timeutil.TimeStampNow()
	var comments []*issues_model.Comment
	if err := db.GetEngine(ctx).Table("comment").
		Join("INNER", "issue", "issue.id = comment.issue_id AND issue.is_closed = ?", false).
		Where(builder.Eq{"comment.type": issues_model.CommentTypePullRequestPush}).
		And(builder.Gte{"comment.created_unix": now.AddDuration(-24 * time.Hour)}).
		And(builder.Lte{"comment.created_unix": now.AddDuration(-2 * time.Minute)}).
		Cols("comment.*").OrderBy("comment.id DESC").Find(&comments); err != nil {
		return fmt.Errorf("StartMissingPullRuns: %w", err)
	}
	var state missingRunsState
	if err := system.AppState.Get(ctx, &state); err != nil {
		return fmt.Errorf("StartMissingPullRuns: %w", err)
	}
	handled, seen := container.SetOf(state.Handled...), make(container.Set[int64])
	next := missingRunsState{Handled: make([]int64, 0, len(comments))}
	changed := false
	for _, comment := range comments {
		next.Handled = append(next.Handled, comment.ID)
		if !seen.Add(comment.IssueID) || handled.Contains(comment.ID) {
			continue // only the latest push of a pull request matters
		}
		changed = true
		if err := startMissingPullRun(ctx, comment); err != nil {
			log.Error("startMissingPullRun of issue %d: %v", comment.IssueID, err)
		}
	}
	if !changed {
		return nil
	}
	return system.AppState.Set(ctx, &next)
}

func startMissingPullRun(ctx context.Context, comment *issues_model.Comment) error {
	pr, err := issues_model.GetPullRequestByIssueID(ctx, comment.IssueID)
	if err != nil {
		return err
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	if !pr.BaseRepo.UnitEnabled(ctx, unit.TypeActions) {
		return nil
	}
	head, err := git.GetFullCommitID(ctx, pr.BaseRepo, pr.GetGitHeadRefName())
	if err != nil {
		return err
	}
	if started, err := db.Exist[actions_model.ActionRun](ctx, builder.Eq{"repo_id": pr.BaseRepoID, "commit_sha": head, "ref": pr.GetGitHeadRefName()}); err != nil || started {
		return err
	}
	pushes, err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": comment.IssueID, "type": issues_model.CommentTypePullRequestPush}).Count(new(issues_model.Comment))
	if err != nil {
		return err
	}
	log.Info("Starting the missing runs of %-v at %s", pr, head)
	n := &actionsNotifier{}
	if pushes == 1 {
		n.NewPullRequest(ctx, pr, nil)
		return nil
	}
	if err := comment.LoadPoster(ctx); err != nil {
		return err
	}
	before := ""
	if push, err := comment.GetPushActionContent(); err == nil && push.IsForcePush && len(push.CommitIDs) == 2 {
		before = push.CommitIDs[0]
	}
	n.PullRequestSynchronized(ctx, comment.Poster, pr, before, head)
	return nil
}

// EmitStalledJobs looks again at runs with jobs that wait for others, a restart can lose the message that those have finished
func EmitStalledJobs(ctx context.Context) error {
	var runIDs []int64
	if err := db.GetEngine(ctx).Table("action_run_job").Distinct("run_id").
		In("status", actions_model.StatusBlocked, actions_model.StatusPending).
		And(builder.Lte{"updated": timeutil.TimeStampNow().AddDuration(-5 * time.Minute)}).Find(&runIDs); err != nil {
		return fmt.Errorf("EmitStalledJobs: %w", err)
	}
	for _, runID := range runIDs {
		if err := EmitJobsIfReadyByRun(runID); err != nil {
			return fmt.Errorf("EmitStalledJobs: %w", err)
		}
	}
	return nil
}

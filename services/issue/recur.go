// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"time"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
)

func spawnRecurringIssueIfNeeded(ctx context.Context, closed *issues_model.Issue, doer *user_model.User) {
	if closed == nil || closed.IsPull {
		return
	}
	meta, err := issues_model.GetIssueTaskMeta(ctx, closed.ID)
	if err != nil || meta.RecurRule == "" {
		return
	}
	if err := closed.LoadAttributes(ctx); err != nil {
		log.Error("spawnRecurringIssueIfNeeded: load attributes for issue[%d]: %v", closed.ID, err)
		return
	}
	if closed.Repo == nil || closed.Repo.IsArchived {
		return
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, closed.Repo, doer)
	if err != nil {
		return
	}

	baseDue := time.Now().UTC()
	if closed.DeadlineUnix != 0 {
		baseDue = closed.DeadlineUnix.AsTime().UTC()
	}
	nextDue := issues_model.NextRecurDeadline(baseDue, meta.RecurRule)

	labelIDs := make([]int64, 0, len(closed.Labels))
	for _, l := range closed.Labels {
		labelIDs = append(labelIDs, l.ID)
	}
	assigneeIDs := make([]int64, 0, len(closed.Assignees))
	for _, a := range closed.Assignees {
		assigneeIDs = append(assigneeIDs, a.ID)
	}
	projectIDs := make([]int64, 0, len(closed.Projects))
	for _, p := range closed.Projects {
		projectIDs = append(projectIDs, p.ID)
	}

	next := &issues_model.Issue{
		RepoID:       closed.RepoID,
		Repo:         closed.Repo,
		Title:        closed.Title,
		Content:      closed.Content,
		PosterID:     doer.ID,
		Poster:       doer,
		Priority:     closed.Priority,
		MilestoneID:  closed.MilestoneID,
		DeadlineUnix: timeutil.TimeStamp(nextDue.Unix()),
	}
	if err := NewIssue(ctx, closed.Repo, perm, next, labelIDs, nil, assigneeIDs, projectIDs); err != nil {
		log.Error("spawnRecurringIssueIfNeeded: create next occurrence for issue[%d]: %v", closed.ID, err)
		return
	}
	_ = issues_model.UpsertIssueTaskMeta(ctx, &issues_model.IssueTaskMeta{
		IssueID:   next.ID,
		IssueType: meta.IssueType,
		RecurRule: meta.RecurRule,
	})
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/timeutil"
)

var trailingNumberRe = regexp.MustCompile(`^(.*?)(\d+)$`)

func NextMilestoneName(name string) string {
	trimmed := strings.TrimSpace(name)
	if m := trailingNumberRe.FindStringSubmatch(trimmed); len(m) == 3 {
		if n, err := strconv.Atoi(m[2]); err == nil {
			return fmt.Sprintf("%s%d", m[1], n+1)
		}
	}
	return trimmed + " 2"
}

func RolloverMilestone(ctx context.Context, repo *repo_model.Repository, source *issues_model.Milestone, doer *user_model.User, targetID int64) (*issues_model.Milestone, int, error) {
	var target *issues_model.Milestone
	var err error
	if targetID > 0 {
		target, err = issues_model.GetMilestoneByRepoID(ctx, repo.ID, targetID)
		if err != nil {
			return nil, 0, fmt.Errorf("RolloverMilestone: %w", err)
		}
	} else {
		nextDue := timeutil.TimeStamp(time.Now().UTC().AddDate(0, 0, 14).Unix())
		if source.DeadlineUnix != 0 && source.DeadlineUnix < timeutil.TimeStamp(253370764800) {
			nextDue = timeutil.TimeStamp(source.DeadlineUnix.AsTime().UTC().AddDate(0, 0, 14).Unix())
		}
		target = &issues_model.Milestone{
			RepoID:       repo.ID,
			Name:         NextMilestoneName(source.Name),
			Content:      source.Content,
			DeadlineUnix: nextDue,
		}
		if err = issues_model.NewMilestone(ctx, target); err != nil {
			return nil, 0, fmt.Errorf("RolloverMilestone: %w", err)
		}
	}

	openIssues, err := issues_model.Issues(ctx, &issues_model.IssuesOptions{
		RepoIDs:      []int64{repo.ID},
		MilestoneIDs: []int64{source.ID},
		IsClosed:     optional.Some(false),
		Paginator:    &db.ListOptions{ListAll: true},
	})
	if err != nil {
		return nil, 0, fmt.Errorf("RolloverMilestone: %w", err)
	}

	moved := 0
	for _, iss := range openIssues {
		oldID := iss.MilestoneID
		iss.MilestoneID = target.ID
		iss.Milestone = target
		iss.Repo = repo
		if err := ChangeMilestoneAssign(ctx, iss, doer, oldID); err != nil {
			return nil, moved, fmt.Errorf("RolloverMilestone: %w", err)
		}
		moved++
	}

	if err := issues_model.ChangeMilestoneStatus(ctx, source, true); err != nil {
		return nil, moved, fmt.Errorf("RolloverMilestone: %w", err)
	}
	return target, moved, nil
}

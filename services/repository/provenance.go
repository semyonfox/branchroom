// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"fmt"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	api "gitea.dev/modules/structs"
)

// CommitOrigin says which agent a commit came from: the one that pushed it, or the one that opened the pull request it was merged from
type CommitOrigin struct {
	*api.AgentIdentity
	PullIndex int64 // 0 for a push
}

// CommitOrigins returns the origins of the commits that came from an agent. withPulls needs read access to pull requests.
func CommitOrigins(ctx context.Context, repo *repo_model.Repository, shas []string, withPulls bool) (map[string]*CommitOrigin, error) {
	pushes, err := branchroom_model.GetPushReceiptsByCommits(ctx, repo.ID, shas)
	if err != nil {
		return nil, fmt.Errorf("CommitOrigins: %w", err)
	}
	origins := make(map[string]*CommitOrigin)
	var rest []string
	for _, sha := range shas {
		if push := pushes[sha]; push != nil {
			origins[sha] = &CommitOrigin{AgentIdentity: push.Identity()}
		} else {
			rest = append(rest, sha)
		}
	}
	if !withPulls || len(rest) == 0 {
		return origins, nil
	}

	pulls := make(map[int64]*issues_model.PullRequest)
	var issueIDs []int64
	if err := db.QueryAndProcessByChunk(rest, func(chunk []string) (out []*issues_model.PullRequest, err error) {
		err = db.GetEngine(ctx).Where("base_repo_id = ? AND has_merged = ?", repo.ID, true).In("merged_commit_id", chunk).Find(&out)
		return out, err
	}, func(pr *issues_model.PullRequest) error {
		pulls[pr.IssueID] = pr
		issueIDs = append(issueIDs, pr.IssueID)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("CommitOrigins: %w", err)
	}
	agents, err := branchroom_model.GetAgentActions(ctx, "issue", issueIDs)
	if err != nil {
		return nil, fmt.Errorf("CommitOrigins: %w", err)
	}
	for issueID, agent := range agents {
		origins[pulls[issueID].MergedCommitID] = &CommitOrigin{AgentIdentity: agent, PullIndex: pulls[issueID].Index}
	}
	return origins, nil
}

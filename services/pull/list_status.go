// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"
	"maps"
	"slices"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
)

// several pulls can share a head, but its checks belong to the base repository
func listPullStatuses(ctx context.Context, issues issues_model.IssueList) (pullIDs [][]int64, lists [][]*git_model.CommitStatus) {
	byRepo := make(map[int64]issues_model.PullRequestList)
	for _, issue := range issues {
		if issue.IsPull && issue.PullRequest != nil {
			byRepo[issue.RepoID] = append(byRepo[issue.RepoID], issue.PullRequest)
		}
	}
	for repoID, prs := range byRepo {
		repo := prs[0].BaseRepo
		heads := pullIDsByHead(ctx, prs)
		for chunk := range slices.Chunk(slices.Collect(maps.Keys(heads)), 500) {
			latest, err := git_model.GetLatestCommitStatusForRepoCommitIDs(ctx, repoID, chunk)
			if err != nil {
				log.Error("listPullStatuses: repo %d: %v", repoID, err)
				continue
			}
			for _, sha := range chunk {
				statuses := excludeWorkflowDispatch(latest[sha])
				if statuses == nil {
					statuses = []*git_model.CommitStatus{}
				}
				for _, status := range statuses {
					status.Repo = repo
				}
				pullIDs = append(pullIDs, heads[sha])
				lists = append(lists, statuses)
			}
		}
	}
	return pullIDs, lists
}

func pullIDsByHead(ctx context.Context, prs issues_model.PullRequestList) map[string][]int64 {
	repo, err := git.OpenRepository(ctx, prs[0].BaseRepo)
	if err != nil {
		log.Error("pullIDsByHead: repo %d: %v", prs[0].BaseRepoID, err)
		return nil
	}
	defer repo.Close()
	heads := make(map[string][]int64, len(prs))
	for _, pr := range prs {
		sha, err := repo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
		if err != nil {
			log.Error("pullIDsByHead: pull %d: %v", pr.ID, err)
			continue
		}
		heads[sha] = append(heads[sha], pr.ID)
	}
	return heads
}

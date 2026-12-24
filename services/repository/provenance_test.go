// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"testing"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/git"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommitOrigins(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	commit := func(ref, from, name string) git.FastImportCommand {
		return git.FastImportCommand{Ref: ref, From: from, Message: name, Files: []git.FastImportFile{{Path: name, Content: name}}}
	}
	dir, err := git.ForceFastImportWithInit(ctx, t.TempDir(), []git.FastImportCommand{
		commit("refs/heads/main", "", "base"), commit("refs/heads/main", "", "human"),
		commit("refs/heads/agent", "refs/heads/main", "one"), commit("refs/heads/agent", "", "two"), commit("refs/heads/agent", "", "three"),
		commit("refs/heads/copy", "refs/heads/main", "unrelated"),
	})
	require.NoError(t, err)
	gitRepo, err := git.OpenRepository(ctx, dir)
	require.NoError(t, err)
	defer gitRepo.Close()
	sha := func(rev string) string {
		c, err := gitRepo.GetCommit(ctx, rev)
		require.NoError(t, err)
		return c.ID.String()
	}

	require.NoError(t, db.Insert(ctx, &branchroom_model.TokenIdentity{TokenID: 900, Agent: "helper", TaskURL: "https://example.org/task"}))
	receipt, err := branchroom_model.RecordPushReceipt(ctx, "access-token:900", repo.ID, "refs/heads/agent", sha("main"), sha("agent"))
	require.NoError(t, err)
	require.NoError(t, branchroom_model.MarkAgentCommits(ctx, repo.ID, receipt.ID, []string{sha("agent"), sha("agent~1"), sha("agent~2")}))

	require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "issue", TargetID: 2, Agent: "opener"}))
	_, err = db.GetEngine(ctx).Where("issue_id = ?", 2).Cols("has_merged", "merged_commit_id").Update(&issues_model.PullRequest{HasMerged: true, MergedCommitID: sha("copy")})
	require.NoError(t, err)

	all := []string{sha("agent"), sha("agent~1"), sha("agent~2"), sha("main"), sha("main~1"), sha("copy")}
	origins, err := CommitOrigins(ctx, repo, all, true)
	require.NoError(t, err)
	require.Len(t, origins, 4)
	for _, pushed := range all[:3] {
		require.NotNil(t, origins[pushed])
		assert.Equal(t, "helper", origins[pushed].Agent)
		assert.Equal(t, "https://example.org/task", origins[pushed].TaskURL)
	}
	require.NotNil(t, origins[sha("copy")])
	assert.Equal(t, "opener", origins[sha("copy")].Agent)
	assert.EqualValues(t, 2, origins[sha("copy")].PullIndex)

	origins, err = CommitOrigins(ctx, repo, all, false)
	require.NoError(t, err)
	assert.Len(t, origins, 3, "a pull request stays hidden from people who can't read pull requests")
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository_test

import (
	"testing"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/require"
)

func TestDeleteRepositoryAgentActions(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	session := &branchroom_model.ReceiveSession{RepoID: 1, ScopeID: 1, ActorID: 2}
	require.NoError(t, db.Insert(ctx, session))
	require.NoError(t, db.Insert(ctx,
		&branchroom_model.AgentAction{Kind: "issue", TargetID: 1},
		&branchroom_model.AgentAction{Kind: "review", TargetID: 1},
		&branchroom_model.AgentAction{Kind: "comment", TargetID: 2},
		&branchroom_model.AgentAction{Kind: "receive", TargetID: session.ID},
		&branchroom_model.AgentAction{Kind: "issue", TargetID: unittest.NonexistentID},
	))
	require.NoError(t, repo_service.DeleteRepositoryDirectly(ctx, 1))
	unittest.AssertCount(t, &issues_model.Review{IssueID: 2}, 0)
	unittest.AssertCount(t, &branchroom_model.AgentAction{}, 1)
	unittest.AssertExistsAndLoadBean(t, &branchroom_model.AgentAction{Kind: "issue", TargetID: unittest.NonexistentID})
}

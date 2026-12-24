// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"testing"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeleteUserPublicationClaims(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	u := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 24})
	area := &branchroom_model.Area{RepoID: 1, HiddenRepoID: 2, ScopeID: 2}
	proposal := &branchroom_model.Publication{PublisherID: u.ID, ApprovedUnix: 1, ApproverID: 1}
	require.NoError(t, db.Insert(ctx, area, proposal))
	candidate := &branchroom_model.AreaPublication{AreaID: area.ID, PullID: 12, CreatedByID: u.ID, TargetBranch: "main", CandidateSHA: "candidate", PublisherID: u.ID}
	published := &branchroom_model.AreaPublication{AreaID: area.ID, PullID: 13, PublisherID: u.ID, PublishedUnix: 1}
	require.NoError(t, db.Insert(ctx, candidate, published))
	require.NoError(t, DeleteUser(ctx, u, true))
	assert.Equal(t, u.ID, unittest.AssertExistsAndLoadBean(t, &branchroom_model.AreaPublication{ID: candidate.ID}).PublisherID, "it may have landed and still has to be recorded")
	assert.Equal(t, u.ID, unittest.AssertExistsAndLoadBean(t, &branchroom_model.AreaPublication{ID: published.ID}).PublisherID)
	claimed, err := branchroom_model.ClaimPublicationPush(ctx, proposal.ID, 2)
	require.NoError(t, err)
	assert.True(t, claimed)
}

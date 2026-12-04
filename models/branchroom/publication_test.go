// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package branchroom

import (
	"strings"
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublicationRejectsIllegalTransitions(t *testing.T) {
	assert.False(t, CanTransitionPublication(PublicationPhasePublishing, PublicationPhaseApproved))
	assert.False(t, CanTransitionPublication(PublicationPhaseDraft, PublicationPhasePublished))
	assert.False(t, CanTransitionPublication(PublicationPhaseDraft, PublicationPhasePublishing))
	assert.False(t, CanTransitionPublication(PublicationPhasePublished, PublicationPhaseApproved))
	assert.True(t, CanTransitionPublication(PublicationPhaseApproved, PublicationPhasePublishing))
	assert.True(t, CanTransitionPublication(PublicationPhasePublishing, PublicationPhasePublished))
	assert.True(t, CanTransitionPublication(PublicationPhasePublishing, PublicationPhaseLandedElsewhere))

	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	started := newTestPublication()
	started.ApprovedUnix = 20
	started.ApproverID = 2
	started.ApprovingGrantID = 3
	started.PublisherID = 7
	require.NoError(t, db.Insert(ctx, started))
	assert.Equal(t, PublicationPhasePublishing, started.Phase())

	claimed, err := ClaimPublicationPush(ctx, started.ID, 8)
	require.NoError(t, err)
	assert.False(t, claimed)
	stored, err := GetPublication(ctx, started.RevisionID, started.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 7, stored.PublisherID)

	claimed, err = ClaimPublicationPush(ctx, started.ID, 7)
	require.NoError(t, err)
	assert.True(t, claimed)

	draft := newTestPublication()
	require.NoError(t, db.Insert(ctx, draft))
	assert.Equal(t, PublicationPhaseDraft, draft.Phase())
	finish := *draft
	finish.PublishedUnix = 30
	finish.PublisherID = 9
	finished, err := FinishPublication(ctx, &finish)
	require.NoError(t, err)
	assert.False(t, finished)
	stored, err = GetPublication(ctx, draft.RevisionID, draft.ID)
	require.NoError(t, err)
	assert.Zero(t, stored.PublishedUnix)
	assert.Zero(t, stored.PublisherID)

	approved := newTestPublication()
	approved.ApprovedUnix = 20
	approved.ApproverID = 2
	approved.ApprovingGrantID = 3
	require.NoError(t, db.Insert(ctx, approved))
	claimed, err = ClaimPublicationPush(ctx, approved.ID, 4)
	require.NoError(t, err)
	assert.True(t, claimed)
	stored, err = GetPublication(ctx, approved.RevisionID, approved.ID)
	require.NoError(t, err)
	assert.Equal(t, PublicationPhasePublishing, stored.Phase())
	assert.EqualValues(t, 4, stored.PublisherID)

	landed := *stored
	landed.PublishedUnix = 40
	landed.PublisherID = 0
	finished, err = FinishPublication(ctx, &landed)
	require.NoError(t, err)
	assert.True(t, finished)
	stored, err = GetPublication(ctx, approved.RevisionID, approved.ID)
	require.NoError(t, err)
	assert.Equal(t, PublicationPhaseLandedElsewhere, stored.Phase())
}

func newTestPublication() *Publication {
	return &Publication{
		RevisionID:   1,
		TargetRef:    "refs/heads/main",
		SourceSHA:    strings.Repeat("a", 40),
		TargetSHA:    strings.Repeat("b", 40),
		CandidateSHA: strings.Repeat("c", 40),
		CreatedUnix:  10,
	}
}

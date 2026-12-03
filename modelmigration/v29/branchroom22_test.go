// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"strings"
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/require"
)

func TestAddBranchroomPublications(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0)
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	require.NoError(t, AddBranchroomReviews(t.Context(), x))
	revision := &branchroomReviewRevisionMigration{ReviewID: 1, CommitSHA: strings.Repeat("a", 40), CreatedByID: 2}
	_, err := x.Insert(revision)
	require.NoError(t, err)

	require.NoError(t, AddBranchroomPublications(t.Context(), x))
	proposal := &branchroomPublicationMigration{
		RevisionID: revision.ID, TargetRef: "refs/heads/main", SourceSHA: revision.CommitSHA,
		TargetSHA: strings.Repeat("b", 40), CandidateSHA: strings.Repeat("c", 40), CreatedUnix: 1,
		ApproverID: 2, ApprovedUnix: 2, ApprovingGrantID: 42, PublisherID: 2, PublishedUnix: 3,
	}
	_, err = x.Insert(proposal)
	require.NoError(t, err)
	require.NoError(t, AddBranchroomPublications(t.Context(), x))
	stored := new(branchroomPublicationMigration)
	found, err := x.ID(proposal.ID).Get(stored)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, proposal, stored)
	found, err = x.ID(revision.ID).Get(new(branchroomReviewRevisionMigration))
	require.NoError(t, err)
	require.True(t, found)
}

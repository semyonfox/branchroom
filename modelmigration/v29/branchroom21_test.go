// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"strings"
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/require"
)

func TestAddBranchroomReviews(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0)
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	require.NoError(t, AddBranchroomReviews(t.Context(), x))
	r := &branchroomReviewMigration{WorkspaceID: 1, RepoID: 1, Ref: "refs/heads/branchroom/review", RefKey: strings.Repeat("a", 64), Title: "Review", CreatedByID: 2}
	_, err := x.Insert(r)
	require.NoError(t, err)
	revision := &branchroomReviewRevisionMigration{ReviewID: r.ID, CommitSHA: "1234567890123456789012345678901234567890", CreatedByID: 2}
	_, err = x.Insert(revision)
	require.NoError(t, err)
	_, err = x.Insert(&branchroomReviewResponseMigration{RevisionID: revision.ID, AuthorID: 3, Verdict: "approve", Body: "Approved"})
	require.NoError(t, err)

	require.NoError(t, AddBranchroomReviews(t.Context(), x))
	count, err := x.Where("revision_id = ?", revision.ID).Count(new(branchroomReviewResponseMigration))
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	_, err = x.Insert(&branchroomReviewRevisionMigration{ReviewID: r.ID, CommitSHA: revision.CommitSHA, CreatedByID: 3})
	require.Error(t, err)
}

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

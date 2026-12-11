// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues_test

import (
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPriorityHelpersAndUpdate(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())

	for _, tc := range []struct {
		raw  string
		want int
		ok   bool
	}{
		{"urgent", issues_model.PriorityUrgent, true},
		{"p1", issues_model.PriorityUrgent, true},
		{"high", issues_model.PriorityHigh, true},
		{"p2", issues_model.PriorityHigh, true},
		{"medium", issues_model.PriorityMedium, true},
		{"p3", issues_model.PriorityMedium, true},
		{"low", issues_model.PriorityLow, true},
		{"p4", issues_model.PriorityLow, true},
		{"none", issues_model.PriorityNone, true},
		{"0", issues_model.PriorityNone, true},
		{"bogus", issues_model.PriorityNone, false},
	} {
		got, ok := issues_model.ParsePriority(tc.raw)
		assert.Equal(t, tc.ok, ok, tc.raw)
		assert.Equal(t, tc.want, got, tc.raw)
	}

	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	require.NoError(t, issues_model.UpdateIssuePriority(t.Context(), issue, issues_model.PriorityUrgent))
	reloaded := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	assert.Equal(t, issues_model.PriorityUrgent, reloaded.Priority)
	assert.Equal(t, "urgent", issues_model.PriorityName(reloaded.Priority))

	assert.Error(t, issues_model.UpdateIssuePriority(t.Context(), issue, 99))
}

func TestSubIssuesLifecycleAndInvariants(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	assert.ErrorIs(t, issues_model.AddSubIssue(ctx, 1, 1), issues_model.ErrSubIssueCycle)

	require.NoError(t, issues_model.AddSubIssue(ctx, 1, 2))
	require.NoError(t, issues_model.AddSubIssue(ctx, 1, 3))

	assert.ErrorIs(t, issues_model.AddSubIssue(ctx, 4, 2), issues_model.ErrSubIssueAlreadyLink)

	assert.ErrorIs(t, issues_model.AddSubIssue(ctx, 2, 1), issues_model.ErrSubIssueCycle)

	children, err := issues_model.GetSubIssues(ctx, 1)
	require.NoError(t, err)
	require.Len(t, children, 2)
	assert.Equal(t, int64(2), children[0].ID)
	assert.Equal(t, int64(3), children[1].ID)

	parent, err := issues_model.GetParentIssue(ctx, 2)
	require.NoError(t, err)
	require.NotNil(t, parent)
	assert.Equal(t, int64(1), parent.ID)

	_, err = db.GetEngine(ctx).ID(2).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
	require.NoError(t, err)

	summaries, err := issues_model.GetSubIssueSummaries(ctx, []int64{1, 999})
	require.NoError(t, err)
	assert.Equal(t, issues_model.SubIssueSummary{Total: 2, Completed: 1}, summaries[1])
	assert.Zero(t, summaries[999].Total)

	require.NoError(t, issues_model.RemoveSubIssue(ctx, 1, 2))
	assert.ErrorIs(t, issues_model.RemoveSubIssue(ctx, 1, 2), issues_model.ErrSubIssueNotExist)
}

func TestSavedViewsCRUD(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	personal := &issues_model.SavedView{RepoID: 1, UserID: 2, Name: "My Urgent", Query: "priority=urgent&state=open", SortType: "priority", ViewType: "list"}
	shared := &issues_model.SavedView{RepoID: 1, UserID: 1, Name: "Team Triage", Query: "state=open&labels=0", SortType: "newest", ViewType: "table", IsShared: true}
	other := &issues_model.SavedView{RepoID: 1, UserID: 4, Name: "Private Other", Query: "state=open"}
	require.NoError(t, issues_model.CreateSavedView(ctx, personal))
	require.NoError(t, issues_model.CreateSavedView(ctx, shared))
	require.NoError(t, issues_model.CreateSavedView(ctx, other))

	views, err := issues_model.ListSavedViews(ctx, 1, 2)
	require.NoError(t, err)
	require.Len(t, views, 2)
	assert.Equal(t, "Team Triage", views[0].Name)
	assert.Equal(t, "My Urgent", views[1].Name)

	require.NoError(t, issues_model.DeleteSavedView(ctx, personal.ID))
	_, err = issues_model.GetSavedViewByID(ctx, personal.ID)
	assert.ErrorIs(t, err, issues_model.ErrSavedViewNotExist)
}

func TestIssueTaskMetaCRUD(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	require.NoError(t, issues_model.UpsertIssueTaskMeta(ctx, &issues_model.IssueTaskMeta{
		IssueID:   1,
		IssueType: "epic",
		RecurRule: "weekly",
	}))
	got, err := issues_model.GetIssueTaskMeta(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, "epic", got.IssueType)
	assert.Equal(t, "weekly", got.RecurRule)

	metaMap, err := issues_model.GetIssueTaskMetaMap(ctx, []int64{1, 999})
	require.NoError(t, err)
	assert.Equal(t, "epic", metaMap[1].IssueType)
	assert.Nil(t, metaMap[999])

	assert.Error(t, issues_model.UpsertIssueTaskMeta(ctx, &issues_model.IssueTaskMeta{IssueID: 1, IssueType: "invalid"}))
}

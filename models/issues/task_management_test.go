// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issues_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm/contexts"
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

	parent, has, err := issues_model.GetParentIssue(ctx, 2)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, int64(1), parent.ID)

	_, err = db.GetEngine(ctx).ID(2).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
	require.NoError(t, err)

	summaries, err := issues_model.GetSubIssueSummaries(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}), []int64{1, 999})
	require.NoError(t, err)
	assert.Equal(t, issues_model.SubIssueSummary{Total: 2, Completed: 1}, summaries[1])
	assert.Zero(t, summaries[999].Total)

	// issue 4 is in the private user2/repo2
	require.NoError(t, issues_model.AddSubIssue(ctx, 1, 4))
	for doerID, total := range map[int64]int{0: 2, 5: 2, 2: 3} {
		var doer *user_model.User
		if doerID != 0 {
			doer = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: doerID})
		}
		summaries, err = issues_model.GetSubIssueSummaries(ctx, doer, []int64{1})
		require.NoError(t, err)
		assert.Equal(t, total, summaries[1].Total, "user %d", doerID)
	}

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

type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) BeforeProcess(h *contexts.ContextHook) (context.Context, error) {
	c.n.Add(1)
	return h.Ctx, nil
}

func (*queryCounter) AfterProcess(*contexts.ContextHook) error { return nil }

func TestIssueFieldFiltersAndSortAt5000Issues(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	const repoID, count = int64(1), 5000

	estimate, err := issues_model.CreateIssueField(ctx, repoID, "Estimate", issues_model.IssueFieldNumber, nil)
	require.NoError(t, err)
	stage, err := issues_model.CreateIssueField(ctx, repoID, "Stage", issues_model.IssueFieldSelect, []string{"todo", "doing", "done"})
	require.NoError(t, err)
	blocked, err := issues_model.CreateIssueField(ctx, repoID, "Blocked", issues_model.IssueFieldCheckbox, nil)
	require.NoError(t, err)
	_, err = issues_model.CreateIssueField(ctx, repoID, "estimate", issues_model.IssueFieldText, nil)
	require.Error(t, err, "names are unique ignoring case")

	issues := make([]*issues_model.Issue, count)
	for i := range issues {
		issues[i] = &issues_model.Issue{RepoID: repoID, Index: int64(10000 + i), PosterID: 2, Title: fmt.Sprintf("bulk %d", i)}
	}
	for chunk := range slices.Chunk(issues, 200) {
		require.NoError(t, db.Insert(ctx, chunk))
	}
	issues = issues[:0]
	require.NoError(t, db.GetEngine(ctx).Where("repo_id = ? AND `index` >= 10000", repoID).OrderBy("`index`").Find(&issues))
	require.Len(t, issues, count)
	var values []*issues_model.IssueFieldValue
	for i, iss := range issues {
		if i%3 != 0 {
			values = append(values, &issues_model.IssueFieldValue{IssueID: iss.ID, FieldID: estimate.ID, NumberValue: float64(i % 10)})
		}
		values = append(values, &issues_model.IssueFieldValue{IssueID: iss.ID, FieldID: stage.ID, OptionID: stage.Options[2-i%3].ID})
		if i%7 == 0 {
			values = append(values, &issues_model.IssueFieldValue{IssueID: iss.ID, FieldID: blocked.ID, BoolValue: true})
		}
	}
	for chunk := range slices.Chunk(values, 500) {
		require.NoError(t, db.Insert(ctx, chunk))
	}

	fieldValues := func(ids []int64, f *issues_model.IssueField) []string {
		got, err := issues_model.GetIssueFieldValues(ctx, ids)
		require.NoError(t, err)
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = f.FormatValue(got[id][f.ID])
		}
		return out
	}

	counter := &queryCounter{}
	unittest.GetXORMEngine().AddHook(counter)

	inRange, err := estimate.ParseFilter("3..5")
	require.NoError(t, err)
	opts := &issues_model.IssuesOptions{
		RepoIDs:      []int64{repoID},
		FieldFilters: []*issues_model.IssueFieldFilter{inRange},
		FieldSort:    &issues_model.IssueFieldSort{Field: estimate, Desc: true},
		Paginator:    &db.ListOptions{Page: 1, PageSize: 50},
	}
	start, before := time.Now(), counter.n.Load()
	ids, total, err := issues_model.IssueIDs(ctx, opts)
	require.NoError(t, err)
	t.Logf("filtered and sorted page of %d issues in %s with %d queries", count, time.Since(start), counter.n.Load()-before)
	assert.Equal(t, int64(2), counter.n.Load()-before, "one query for the page and one for the total")
	// i%10 in 3..5 and i%3 != 0 leaves 1000 of each value, minus the multiples of 3
	assert.EqualValues(t, 1000, total)
	got := fieldValues(ids, estimate)
	assert.Len(t, got, 50)
	assert.True(t, slices.IsSortedFunc(got, func(a, b string) int { return strings.Compare(b, a) }), got)
	assert.Equal(t, "5", got[0])

	ids, _, err = issues_model.IssueIDs(ctx, &issues_model.IssuesOptions{RepoIDs: []int64{repoID}, FieldSort: &issues_model.IssueFieldSort{Field: estimate}})
	require.NoError(t, err)
	got = fieldValues(ids, estimate)
	firstUnset := slices.Index(got, "")
	assert.Positive(t, firstUnset)
	assert.True(t, slices.IsSorted(got[:firstUnset]))
	assert.Empty(t, slices.DeleteFunc(slices.Clone(got[firstUnset:]), func(v string) bool { return v == "" }), "unset values sort last")

	ids, _, err = issues_model.IssueIDs(ctx, &issues_model.IssuesOptions{RepoIDs: []int64{repoID}, FieldSort: &issues_model.IssueFieldSort{Field: stage}, Paginator: &db.ListOptions{Page: 1, PageSize: 5}})
	require.NoError(t, err)
	assert.Equal(t, []string{"todo", "todo", "todo", "todo", "todo"}, fieldValues(ids, stage), "select fields sort by option order")

	all, err := issues_model.CountIssues(ctx, &issues_model.IssuesOptions{RepoIDs: []int64{repoID}})
	require.NoError(t, err)
	for raw, want := range map[string]int64{"true": 715, "false": all - 715} {
		ff, err := blocked.ParseFilter(raw)
		require.NoError(t, err)
		n, err := issues_model.CountIssues(ctx, &issues_model.IssuesOptions{RepoIDs: []int64{repoID}, FieldFilters: []*issues_model.IssueFieldFilter{ff}})
		require.NoError(t, err)
		assert.Equal(t, want, n, raw)
	}

	n, err := issues_model.CountIssueFieldValues(ctx, stage.ID)
	require.NoError(t, err)
	assert.EqualValues(t, count, n)
	require.NoError(t, issues_model.UpdateIssueField(ctx, stage, "Stage", []string{"todo", "doing"}))
	n, err = issues_model.CountIssueFieldValues(ctx, stage.ID)
	require.NoError(t, err)
	assert.EqualValues(t, count-count/3-1, n, "removing an option clears its values")
	require.NoError(t, issues_model.DeleteIssueField(ctx, stage))
	unittest.AssertNotExistsBean(t, &issues_model.IssueFieldValue{FieldID: stage.ID})
	unittest.AssertNotExistsBean(t, &issues_model.IssueFieldOption{FieldID: stage.ID})
}

func TestIssueFieldValueFormats(t *testing.T) {
	sel := &issues_model.IssueField{Name: "Stage", Kind: issues_model.IssueFieldSelect, Options: []*issues_model.IssueFieldOption{{ID: 7, Name: "Doing", LowerName: "doing"}}}
	for _, tc := range []struct {
		field     *issues_model.IssueField
		raw, want string
		bad       []string
	}{
		{&issues_model.IssueField{Kind: issues_model.IssueFieldText}, " a; rm -rf / ", "a; rm -rf /", []string{"line\nbreak", strings.Repeat("x", 256)}},
		{&issues_model.IssueField{Kind: issues_model.IssueFieldNumber}, "2.50", "2.5", []string{"NaN", "Inf", "two"}},
		{&issues_model.IssueField{Kind: issues_model.IssueFieldDate}, "2026-02-28", "2026-02-28", []string{"2026-02-30", "28/02/2026"}},
		{sel, "doing", "Doing", []string{"Done"}},
		{&issues_model.IssueField{Kind: issues_model.IssueFieldCheckbox}, "true", "true", []string{"yes"}},
	} {
		v, err := tc.field.ParseValue(tc.raw)
		require.NoError(t, err, tc.raw)
		assert.Equal(t, tc.want, tc.field.FormatValue(v))
		for _, bad := range tc.bad {
			_, err := tc.field.ParseValue(bad)
			assert.Error(t, err, bad)
		}
		v, err = tc.field.ParseValue("")
		require.NoError(t, err)
		assert.Nil(t, v, "empty clears")
	}
}

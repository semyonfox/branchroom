// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package inbox

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"testing"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/translation"
	pull_service "gitea.dev/services/pull"

	_ "gitea.dev/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBlockedReason(t *testing.T) {
	translation.InitLocales(t.Context())
	require.NoError(t, unittest.PrepareTestDatabase())
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pr.LoadIssue(t.Context()))
	failing := []*git_model.CommitStatus{{RepoID: 1, Context: "lint", State: commitstatus.CommitStatusFailure, TargetURL: "https://example.org/log"}}
	reason, action, err := blockedReason(t.Context(), translation.NewLocale("en-US"), doer, pr, &pull_service.Readiness{ChecksState: commitstatus.CommitStatusFailure, Statuses: failing, Deciding: failing}, "https://example.org/pull")
	require.NoError(t, err)
	assert.Equal(t, "lint failed. This does not block merging.", reason)
	assert.Equal(t, api.InboxAction{Label: "Open log", URL: "https://example.org/log"}, action)
	reason, _, err = blockedReason(t.Context(), translation.NewLocale("en-US"), doer, pr, &pull_service.Readiness{WaitingFor: []string{"niamh"}}, "")
	require.NoError(t, err)
	assert.Empty(t, reason, "waiting for somebody else's review is not the author's problem")
	reason, _, err = blockedReason(t.Context(), translation.NewLocale("en-US"), doer, pr, &pull_service.Readiness{Queued: true, ReviewDecision: issues_model.PullReviewChangesRequested}, "")
	require.NoError(t, err)
	assert.Empty(t, reason, "the merge queue takes it from here")
}

// a new blocker needs its words and its place everywhere a pull request's state is shown
func TestEveryBlockerIsCovered(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var blockers []pull_service.ReadinessBlocker
	files, err := filepath.Glob("../pull/*.go")
	require.NoError(t, err)
	for _, name := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		ast.Inspect(file, func(node ast.Node) bool {
			spec, ok := node.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if kind, ok := spec.Type.(*ast.Ident); ok && kind.Name == "ReadinessBlocker" {
				for _, value := range spec.Values {
					literal, ok := value.(*ast.BasicLit)
					require.True(t, ok)
					code, err := strconv.Unquote(literal.Value)
					require.NoError(t, err)
					blockers = append(blockers, pull_service.ReadinessBlocker(code))
				}
			}
			return true
		})
	}
	require.NotEmpty(t, blockers)
	assert.ElementsMatch(t, blockers, pull_service.BlockerOrder)
	assert.ElementsMatch(t, blockers, slices.Collect(maps.Keys(yourBlockers)), "say in yourBlockers whether the author clears it")

	cli, err := os.ReadFile("../../cli/pr.go")
	require.NoError(t, err)
	cliKeys := regexp.MustCompile(`"[a-z_]+":`).FindAllString(string(cli), -1)
	locale := translation.NewLocale("en-US")
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	for _, blocker := range blockers {
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
		require.NoError(t, pr.LoadIssue(t.Context()))
		pr.Issue.IsClosed = blocker == pull_service.BlockerClosed
		line, err := pull_service.GetStatusLine(t.Context(), doer, pr, &pull_service.Readiness{Blockers: []pull_service.ReadinessBlocker{blocker}})
		require.NoError(t, err)
		assert.Equal(t, string(blocker), line.Code)
		assert.NotEqual(t, locale.TrString("repo.pulls.status.blocked"), line.English(), "%s has no sentence in GetStatusLine", blocker)
		assert.NotContains(t, line.English(), "repo.pulls.status.", "%s has no text", blocker)
		for _, key := range []string{"inbox.queue_off_", "repo.pulls.stack.blocker."} {
			assert.True(t, locale.HasKey(key+string(blocker)), key+string(blocker))
		}
		assert.Contains(t, cliKeys, strconv.Quote(string(blocker))+":", "%s has no text in the CLI", blocker)
	}
}

func TestMain(m *testing.M) {
	unittest.MainTest(m, &unittest.TestOptions{SetUp: func() error {
		setting.Langs, setting.Names = []string{"en-US"}, []string{"English"}
		translation.InitLocales(context.Background())
		return nil
	}})
}

func TestAgentActivity(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	for _, issueID := range []int64{1, 2} {
		require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "issue", TargetID: issueID, Agent: "author-agent"}))
		comment := &issues_model.Comment{IssueID: issueID, Type: issues_model.CommentTypeLabel}
		require.NoError(t, db.Insert(ctx, comment))
		require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "comment", TargetID: comment.ID, Agent: "triage-agent"}))
	}
	comment := &issues_model.Comment{IssueID: 3, Type: issues_model.CommentTypeComment}
	require.NoError(t, db.Insert(ctx, comment))
	require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "comment", TargetID: comment.ID, Agent: "triage-agent"}))
	activities, err := loadAgents(ctx, translation.NewLocale("en-US"), []int64{1, 2, 3}, 0)
	require.NoError(t, err)
	assert.Equal(t, "author-agent", activities[1].author.Agent)
	assert.Equal(t, "triage-agent updated labels", activities[1].event)
	assert.Nil(t, activities[3].author)
	assert.Equal(t, "triage-agent commented", activities[3].event)

	review := &issues_model.Review{IssueID: 1, ReviewerID: 2, Type: issues_model.ReviewTypeComment}
	require.NoError(t, db.Insert(ctx, review))
	require.NoError(t, db.Insert(ctx, &branchroom_model.AgentAction{Kind: "review", TargetID: review.ID, Agent: "triage-agent"}))
	count, err := db.GetEngine(ctx).Where("id = ?", review.ID).Count(new(issues_model.Review))
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
	count, err = db.GetEngine(ctx).Where("id = ?", review.ID).And(humanReview()).Count(new(issues_model.Review))
	require.NoError(t, err)
	assert.Zero(t, count)
	human := &issues_model.Review{IssueID: 1, ReviewerID: 2, Type: issues_model.ReviewTypeComment}
	require.NoError(t, db.Insert(ctx, human))
	count, err = db.GetEngine(ctx).Where("id = ?", human.ID).And(humanReview()).Count(new(issues_model.Review))
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
}

func TestTriageReason(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	require.NoError(t, db.Insert(t.Context(), &issues_model.Review{IssueID: 1, ReviewerID: 2, Type: issues_model.ReviewTypeRequest}))
	reason, err := triageReason(t.Context(), translation.NewLocale("en-US"), 1)
	require.NoError(t, err)
	assert.Equal(t, "Review requested from user2.", reason)
}

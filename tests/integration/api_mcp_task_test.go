// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"testing"

	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

func TestMCPTaskFields(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	token := getUserToken(t, "user2", "all")
	for _, tc := range []struct {
		action, field string
		value         any
	}{
		{"update", "base", "other"},
		{"pr_update", "labels", []int{1}},
		{"create", "answer_comment_id", 0},
		{"update", "state", "resolved"},
		{"sub_add", "sub_index", 0},
		{"read", "title", "ignored"},
		{"update", "body", nil},
	} {
		fields := map[string]any{"owner": "user2", "repo": "repo1", "index": 1, tc.field: tc.value}
		if tc.action == "pr_update" {
			fields["index"] = 3
		}
		if tc.action == "create" {
			delete(fields, "index")
			fields["title"] = "task"
		}
		text, failed := callMCPTool(t, token, "task", map[string]any{"action": tc.action, "fields": fields})
		if assert.True(t, failed, "%s ignored %s", tc.action, tc.field) {
			assert.Contains(t, text, tc.field)
		}
	}
}

func TestMCPReviewPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	token := getUserToken(t, "user2", "all")
	args := map[string]any{"owner": "user2", "repo": "repo1", "index": 3, "review_id": 10, "limit": 1, "page": 2}
	text, failed := callMCPTool(t, token, "review_threads", args)
	assert.False(t, failed, text)
	assert.JSONEq(t, "[]", text)
	delete(args, "review_id")
	args["page"] = 1
	text, failed = callMCPTool(t, token, "read_pr", args)
	assert.False(t, failed, text)
	assert.Contains(t, text, `"reviews_total":8`)
	args["page"] = -1
	_, failed = callMCPTool(t, token, "read_pr", args)
	assert.True(t, failed)
}

func TestMCPWorkFilters(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	token := getUserToken(t, "user2", "all")
	for _, q := range []string{"priority=high,unknown", "state=invalid", "type=unknown", "page=-1", "limit=no", "assignd=true", "assigned=nope"} {
		_, failed := callMCPTool(t, token, "find_work", map[string]any{"query": q})
		assert.True(t, failed, q)
	}
}

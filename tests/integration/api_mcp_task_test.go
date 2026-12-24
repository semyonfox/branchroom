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

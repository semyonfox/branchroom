// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/require"
)

func TestAddIssueFieldsAndAgentRuns(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0)
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	require.NoError(t, AddIssueFieldsAndAgentRuns(t.Context(), x))
	require.NoError(t, AddIssueFieldsAndAgentRuns(t.Context(), x))

	_, err := x.Insert(&issueFieldValueMigration{IssueID: 1, FieldID: 1, TextValue: "a"})
	require.NoError(t, err)
	_, err = x.Insert(&issueFieldValueMigration{IssueID: 1, FieldID: 1, TextValue: "b"})
	require.Error(t, err, "one value per issue and field")

	_, err = x.Insert(&agentRunMigration{RepoID: 1, IssueID: 1, AgentID: 1, Status: "queued", TriggerUserID: 2})
	require.NoError(t, err)
	_, err = x.Insert(&agentRunMigration{RepoID: 1, IssueID: 1, AgentID: 1, Status: "queued", TriggerUserID: 2})
	require.Error(t, err, "one run per issue and agent")
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"strings"
	"testing"

	"gitea.dev/modelmigration/migrationtest"

	"github.com/stretchr/testify/require"
)

func TestAddBranchroomCommitAgent(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0, new(BranchroomPushReceipt))
	defer cleanup()
	old, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	first := &BranchroomPushReceipt{RepoID: 1, OldSHA: old, NewSHA: tip}
	_, err := x.Insert(&BranchroomPushReceipt{RepoID: 1, OldSHA: "", NewSHA: tip},
		&BranchroomPushReceipt{RepoID: 1, OldSHA: old, NewSHA: ""},
		first,
		&BranchroomPushReceipt{RepoID: 1, OldSHA: old, NewSHA: tip})
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, AddBranchroomCommitAgent(t.Context(), x))
	}
	var marks []commitAgentMigration
	require.NoError(t, x.Find(&marks))
	require.Len(t, marks, 1)
	require.Equal(t, tip, marks[0].SHA)
	require.Equal(t, first.ID, marks[0].ReceiptID)
}

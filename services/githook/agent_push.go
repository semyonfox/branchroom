// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package githook

import (
	"context"
	"fmt"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
)

// an agent importing a longer history than this gets only its newest commits marked
const maxAgentPushCommits = 10000

// recordAgentPush keeps a receipt of an agent's push of one ref and marks every commit it brought
func recordAgentPush(ctx context.Context, opts *ReceiveOptions, i int) {
	receipt, err := branchroom_model.RecordPushReceipt(ctx, opts.UserExtDoerData, opts.Repo.ID, string(opts.RefFullNames[i]), opts.OldCommitIDs[i], opts.NewCommitIDs[i])
	if err != nil {
		log.Error("RecordPushReceipt: %v", err)
	}
	if receipt == nil || err != nil || git.IsEmptyObjectID(opts.NewCommitIDs[i]) {
		return
	}
	shas, err := listNewCommits(ctx, opts, i)
	if err != nil {
		log.Error("listNewCommits: %v", err)
		return
	}
	if err := branchroom_model.MarkAgentCommits(ctx, opts.Repo.ID, receipt.ID, shas); err != nil {
		log.Error("MarkAgentCommits: %v", err)
	}
}

// listNewCommits lists the commits of a received ref that no ref had before the push.
// The refs are updated by now, so the ones in this push are left out of the comparison.
func listNewCommits(ctx context.Context, opts *ReceiveOptions, i int) ([]string, error) {
	cmd := gitcmd.NewCommand("rev-list").AddOptionFormat("--max-count=%d", maxAgentPushCommits).
		AddDynamicArguments(opts.NewCommitIDs[i]).AddArguments("--not")
	for _, ref := range opts.RefFullNames {
		cmd.AddOptionFormat("--exclude=%s", ref)
	}
	cmd.AddArguments("--exclude=refs/pull/*/merge", "--glob=refs/*") // a new pull request already has its test merge
	for _, old := range opts.OldCommitIDs {
		if !git.IsEmptyObjectID(old) {
			cmd.AddDynamicArguments(old)
		}
	}
	out, _, err := cmd.WithRepo(opts.Repo).RunStdString(ctx)
	if err != nil {
		return nil, fmt.Errorf("listNewCommits: %w", err)
	}
	return strings.Fields(out), nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"context"

	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
)

const (
	healthWindow = 50   // recent queue outcomes that count
	priorEntries = 20   // a new queue starts as if it had seen this many entries, so one early failure decides nothing
	priorFailure = 0.02 // and this share of them had failed
	groupBelow   = 0.08 // above this share finding the broken ones costs more than groups save, see ADR-0003
)

// Health is how a branch's queue did lately
type Health struct {
	Failed, Outcomes int
}

func (h Health) TestsGroups() bool {
	return (float64(h.Failed)+priorEntries*priorFailure)/float64(h.Outcomes+priorEntries) < groupBelow
}

func GetHealth(ctx context.Context, repoID int64, branch string) (Health, error) {
	failed, outcomes, err := issues_model.CountMergeQueueFailures(ctx, repoID, branch, healthWindow)
	return Health{Failed: failed, Outcomes: outcomes}, err
}

// groupSize is how many pull requests share a run
func (s *queueState) groupSize(ctx context.Context) (int, error) {
	health, err := GetHealth(ctx, s.repo.ID, s.branch)
	if err != nil || !health.TestsGroups() {
		return 1, err
	}
	return s.rule.MergeQueue.MaxEntriesToMerge, nil
}

func UsesGroups(rule *git_model.ProtectedBranch) bool {
	return rule.MergeQueue.GroupingStrategy == git_model.MergeQueueGroupingBatch && rule.MergeQueue.MaxEntriesToMerge > 1
}

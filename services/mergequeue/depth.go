// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import "math"

const (
	smoothing  = 0.1  // each outcome moves an estimate this much, so about the last 20 count
	minHistory = 5    // stay serial until a branch has this many queue outcomes
	retryAbove = 0.01 // below this flake rate a retry only delays telling the author
)

// Estimate is a target branch's recent CI and queue history as moving averages
type Estimate struct {
	Failure float64 // share of queue entries removed for a real failure
	Flake   float64 // share of CI runs that failed and then passed on a rerun
	runs    int
	entries int
}

// weight averages plainly until there is enough history, so the first outcome can't swing an estimate to 0 or 1
func weight(n int) float64 {
	return max(1/float64(n), smoothing)
}

// ObserveRun counts any CI run on the branch's pull requests, not just queue runs, so flakes are learnt quickly
func (e *Estimate) ObserveRun(flaked bool) {
	e.runs++
	e.Flake += weight(e.runs) * (boolToFloat(flaked) - e.Flake)
}

func (e *Estimate) ObserveEntry(removed bool) {
	e.entries++
	e.Failure += weight(e.entries) * (boolToFloat(removed) - e.Failure)
}

// Retry reports whether a failed candidate should run once more before its entry is removed
func (e *Estimate) Retry() bool {
	return e.Flake > retryAbove
}

// Depth is how many prefixes to test at once. Prefix k only lands if all k entries in it pass,
// so keep adding prefixes while that chance is at least minPayoff
func (e *Estimate) Depth(minPayoff float64, limit int) int {
	if e.entries < minHistory {
		return 1
	}
	p := e.Failure + e.Flake
	if e.Retry() {
		p = e.Failure + e.Flake*e.Flake // a flake only removes an entry when its retry fails too
	}
	p = min(max(p, 0.001), 0.999)
	return min(max(int(math.Log(minPayoff)/math.Log(1-p)), 1), limit)
}

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

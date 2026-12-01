// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mergequeue

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDepth(t *testing.T) {
	history := func(entries, removed, runs, flaked int) *Estimate {
		e := &Estimate{}
		for i := range entries {
			e.ObserveEntry(i < removed)
		}
		for i := range runs {
			e.ObserveRun(i < flaked)
		}
		return e
	}

	assert.Equal(t, 1, history(4, 0, 0, 0).Depth(0.25, 8), "serial until there is history")
	assert.Equal(t, 8, history(20, 0, 20, 0).Depth(0.25, 8), "a clean branch goes as deep as allowed")
	assert.Equal(t, 2, history(10, 5, 0, 0).Depth(0.25, 8), "half the entries failing keeps it shallow")
	assert.Equal(t, 6, history(10, 1, 0, 0).Depth(0.5, 8), "a stricter payoff stacks less")

	clean := history(10, 0, 50, 0)
	assert.False(t, clean.Retry(), "a retry would only delay telling the author")
	flaky := history(10, 0, 20, 2)
	assert.True(t, flaky.Retry())
	assert.Equal(t, 20, flaky.Depth(0.25, 20), "flakes that get retried barely count against depth")
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package queue

import "context"

// Probe returns the number of waiting items, unlike GetQueueItemNumber it reports a store that does not answer
func (q *WorkerPoolQueue[T]) Probe(ctx context.Context) (int, error) {
	return q.baseQueue.Len(ctx)
}

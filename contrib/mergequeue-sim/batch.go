// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"math/rand/v2"
	"time"
)

// simulateBatch follows services/mergequeue/batch.go with one run at a time: test the last entry of a batch,
// split a failed batch in half, and give a lone leftover its own run
func simulateBatch(h history, size int, s scenario, rng *rand.Rand) result {
	var (
		res   result
		queue []*entry
		now   float64
		next  int
	)
	arrive := func(until float64) {
		for ; next < len(h.prs) && h.prs[next].arrived/s.speed <= until; next++ {
			src := h.prs[next]
			breakChance := s.humanBreak
			if src.agent {
				breakChance = s.agentBreak
			}
			queue = append(queue, &entry{
				id: next + 1, arrived: src.arrived / s.speed, agent: src.agent, broken: rng.Float64() < breakChance,
				duration: src.duration, month: src.month,
			})
		}
		res.maxBacklog = max(res.maxBacklog, len(queue))
	}
	run := func(n int) bool {
		longest, failed := 0.0, false
		for _, e := range queue[:n] {
			longest = max(longest, e.duration)
			failed = failed || e.broken
		}
		month := h.start.Add(time.Duration(now * s.speed * float64(time.Minute))).Format("2006-01")
		if !failed && rng.Float64() < h.flake[month] {
			failed = true
		}
		now += longest
		res.runs++
		res.runnerMinutes += longest
		arrive(now)
		return !failed
	}
	leave := func(n int, removed bool) {
		for _, e := range queue[:n] {
			res.outcomes = append(res.outcomes, outcome{month: e.month, wait: now - e.arrived, removed: removed, falsely: removed && !e.broken, depth: size})
		}
		queue = queue[n:]
	}
	for next < len(h.prs) || len(queue) > 0 {
		if len(queue) == 0 {
			now = max(now, h.prs[next].arrived/s.speed)
			arrive(now)
		}
		known := 0 // entries up to here are known to fail together
		for {
			n := min(size, len(queue))
			if known > 1 {
				n = (known + 1) / 2
			}
			if known == 1 {
				n = 1
			}
			if run(n) {
				leave(n, false)
				if known -= n; known <= 0 {
					break
				}
				continue
			}
			if n == 1 {
				leave(1, true)
				break // everything behind it is rebuilt as a new batch
			}
			known = n
		}
	}
	return res
}

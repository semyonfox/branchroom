// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"gitea.dev/services/mergequeue"
)

type groupRun struct {
	from, to      int // adds queue[from:to] to everything before it
	start, finish float64
	failed        bool
}

// simulateBatch follows services/mergequeue/batch.go: groups build on each other, a later one starts early when half full,
// a failure is run once more, then the group is split over all runners. A second try costs as much as the first here,
// the real one only repeats the failed jobs.
func simulateBatch(h history, size int, s scenario, rng *rand.Rand) result {
	var (
		res     result
		queue   []*entry
		runs    []*groupRun
		now     float64
		next    int
		split   int // queue[:split] failed together
		removed []bool
	)
	start := func(from, to int) {
		run := &groupRun{from: from, to: to, start: now, finish: now}
		month := h.start.Add(time.Duration(now * s.speed * float64(time.Minute))).Format("2006-01")
		longest, broken := 0.0, slices.ContainsFunc(queue[:to], func(e *entry) bool { return e.broken })
		for _, e := range queue[from:to] {
			longest = max(longest, e.duration)
		}
		for range 2 {
			res.runs++
			run.finish += longest
			if run.failed = broken || rng.Float64() < h.flake[month]; !run.failed {
				break
			}
		}
		runs = append(runs, run)
	}
	stop := func(cancelled []*groupRun) {
		for _, run := range cancelled {
			res.runnerMinutes += min(now, run.finish) - run.start
		}
	}
	leave := func(n int, failed bool) {
		for _, e := range queue[:n] {
			res.outcomes = append(res.outcomes, outcome{month: e.month, wait: now - e.arrived, removed: failed, falsely: failed && !e.broken, depth: size})
			removed = append(removed, failed)
		}
		queue = queue[n:]
		for _, run := range runs {
			run.from, run.to = run.from-n, run.to-n
		}
	}
	groupSize := func() int {
		health := mergequeue.Health{}
		for _, failed := range removed[max(0, len(removed)-50):] {
			health.Outcomes++
			if failed {
				health.Failed++
			}
		}
		if !health.TestsGroups() {
			return 1
		}
		return size
	}
	schedule := func() {
		if split == 1 { // what failed with the group has failed twice already
			leave(1, true)
			split = 0
		}
		if split > 1 {
			if len(runs) > 0 {
				return
			}
			parts, from := min(s.runners, split-1), 0
			for i := range parts {
				to := (split*(i+1) + parts) / (parts + 1)
				start(from, to)
				from = to
			}
			return
		}
		limit := groupSize()
		for len(runs) < s.runners {
			from := 0
			if len(runs) > 0 {
				from = runs[len(runs)-1].to
			}
			waiting := len(queue) - from
			if waiting == 0 || len(runs) > 0 && 2*waiting < limit {
				return
			}
			start(from, from+min(waiting, limit))
		}
	}
	for next < len(h.prs) || len(queue) > 0 {
		finish, arrival := math.Inf(1), math.Inf(1)
		if len(runs) > 0 {
			finish = runs[0].finish // results count in order
		}
		if next < len(h.prs) {
			arrival = h.prs[next].arrived / s.speed
		}
		if finish <= arrival {
			now = max(now, finish)
			run := runs[0]
			runs = runs[1:]
			res.runnerMinutes += run.finish - run.start
			switch {
			case !run.failed:
				leave(run.to, false)
				split = max(split-run.to, 0)
			case run.to == 1:
				stop(runs)
				runs, split = nil, 0
				leave(1, true)
			default:
				stop(runs)
				runs, split = nil, run.to
			}
		} else {
			now = max(now, arrival)
			src := h.prs[next]
			breakChance := s.humanBreak
			if src.agent {
				breakChance = s.agentBreak
			}
			next++
			queue = append(queue, &entry{id: next, arrived: arrival, agent: src.agent, broken: rng.Float64() < breakChance, duration: src.duration, month: src.month})
		}
		res.maxBacklog = max(res.maxBacklog, len(queue))
		schedule()
	}
	return res
}

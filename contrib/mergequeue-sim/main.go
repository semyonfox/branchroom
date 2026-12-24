// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// mergequeue-sim replays a repository's real CI history through merge queue policies.
// contrib/mergequeue-sim/fetch.sh owner/repo > repo.json && go run ./contrib/mergequeue-sim repo.json
package main

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/json"
	"gitea.dev/services/mergequeue"
)

type run struct {
	SHA        string    `json:"sha"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Conclusion string    `json:"conclusion"`
	Attempt    int       `json:"attempt"`
}

type merged struct {
	Merged time.Time `json:"merged"`
	SHA    string    `json:"sha"`
	Agent  bool      `json:"agent"`
}

type dataset struct {
	Repo string   `json:"repo"`
	Runs []run    `json:"runs"`
	PRs  []merged `json:"prs"`
}

type pr struct {
	arrived  float64 // minutes since the first PR
	month    string
	agent    bool
	duration float64 // ADR-0002
}

type history struct {
	start time.Time
	prs   []pr
	flake map[string]float64 // by month, chance a run fails and its rerun passes
}

// GitHub bumps a run's updated time when its logs expire, so longer spans are not CI time
const maxRun = 6 * 60.0

func load(path string) (string, history, error) {
	var d dataset
	b, err := os.ReadFile(path)
	if err != nil {
		return "", history{}, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return "", history{}, err
	}

	// workflows run in parallel, so a commit's CI takes as long as its slowest one
	slowest := map[string]float64{}
	commits, flaked := map[string]int{}, map[string]int{}
	byMonth := map[string][]float64{}
	for _, r := range d.Runs {
		if r.Conclusion != "success" && r.Conclusion != "failure" {
			continue
		}
		m := r.Finished.Sub(r.Started).Minutes()
		if m <= 0 || m > maxRun {
			continue
		}
		month := r.Started.Format("2006-01")
		if _, seen := slowest[r.SHA]; !seen {
			commits[month]++
		}
		slowest[r.SHA] = max(slowest[r.SHA], m)
		byMonth[month] = append(byMonth[month], m)
		if r.Attempt > 1 && r.Conclusion == "success" {
			flaked[month]++
		}
	}

	h := history{flake: map[string]float64{}}
	for month, n := range commits {
		h.flake[month] = float64(flaked[month]) / float64(n)
	}
	slices.SortFunc(d.PRs, func(a, b merged) int { return a.Merged.Compare(b.Merged) })
	rng := rand.New(rand.NewPCG(0, 0))
	for _, p := range d.PRs {
		month := p.Merged.Format("2006-01")
		duration, ok := slowest[p.SHA]
		if !ok {
			// some PRs have no usable runs, so borrow a run from the same month
			same := byMonth[month]
			if len(same) == 0 {
				continue
			}
			duration = same[rng.IntN(len(same))]
		}
		if len(h.prs) == 0 {
			h.start = p.Merged
		}
		h.prs = append(h.prs, pr{arrived: p.Merged.Sub(h.start).Minutes(), month: month, agent: p.Agent, duration: duration})
	}
	if len(h.prs) < 2 {
		return "", history{}, fmt.Errorf("load: %s has too little history", path)
	}
	return d.Repo, h, nil
}

type policy struct {
	name   string
	depth  string
	fixed  int
	retry  string
	hedge  bool
	payoff float64
	batch  int // one run for up to this many entries, instead of one each
}

type scenario struct {
	speed      float64 // arrivals come this many times faster than in history
	runners    int
	humanBreak float64 // chance a PR that passed on its own breaks once combined
	agentBreak float64
	hedgeAbove float64
	maxDepth   int
}

type entry struct {
	id       int
	arrived  float64
	agent    bool
	broken   bool
	retried  bool
	duration float64
	month    string
}

type candidate struct {
	ids           []int
	skip          int // a hedge leaves out this entry in case it fails, 0 for a plain prefix
	start, finish float64
	failed, done  bool
	flaked        bool
}

type outcome struct {
	month   string
	wait    float64
	removed bool
	falsely bool
	depth   int
	retry   bool
}

type result struct {
	outcomes      []outcome
	runnerMinutes float64
	runs          int
	maxBacklog    int
}

func simulate(h history, p policy, s scenario, rng *rand.Rand) result {
	var (
		res   result
		queue []*entry
		cands []*candidate
		now   float64
		next  int
		est   mergequeue.Estimate
		risk  = map[bool]*mergequeue.Estimate{false: {}, true: {}}
	)
	month := func() string {
		return h.start.Add(time.Duration(now * s.speed * float64(time.Minute))).Format("2006-01")
	}
	byID := func(id int) *entry {
		return queue[slices.IndexFunc(queue, func(e *entry) bool { return e.id == id })]
	}
	running := func() int {
		n := 0
		for _, c := range cands {
			if !c.done {
				n++
			}
		}
		return n
	}
	start := func(ids []int, skip int) {
		c := &candidate{ids: ids, skip: skip, start: now}
		// a combined run triggers every workflow its entries' paths do, so it takes as long as the slowest
		longest := 0.0
		for _, id := range ids {
			e := byID(id)
			longest = max(longest, e.duration)
			c.failed = c.failed || e.broken
		}
		c.finish = now + longest
		res.runs++
		if !c.failed && rng.Float64() < h.flake[month()] {
			c.failed, c.flaked = true, true
		}
		cands = append(cands, c)
	}
	drop := func(c *candidate) {
		if !c.done {
			res.runnerMinutes += now - c.start
		}
	}
	retries := func() bool {
		return p.retry == "always" || p.retry == "auto" && est.Retry()
	}
	depth := func() int {
		switch p.depth {
		case "fixed":
			return p.fixed
		case "formula":
			return est.Depth(p.payoff, s.maxDepth)
		}
		return 1
	}
	schedule := func() {
		d := min(depth(), len(queue))
		for i := range d {
			prefix := make([]int, i+1)
			for j := range prefix {
				prefix[j] = queue[j].id
			}
			if !slices.ContainsFunc(cands, func(c *candidate) bool { return c.skip == 0 && slices.Equal(c.ids, prefix) }) {
				if running() >= s.runners {
					return
				}
				start(prefix, 0)
			}
			if !p.hedge || i == 0 {
				continue
			}
			prev := queue[i-1]
			if risk[prev.agent].Failure < s.hedgeAbove {
				continue
			}
			hedged := slices.DeleteFunc(slices.Clone(prefix), func(id int) bool { return id == prev.id })
			if !slices.ContainsFunc(cands, func(c *candidate) bool { return c.skip == prev.id && slices.Equal(c.ids, hedged) }) && running() < s.runners {
				start(hedged, prev.id)
			}
		}
	}
	decide := func(removed bool) {
		head := queue[0]
		queue = queue[1:]
		est.ObserveEntry(removed)
		risk[head.agent].ObserveEntry(removed)
		res.outcomes = append(res.outcomes, outcome{
			month: head.month, wait: now - head.arrived, removed: removed, falsely: removed && !head.broken,
			depth: depth(), retry: retries(),
		})
		kept := cands[:0]
		for _, c := range cands {
			switch {
			case !removed && slices.Contains(c.ids, head.id):
				c.ids = c.ids[1:]
				kept = append(kept, c)
			case removed && c.skip == head.id:
				c.skip = 0
				kept = append(kept, c)
			default:
				drop(c)
			}
		}
		cands = kept
	}
	resolve := func() {
		for len(queue) > 0 {
			head := queue[0]
			i := slices.IndexFunc(cands, func(c *candidate) bool { return c.skip == 0 && len(c.ids) == 1 && c.ids[0] == head.id })
			if i < 0 || !cands[i].done {
				return
			}
			if !cands[i].failed {
				decide(false)
				continue
			}
			if retries() && !head.retried {
				head.retried = true
				cands = slices.Delete(cands, i, i+1)
				start([]int{head.id}, 0)
				return
			}
			decide(true)
		}
	}

	for next < len(h.prs) || len(queue) > 0 {
		soonest := -1
		for i, c := range cands {
			if !c.done && (soonest < 0 || c.finish < cands[soonest].finish) {
				soonest = i
			}
		}
		arrival := -1.0
		if next < len(h.prs) {
			arrival = h.prs[next].arrived / s.speed
		}
		switch {
		case soonest >= 0 && (arrival < 0 || cands[soonest].finish <= arrival):
			c := cands[soonest]
			now = c.finish
			c.done = true
			res.runnerMinutes += c.finish - c.start
			est.ObserveRun(c.flaked)
			resolve()
		case arrival >= 0:
			now = arrival
			src := h.prs[next]
			breakChance := s.humanBreak
			if src.agent {
				breakChance = s.agentBreak
			}
			queue = append(queue, &entry{
				id: next + 1, arrived: now, agent: src.agent, broken: rng.Float64() < breakChance,
				duration: src.duration, month: src.month,
			})
			next++
		default:
			return res
		}
		res.maxBacklog = max(res.maxBacklog, len(queue))
		schedule()
	}
	return res
}

func percentile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	return xs[int(q*float64(len(xs)-1))]
}

type summary struct {
	landed, removed []float64
	falsely         int
	retried         int
	depth           float64
}

func summarise(outcomes []outcome) summary {
	var s summary
	for _, o := range outcomes {
		if o.removed {
			s.removed = append(s.removed, o.wait)
		} else {
			s.landed = append(s.landed, o.wait)
		}
		if o.falsely {
			s.falsely++
		}
		if o.retry {
			s.retried++
		}
		s.depth += float64(o.depth)
	}
	s.depth /= float64(max(len(outcomes), 1))
	return s
}

func main() {
	speed := flag.Float64("speed", 1, "replay arrivals this many times faster")
	runners := flag.Int("runners", 4, "CI runners free for the queue")
	humanBreak := flag.Float64("human-break", 0.05, "chance a human PR that passed alone fails in the queue")
	agentBreak := flag.Float64("agent-break", 0.05, "chance an agent PR that passed alone fails in the queue")
	reps := flag.Int("reps", 50, "replications per policy")
	monthly := flag.Bool("monthly", false, "also show how the adaptive policy changed month by month")
	flag.Parse()

	out := os.Stdout
	s := scenario{speed: *speed, runners: *runners, humanBreak: *humanBreak, agentBreak: *agentBreak, hedgeAbove: 0.1, maxDepth: 8}
	adaptive := policy{name: "adaptive", depth: "formula", retry: "auto", hedge: true, payoff: 0.25}
	policies := []policy{
		{name: "serial", depth: "serial", retry: "never"},
		{name: "serial, retry", depth: "serial", retry: "always"},
		{name: "fixed 4, retry", depth: "fixed", fixed: 4, retry: "always"},
		{name: "c=0.5, retry", depth: "formula", retry: "always", payoff: 0.5},
		{name: "c=0.25, retry", depth: "formula", retry: "always", payoff: 0.25},
		{name: "c=0.25, auto", depth: "formula", retry: "auto", payoff: 0.25},
		adaptive,
		{name: "batch 4", batch: 4},
		{name: "batch 8", batch: 8},
	}
	replay := func(h history, p policy) result {
		var all result
		for r := range *reps {
			rng := rand.New(rand.NewPCG(uint64(r), 1))
			var res result
			if p.batch > 0 {
				res = simulateBatch(h, p.batch, s, rng)
			} else {
				res = simulate(h, p, s, rng)
			}
			all.outcomes = append(all.outcomes, res.outcomes...)
			all.runnerMinutes += res.runnerMinutes
			all.runs += res.runs
			all.maxBacklog = max(all.maxBacklog, res.maxBacklog)
		}
		return all
	}
	for _, path := range flag.Args() {
		repo, h, err := load(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintf(out, "\n%s: %d PRs from %s, speed x%g, %d runners, break human %.0f%% agent %.0f%%\n",
			repo, len(h.prs), h.start.Format("2006-01-02"), *speed, *runners, *humanBreak*100, *agentBreak*100)
		fmt.Fprintf(out, "%-20s %9s %9s %11s %10s %12s %10s %8s\n", "policy", "land p50", "land p95", "removed p50", "false/100", "runner/land", "runs/land", "backlog")
		fmt.Fprintln(out, strings.Repeat("-", 97))
		for _, p := range policies {
			res := replay(h, p)
			sum := summarise(res.outcomes)
			fmt.Fprintf(out, "%-20s %9.1f %9.1f %11.1f %10.1f %12.1f %10.2f %8d\n", p.name,
				percentile(sum.landed, 0.5), percentile(sum.landed, 0.95), percentile(sum.removed, 0.5),
				100*float64(sum.falsely)/float64(len(res.outcomes)), res.runnerMinutes/float64(max(len(sum.landed), 1)), float64(res.runs)/float64(max(len(sum.landed), 1)), res.maxBacklog)
		}
		if !*monthly {
			continue
		}

		fmt.Fprintf(out, "\nadaptive vs serial by month, waits in minutes\n")
		fmt.Fprintf(out, "%-8s %4s %7s %6s %7s %7s %12s %12s %10s\n", "month", "PRs", "CI p50", "flake", "depth", "retry%", "serial p95", "adapt p95", "false/100")
		fmt.Fprintln(out, strings.Repeat("-", 86))
		serial, adapt := replay(h, policies[0]), replay(h, adaptive)
		var months []string
		ci := map[string][]float64{}
		for _, p := range h.prs {
			if len(ci[p.month]) == 0 {
				months = append(months, p.month)
			}
			ci[p.month] = append(ci[p.month], p.duration)
		}
		for _, m := range months {
			of := func(res result) summary {
				return summarise(slices.DeleteFunc(slices.Clone(res.outcomes), func(o outcome) bool { return o.month != m }))
			}
			ss, as := of(serial), of(adapt)
			n := len(as.landed) + len(as.removed)
			fmt.Fprintf(out, "%-8s %4d %7.1f %5.1f%% %7.1f %6.0f%% %12.1f %12.1f %10.1f\n", m, len(ci[m]),
				percentile(ci[m], 0.5), h.flake[m]*100, as.depth, 100*float64(as.retried)/float64(max(n, 1)),
				percentile(ss.landed, 0.95), percentile(as.landed, 0.95), 100*float64(as.falsely)/float64(max(n, 1)))
		}
	}
}

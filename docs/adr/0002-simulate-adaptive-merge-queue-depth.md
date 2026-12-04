# ADR-0002 Replay CI history to choose merge queue depth

The simulator keeps each pull request's recorded CI duration. This accounts
for path filters and changes to workflows over time. Workflows run in
parallel, so the simulated duration of a combined candidate is the longest
duration among its entries.

A candidate at depth k can land only if all k entries pass. The adaptive
policy tests one more prefix while the estimated probability of that
prefix landing stays at or above the configured cutoff and a runner is
available. The production queue uses fixed concurrency. See the [merge
queue design](../branchroom/merge-queue.md#depth-and-feedback) for the
simulator inputs and replay results.

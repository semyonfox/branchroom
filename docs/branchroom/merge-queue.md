# Merge queue

A merge queue tests pull requests together with the ones that will land before
them, so two changes that only break in combination never both reach the branch.
Turn on **Require merge queue** in a branch protection rule. **Merge when ready**
then adds a pull request to the queue, and `/OWNER/REPO/queue/BRANCH` shows it.

Workflows need the `merge_group` event to run on queued changes:

```yaml
on:
  pull_request:
  merge_group:
```

Exclude `gitea-merge-queue/**` from push workflows to avoid paying for the
same run twice.

## What gets tested

| Setting | Runs | Use it when |
| --- | --- | --- |
| Every pull request, and all must pass | One per pull request | Every commit on the branch needs its own green run |
| Every pull request, and the last in a group must pass | One per pull request | Flaky checks shouldn't hold up a group |
| One run per group, split in half if it fails | One per group | Many small changes land and CI is the bottleneck |

The first is the default. With one run per group, the commits inside a group reach
the branch without a run of their own. The result that was tested is always the
exact commit the branch ends up on.

When a group fails, the queue tests the first half. If that passes it lands and
the rest is tested on top. If not, it halves again until one pull request is left.
That one gets a fresh run on its own before it is removed, so a flaky check has to
fail twice to remove someone from a group. In a group of eight, finding one broken change takes
at most six runs, and the other seven still land.

Pull requests that arrive while a group is being tested join the next group. A
second group only starts early when it is full and **Build concurrency** allows
it. If no required check reports anything before the timeout, the whole group is
removed, because the workflow is probably missing `merge_group`.

## Settings

- **Build concurrency** is how many runs the queue asks for at once. 0 pauses it.
- **Minimum** and **maximum group size** bound how many pull requests land
  together. A group smaller than the minimum waits for the time you set.
- **Status check timeout** is how long a check may stay silent.

Over the API these are the `merge_queue` fields of a branch protection. Set
`grouping_strategy` to `ALLGREEN`, `HEADGREEN` or `BATCH`.

## Choosing a group size

`contrib/mergequeue-sim` replays a repository's own CI history through each
policy and prints the wait, the runs and the runner minutes per landed change:

```sh
contrib/mergequeue-sim/fetch.sh OWNER/REPO 90 > repo.json
go run ./contrib/mergequeue-sim -runners 4 repo.json
```

How often a change breaks only once combined can't be read from history, so it is
a setting, 5% by default. Try your own guess and double it before choosing.

In a replay of 289 landings on a busy open source repository, with run times
sampled from its recent CI, four runners and landings arriving ten times faster
than they really did:

| Policy | Median wait | 95th percentile | Runner minutes per landing | Runs per landing |
| --- | --- | --- | --- | --- |
| One at a time | 66 h | 139 h | 49 | 1.08 |
| Four at once, one run each | 15 h | 46 h | 95 | 1.30 |
| Groups of four, one run | 32 h | 74 h | 32 | 0.45 |
| Groups of eight, one run | 25 h | 63 h | 28 | 0.37 |

Groups cost a third of the compute of testing four at once and wait longer,
because the replay tests one group at a time. At the normal pace, groups of eight
halve the runner minutes and wait 11 minutes longer at the median. On a quiet
repository there is little to group and little to save.

## Depth and feedback

The simulator also has an adaptive policy, which picks how many prefixes to test
from recent failure and flake rates. The queue itself uses the fixed settings
above. The rule is in `services/mergequeue/depth.go`, and
[ADR-0002](../adr/0002-simulate-adaptive-merge-queue-depth.md) explains why
durations are replayed per pull request.

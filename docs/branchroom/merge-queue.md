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
| One run per group, split up if it fails | One per group | Many small changes land and CI is the bottleneck |

The first is the default. With one run per group, the commits inside a group reach
the branch without a run of their own. The result that was tested is always the
exact commit the branch ends up on.

When a check fails, the queue first reruns the failed or cancelled jobs once. That
works for Gitea Actions. Required checks from other systems count at once. A pull request is only
removed when the second try fails too, so a flaky test rarely sends anybody away.

When a group fails twice, the queue looks for the broken change with as many runs
at once as **Build concurrency** allows. With 7, a group of eight is searched in
one go. With 1, it is halved each time, which takes at most six rounds. The other
seven still land.

Pull requests that arrive while a group is being tested join the next group. That
one starts early once it is half full, if **Build concurrency** allows it. If no
required check reports anything before the timeout, the whole group is removed,
because the workflow is probably missing `merge_group`.

Finding broken changes costs more than groups save when many of them break. After
about one failure in eight recent pull requests, each one gets its own run until
fewer fail. The queue page says so while that lasts.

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
sampled from its recent CI, four runners and one change in a hundred breaking:

| Policy | Pace | Median wait | 95th percentile | Runner minutes per landing |
| --- | --- | --- | --- | --- |
| One at a time | as it was | 107 min | 9.6 h | 48 |
| Four at once, one run each | as it was | 87 min | 4.1 h | 70 |
| Groups of eight | as it was | 89 min | 3.2 h | 38 |
| Four at once, one run each | ten times faster | 10 h | 37 h | 84 |
| Groups of eight | ten times faster | 1.9 h | 8.2 h | 27 |

With one change in twenty breaking, groups of eight still take about 40% fewer
runner minutes, but the slowest landings take longer than with one run each. If
waiting costs you more than runners, use smaller groups or one run each. Real
waits are longer than replayed ones, so compare policies with it and don't
promise the numbers. On a quiet repository there is little to group and little
to save.

## Depth and feedback

The simulator also has an adaptive policy, which picks how many prefixes to test
from recent failure and flake rates. The queue doesn't use that one. The rule is
in `services/mergequeue/depth.go`, and
[ADR-0002](../adr/0002-simulate-adaptive-merge-queue-depth.md) explains why
durations are replayed per pull request.
[ADR-0003](../adr/0003-merge-queue-groups.md) records how the group rules were
chosen.

# Running CI

Workflows in `.gitea/workflows` or `.github/workflows` run on runners, machines you add to Cearta. There are no hosted runners, so nothing runs until you add one.

## Add a runner

1. Open the runners page of a repository, an organisation or the site: **Settings**, **Actions**, **Runners**.
2. Select **Add a runner**, then **Create registration token**.
3. Copy the Docker commands into a shell on a Linux machine with Docker, or open **Linux with systemd instead**.

The page shows when the runner registers and when it comes online. The token registers one runner and expires after an hour, so a copied command can't be reused later. The commands install a pinned runner release and check it against its checksum before running it.

A runner added to an organisation runs jobs of all its repositories. One added to the site runs jobs of every repository.

### What the runner runs

A runner runs whatever the workflows tell it to, and anyone who can push, or open a pull request when workflows from forks run, can change a workflow. Treat the runner's machine as reachable by all of them. Don't run it on the machine that runs Cearta, or on a server that holds production data or credentials, because setting up a runner gives it control close to root there.

With the commands from **Add a runner**:

- every job runs in a new container that is removed when it ends, so jobs can't see each other's files
- a job gets at most 4 GB of memory, 2 CPUs and 4096 processes
- jobs can't reach a Docker daemon, so `docker build` in a step fails
- jobs share the machine's network

Workflows from forks don't get the repository's secrets, apart from `GITHUB_TOKEN`.

## One container per job

For runners that register for a single job each, start [`contrib/runner-on-demand/launcher.sh`](../../contrib/runner-on-demand/README.md) with a reusable token. Each job gets a new container with its own one-job runner, and the token never enters a job container.

## Caches

`actions/cache` works with the runner from **Add a runner**. It keeps the entries on the runner's machine and decides from the job, not from the workflow, who may read them:

| Job | Reads entries from | Saves entries for |
| --- | --- | --- |
| Push to the default branch | the default branch | the default branch |
| Push to another branch | that branch, then the default branch | that branch |
| Pull request, from a fork or not | that pull request, then its target branch, then the default branch | that pull request only |

So a pull request can use the default branch's cache but can't leave anything in it.

This was tried on 24 December 2026 with runner 6.2.1. Two pull requests from a fork saved entries under the exact keys the default branch looked for next, one of them with `cache-mode: write` in its workflow. The default branch found neither, by key or by prefix, and went on to read only its own entries. The first pull request could still read what it had saved, and a new one could read the default branch's entries. A request without a job's token was refused.

Some setups lose this protection:

- Runners before 6.0 don't record the branch of an entry. The runners page marks them. Update them.
- A `pull_request_target` job runs for the default branch and may only read its cache. Don't set `cache-mode: write` on one that runs the pull request's code.
- A shared cache server trusts anyone with its `external_secret`, who can then write to every cache on it. Never put the secret where a job can read it, or on runners that shouldn't share a cache. The [one-job containers](#one-container-per-job) have no cache for this reason.

To keep npm packages and Go modules when their registries are down, see [Keeping copies of outside packages](package-proxy.md).

## Use CI's build cache on your machine

A Go build on a fresh checkout compiles everything again, even when CI has just done it. Let the default branch's workflow save its build cache, then start from that copy:

```yaml
on:
  push:
    branches: [main]
jobs:
  cache:
    runs-on: ubuntu-latest
    env:
      GOFLAGS: -trimpath
      GOCACHE: /tmp/go-cache
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: go.mod
          cache: false
      - run: go build ./...
      - run: tar -C /tmp -czf go-cache.tgz go-cache
      - uses: actions/upload-artifact@v7
        with:
          name: go-cache
          path: go-cache.tgz
          retention-days: 3
```

Download `go-cache` from the run page, unpack it and build with the same flags:

```sh
mkdir -p ~/.cache/ci && tar -C ~/.cache/ci -xzf go-cache.tgz
GOFLAGS=-trimpath GOCACHE=~/.cache/ci/go-cache go build ./...
```

It only helps with the same Go version, operating system, architecture and build flags. `-trimpath` matters because your checkout is in another directory. Only take the cache from the default branch, because anyone who can write to it decides what ends up in your binary.

Building Cearta after one Go edit, on 4 cores, took 127 s with an empty cache and 19 s with CI's. The cache was 304 MB packed with zstd and 1.5 GB unpacked. For frontend work a filled pnpm store saved about 5 s of 18 s, which isn't worth the setup.

## When a job waits

A job that no runner will take says why on its run page and in the pull request checks:

- **No runner can run jobs of this repository**: add a runner.
- **The runners with the label are offline**: start one of them.
- **The runners with the label are disabled**: enable one on the runners page.
- **No runner has the label**: add a runner with the label, or change the job's `runs-on` to one the runners list.
- **No runner is in the group**: the job asks for a runner group with `runs-on: {group: name}` and none of its runners can be used by this repository.
- **The repository may only use one group**: see below. Its runners are missing, offline or lack the label.

People who can write to Actions also see which runners are meant.

## Keep a repository on certain runners

A runner group can be the only one a repository may use. Open the group on the runners page of the organisation or site, add the repository under **Repositories that only use this group** and save. Every job of the repository then waits for a runner of the group, whatever its workflow says, and the repository's own runners are skipped.

Only people who manage the group can change this, so a repository admin can't lift it. An organisation can't replace a rule set by the site. A group can't be deleted while a repository needs it.

## Ready-made workflows

- [Publish a static site from a release](static-sites.md)
- [Update dependencies with Renovate](renovate.md)

## Moving from GitHub

**Actions**, **Workflow compatibility** lists for each workflow on the default branch whether it will run, needs changes or will not run, with what to change. Repository admins see it, and the API returns the same at `GET /repos/{owner}/{repo}/actions/compatibility`. See [GitHub Actions workflows on Cearta](github-actions-compatibility.md) for the differences it checks.

A repository with no workflows suggests one on its **Actions** page, picked from its files, for Node.js, Go, Python, Rust and Java projects.

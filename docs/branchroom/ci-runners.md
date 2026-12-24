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

## When a job waits

A job that no runner will take says why on its run page and in the pull request checks:

- **No runner can run jobs of this repository**: add a runner.
- **The runners with the label are offline**: start one of them.
- **No runner has the label**: add a runner with the label, or change the job's `runs-on` to one the runners list.

## Moving from GitHub

**Actions**, **Workflow compatibility** lists for each workflow on the default branch whether it will run, needs changes or will not run, with what to change. Repository admins see it, and the API returns the same at `GET /repos/{owner}/{repo}/actions/compatibility`. See [GitHub Actions workflows on Cearta](github-actions-compatibility.md) for the differences it checks.

A repository with no workflows suggests one on its **Actions** page, picked from its files, for Node.js, Go, Python, Rust and Java projects.

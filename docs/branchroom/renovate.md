# Dependency updates with Renovate

[Renovate](https://docs.renovatebot.com/) opens pull requests for outdated dependencies. It runs as a workflow on your own runner, once a week, and its pull requests go through the same checks and reviews as anyone else's.

## Set up the account

Renovate needs an account of its own, so that its pull requests aren't yours and its access stays small.

1. Create a user such as `renovate-bot`.
2. In the organisation that owns the repository, create a team with **Write** on Code and Pull Requests, **Read** on Issues, no access to everything else, and only the repositories Renovate should update. Add the user to it.
3. Protect the default branch. Don't allow the bot to push to it, and require at least one approval, so the bot can't merge its own work.
4. As the bot, create an access token limited to the repository, with an end date and these permissions:

   | Permission | Access |
   | --- | --- |
   | Repository | Read and write |
   | Issue | Read |
   | Organization | Read |
   | User | Read |

A repository owned by a person can only add the bot as a collaborator with write access. The bot can then also start workflows and publish releases there, so use an organisation if you can.

## Set up the repository

1. Under **Settings**, **Actions**, **Environments**, create `renovate`, limited to the default branch, and add the token as `RENOVATE_TOKEN`. A workflow on any other branch can't read it.
2. Copy [`renovate.yml`](../../contrib/branchroom/renovate/renovate.yml) to the folder that already holds your workflows and [`renovate.json`](../../contrib/branchroom/renovate/renovate.json) to the top of the repository. With no workflows yet, use `.gitea/workflows/`. A repository with that folder ignores `.github/workflows/`.
3. Under **Actions**, choose the Renovate workflow and run it once.

## What to expect

- Minor and patch updates share one pull request. A major update gets its own.
- A newer version updates the open pull request.
- A version has to be three days old before it is suggested, which gives a bad release time to be withdrawn.
- There is no dashboard issue and no automatic merging. At most three pull requests are open at once.

Change any of this in `renovate.json`. Adding labels to pull requests also needs write access to Issue on the token, which lets the bot open issues too. The [Renovate documentation](https://docs.renovatebot.com/configuration-options/) lists every option.

The workflow uses Renovate's full image, a download of about 3 GB that already contains npm, Go and other package tools. When Renovate can't update a lock file, the pull request gets a failing `renovate/artifacts` check.

Release notes come from GitHub, which limits requests without a login. If they are missing, add a GitHub token with no permissions to the environment as `RENOVATE_GITHUB_COM_TOKEN` and pass it to the step in `renovate.yml`.

## What the bot can do

This was tried on 24 December 2026 with Renovate 45.50.1 and the settings above. The token could push branches and open and update pull requests. It could not merge, push to the default branch, approve its own work, start workflows, read environments or secrets, change settings, open issues, publish releases or reach any other repository.

The bot can push to branches that aren't protected, and a workflow on such a branch runs like any other. Keep credentials in environments limited to the default branch or to tags, not in repository secrets, which every branch's workflows can read.

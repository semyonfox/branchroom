# Cearta

Cearta is an MIT-licensed fork of [Gitea](https://about.gitea.com/). It is the Git host for this work, including the work agents do.

The fork tracks upstream Gitea and keeps its own changes small enough to merge. Those changes stay here. Nothing in this repository is proposed upstream.

Cearta was called Branchroom until December 2026. The `[branchroom]` configuration section, `.branchroom/` files, `BRANCHROOM_*` variables and `/_branchroom/` clone URLs keep that name, so existing installations need no changes.

## Direction

A normal day should stay on Cearta. Repositories, issues, pull requests, reviews, releases, notifications, Actions, and Git over HTTP and SSH come from Gitea. Cearta adds the gaps that still send people back to GitHub, and the API an agent needs so it can work without someone clicking through the site.

Shipped on top of current Gitea:

- [Open or update a pull request from `git push`](docs/branchroom/push-options.md), with options for labels, drafts and auto-merge.
- [Link branches to tasks and review stacked pull requests](docs/branchroom/agent-review.md). Start at `/{owner}/{repo}/llms.txt` for a Markdown index of the repository and its open work.
- [Share a branch](docs/branchroom/agent-review.md#share-a-branch) with existing readers. Set `[repository] PRIVATE_ONLY = true` on a private host to prevent repositories from being made public, including by site administrators.
- Pull request lists filter by check status and review status, on the repository and on the dashboard.
- `GET /repos/{owner}/{repo}/pulls/{index}/readiness` returns the target branch, head commit, review decision, check state and blockers in one response. The fingerprint is an ETag. Send `expected_base` and `head_commit_id` when merging to guard against a change since review.
- The notification inbox can mark an item done, save it, and filter by why it was sent. The API uses GitHub's `reason` field, and `DELETE /notifications/threads/{id}` marks a thread done.
- Saved replies, from a settings page and from the comment editor.
- Push protection rejects a push whose new commits add a recognisable token or a private key. It stays off until `[repository.secret_scanning] PUSH_PROTECTION` is true. Someone who has checked a match and knows it is not a secret can push it with the reason, as in `git push -o secret_scanning.allow="this is a test key"`. Agents can't.
- Access tokens can expire and can be limited to selected repositories.
- Review comments can suggest a change, including a change that spans lines.
- Choose **Download** to see builds grouped by platform. Cearta uses the publisher’s filenames. If it can’t identify a platform, **View downloads** takes you to the full list. **Clone** has the Git command and source archives.
- For a private app, give a team [read access to Releases](docs/branchroom/private-staging.md#share-an-app-without-sharing-the-code) and leave Code off. They can download the published files without access to the project's branches.
- **Files** jumps past the README. Press `t` to find a file on the selected branch or tag. Open a file and choose **Download file** to save just that file.
- Agents can use the [native MCP endpoint](docs/branchroom/mcp.md) to read and commit files, open pull requests and review a stack without cloning. [Agent tokens and push receipts](docs/branchroom/operations.md#agent-tokens-and-push-receipts) identify the agent behind a push.
- Every token gets 5,000 requests an hour across REST, MCP and the Markdown views, with GitHub's `X-RateLimit-*` headers. `[api] RATE_LIMIT_PER_HOUR = 0` turns the limit off. See [rate limits](docs/branchroom/mcp.md#rate-limits) for the full rule.
- [Pull request previews](docs/branchroom/previews.md) run the target branch and the change side by side on your runner.
- Scanners and review bots can [report findings](docs/branchroom/findings.md) on the lines of a pull request, with SARIF uploads that work with GitHub's action.
- [Renovate](docs/branchroom/renovate.md), [package caches](docs/branchroom/package-proxy.md) and [static sites](docs/branchroom/static-sites.md) have ready settings to copy.
- [Environments](docs/branchroom/environments.md) keep deploy values encrypted on the server, out of Git, with approvals and branch rules.
- A repository can show a link to its own dev environment beside the clone options, with the branch filled in. Set it under **Settings**.
- Branch protection can [require approvals for matching paths](docs/branchroom/operations.md#path-reviewer-rules), from a team or from CODEOWNERS.
- A migration can [bring a repository's settings along](docs/branchroom/forge-import.md) from GitHub, GitLab, Bitbucket Cloud, Gitea, Forgejo and Codeberg, and a pull mirror can [switch to primary](docs/branchroom/github-trial-mirror.md) with a way back.

## Restricted workspaces

Some source has to live outside the ordinary repository. With `[branchroom] ENABLED = true`, Cearta keeps that source in a separate Git store, with grants, a hash-linked audit trail and a narrow HTTPS clone and push path.

Restricted branches support [private review](docs/branchroom/operations.md#restricted-reviews). An approved [publish step](docs/branchroom/operations.md#publish-a-restricted-revision) copies reviewed work to the ordinary repository, where every code reader can see it. There is no SSH, LFS or Actions for restricted workspaces. Read [the operations runbook](docs/branchroom/operations.md) before using real source. The threat model and milestones are in [the implementation plan](docs/branchroom/implementation-plan.md).

## Try Cearta

For a private rehearsal, try [the local demo](docs/branchroom/private-staging.md).
Download a working offline training planner or follow a fictional task through three linked pull requests and approve the first change.
It runs on loopback with a temporary database and needs no hosted services or model credentials.

To try restricted workspaces separately, use a disposable instance.

1. Build a Linux binary with embedded assets using `TAGS=bindata make build`. See the [build requirements](docs/build-setup.md) and [supported deployment](docs/branchroom/operations.md#supported-deployment).
2. Follow the [installation steps](docs/branchroom/operations.md#install) on a disposable instance. Create a throwaway repository and a second account for your teammate.
3. Give your teammate **Read** access to the code. Open **Repository settings → Restricted workspaces**, create a workspace and choose **Set up workspace**. Give them **Can clone** and save.
4. Choose **Copy workspace page link**. Your teammate opens the link, signs in and copies their own clone URL. The [demo walkthrough](docs/branchroom/self-hosted-demo.md#walkthrough) also covers granting and revoking push access.

Use the [backup and restore instructions](docs/branchroom/operations.md#backup) to include the restricted store in a backup. [Company sign-in](docs/branchroom/company-sign-in.md) covers Keycloak, authentik and Entra ID.

## Development

Cearta uses Gitea's local workflow:

- [Setup and requirements](docs/build-setup.md)
- [Development, formatting, and API changes](docs/development.md)
- [Testing](docs/testing.md)

```bash
make build
make fmt
make lint-md
```

`make help` lists the rest. A self-contained binary, the kind the live host runs, needs `TAGS=bindata make build`.

## Credits

Cearta is built on the work of [the Gitea authors](https://github.com/go-gitea/gitea/graphs/contributors) and, before them, [the Gogs authors](https://github.com/gogs/gogs/graphs/contributors). Most of the code here is theirs. If Cearta is useful to you, [support Gitea](https://opencollective.com/gitea).

Cearta is not part of the Gitea project and Gitea does not endorse it. Report Cearta bugs in [this repository's issues](https://github.com/semyonfox/branchroom/issues). See [Contributing to Cearta](CONTRIBUTING.md) for the fork's workflow and Gitea's build guides. `MAINTAINERS` lists upstream Gitea maintainers.

Coding agents write much of the Cearta-specific code. Each of those commits names the agent and model in an `Assisted-by` trailer. Semyon Fox reviews and owns every change.

## Licence

MIT, the same as Gitea. See [LICENSE](LICENSE).

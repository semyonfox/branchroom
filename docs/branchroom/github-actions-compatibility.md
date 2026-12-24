# GitHub Actions workflows on Cearta

Cearta runs workflows with Gitea Actions and reads `.github/workflows` as it is. Most CI workflows run without edits once a runner and the secrets are in place. This page lists what does not.

**Actions**, **Workflow compatibility** checks a repository's workflows against the rows marked checked or partly checked, and against its runners, secrets and called repositories. See [Running CI](ci-runners.md).

It was checked on 16 November 2026 by putting a typical CI workflow through Cearta's workflow parser and trigger matching. The workflow had push, pull request, schedule, manual and merge queue triggers, a matrix test job with a service container, a deploy job with an environment and a reusable release workflow. No job was run on a runner, so the rows marked "runner" follow from how runners are set up and were not tested. Gitea's merge queue reached Cearta on 1 December 2026, so `merge_group` and the `enqueued` and `dequeued` types were rechecked on 3 December.

## What carries over

- The workflow files. If a repository also has `.gitea/workflows`, only that folder is read.
- `push`, `pull_request`, `pull_request_target`, `issues`, `issue_comment`, `release`, `schedule`, `workflow_dispatch` with inputs, `workflow_run`, `create`, `delete`, `fork`, `gollum`, `registry_package`, `merge_group` and the pull request review triggers, with their branch, tag and path filters.
- Matrices, `needs`, `if`, `concurrency` and `permissions`.
- Reusable workflows in the same repository, including `secrets: inherit`.
- `secrets.GITHUB_TOKEN`, the `github` context and `vars`.
- OIDC tokens for jobs with `id-token: write`.

## What breaks

| In the workflow | What happens here | What to do |
| --- | --- | --- |
| `runs-on: ubuntu-latest` (checked) | There are no hosted runners. The job waits until a runner with that label is online, and says why on its run page. | Add a runner, see [Running CI](ci-runners.md). Its default labels include `ubuntu-latest`. |
| `secrets.NAME` (checked) | Empty until the secret is entered again. Secret values can not be copied from GitHub. | Enter each secret in the repository or organisation settings. |
| `environment: production` (checked) | Works once the environment exists here, with its values, required approval and allowed branches. Environment variables, wait timers and deployment statuses don't exist. An environment nobody created gives the job nothing and holds nothing back. | Create the environment and enter its values, see [Environments](environments.md). |
| `on:` `deployment`, `deployment_status`, `check_run`, `check_suite`, `status`, `repository_dispatch`, `label`, `milestone`, `discussion`, `discussion_comment`, `page_build`, `public`, `watch`, `branch_protection_rule` (checked) | Never fire, and nothing warns you. A workflow with only these triggers never runs. | Trigger from `push`, `workflow_dispatch` or `workflow_run`. |
| `pull_request` with `types:` `ready_for_review`, `converted_to_draft`, `locked`, `unlocked`, `auto_merge_enabled`, `auto_merge_disabled` (checked) | Those types never fire. The other types work. | Drop them, or use `opened`, `synchronize` and `reopened`. |
| `release` with `types:` `created`, `prereleased`, `unpublished` (checked) | Those types never fire. | Use `published`, `released`, `edited` or `deleted`. |
| `uses: org/shared/.github/workflows/x.yml@v1` (checked) | A reusable workflow in another repository is looked up on this instance, not on GitHub. The job fails if that repository is not here. | Migrate the shared repository under the same owner and name. |
| `uses: actions/checkout@v4` and other actions | Downloaded from github.com by the runner. Private actions on GitHub can not be fetched. | Give runners access to github.com. Migrate private actions and reference them by full URL. |
| Steps that call the GitHub API: `gh`, `actions/github-script`, actions that comment, label or release (partly checked) | `GITHUB_TOKEN` is a Cearta token and `GITHUB_API_URL` points at Cearta's API, which is modelled on GitHub's but is not the same. There is no GraphQL API. Expect these steps to fail. | Replace them with calls to the Cearta API. |
| Pushing to `ghcr.io` or GitHub Packages with `GITHUB_TOKEN` (checked) | Refused. GitHub does not know the token. | Use a GitHub token stored as a secret. For the package registry here, store an access token with package write access, because `GITHUB_TOKEN` can only read packages. |
| Cloud logins through OIDC | The token issuer is `https://your-branchroom.example/api/actions/oidc`, not GitHub's. Trust policies written for GitHub reject it. | Add the Cearta issuer to the trust policy. |
| Required status checks | Checks are named `workflow / job (event)`, such as `CI / test (24) (pull_request)`, not after the job alone. | Pick the checks again in the branch protection rule after the first run. |
| Uploading SARIF results with `github/codeql-action/upload-sarif` | Works. The job needs `security-events: write` or `contents: write`. | Nothing, see [Findings](findings.md). |
| CodeQL itself, through `github/codeql-action/init` and `analyze` | Not tested. | Use another scanner that writes SARIF, such as Semgrep, Trivy or gosec, and `upload-sarif`. |
| Dependabot and Pages (partly checked) | Neither exists here, so their workflows and config files do nothing. | Use [Renovate](renovate.md) for updates and [publish pages from a release](static-sites.md) to a web server. |
| `actions/cache` (checked) | Works with the runner from **Add a runner**, which keeps entries apart by repository and branch. | Nothing, see [Caches](ci-runners.md#caches). |
| Artifacts and service containers (runner) | They depend on how the runner is set up. A runner needs a container engine for service containers. | Check each on your runner before relying on it. |
| `runs-on: {group: name}` (checked) | The group has to exist here and serve the repository. | Create it on the runners page of the organisation or site. |

## While GitHub is still primary

A repository that mirrors GitHub is created with Actions switched off, so nothing runs here during a trial. To try your workflows, switch Actions on under Actions in the repository settings. They then run on every sync, and scheduled workflows run on both sides. Without secrets most deploy and publish jobs fail harmlessly, but check for jobs that need none.

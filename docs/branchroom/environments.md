# Environments

An environment, like `staging` or `production`, holds the values a deploy needs, such as a database address or an API key. Cearta keeps the values encrypted on the server, outside Git. Each change makes a new revision.

Create one under Settings, Actions, Environments, or with `PUT /api/v1/repos/{owner}/{repo}/environments/{name}`.

For teams that need to keep an encrypted dotenv file in Git, see
[Sharing encrypted dotenv files with SOPS and age](sops-dotenv.md).

## Using values in CI

A job that names the environment gets its values as secrets, over any repository or organisation secret with the same name.

```yaml
jobs:
  deploy:
    environment: production
    runs-on: ubuntu-latest
    steps:
      - run: ./deploy.sh
        env:
          DATABASE_URL: ${{ secrets.DATABASE_URL }}
```

Jobs from a fork's pull request never get them, like secrets.

## Rules

- **Approval.** Jobs wait until a person with write access approves the deployment on the run page or through `POST /repos/{owner}/{repo}/actions/runs/{run}/pending_deployments`. One approval covers every job of that run attempt that deploys there. A re-run needs a new approval. An agent can't approve, change an environment's rules or create environment tokens.
- **Branches.** Only runs on matching branches may deploy, such as `main` or `release/*`. Write a full ref, such as `refs/tags/v*`, for tags. A pattern without `refs/` only matches branches. A job on any other ref fails and says why. New environments allow only the default branch. With no patterns every ref may deploy, and the settings page warns that a workflow anyone with write access pushes could then read the values.
- **Pulling.** Who may read the values outside CI: nobody, readers, writers or admins. New environments start at admins.
- **Agent tokens.** A token identified as an agent cannot pull, change or roll back values, even if its owner can. The MCP tool `environments` shows names, rules and missing entries. `run_workflow` can start a deploy that uses the values in CI. Approval still waits for a person. Keep personal credentials away from agents. An ordinary token acts as its owner.

## Working locally

`gitea env` reads values without keeping them in Git. Set `BRANCHROOM_URL` and supply `BRANCHROOM_TOKEN`, a token with `write:repository`, through a secret manager. Avoid putting tokens on the command line or in shell history. The repository comes from the `origin` remote.

```sh
gitea env run --env dev -- pnpm dev    # the command gets the values, nothing is written to disk
gitea env pull --env dev               # writes .env, readable only by you
gitea env check --env dev              # names the manifest wants that the environment lacks
```

`pull` warns when Git doesn't ignore the file. Delete `.env` whenever you like and pull again. The server keeps the original.

A repository can list the names each environment needs in `.branchroom/env.yaml`. `pull` and `run` stop when one is missing, unless you pass `--allow-missing`, and the settings page shows what is missing.

```yaml
dev: [DATABASE_URL, STRIPE_KEY]
production: [DATABASE_URL, STRIPE_KEY]
```

## Servers and other CI

An environment token reads one environment and nothing else. Create one on the environment's settings page. It is shown once. Supply it as `BRANCHROOM_TOKEN` with `BRANCHROOM_URL` and run `gitea env pull` without `--env` or a repository.

An HTTP client can also send the token as a bearer credential to `GET /api/env/values`. Set `format` to `json`, `dotenv` or `shell`.

## History

Every change is a revision. Restore an earlier revision from the settings page or `POST .../environments/{name}/rollback`, which saves its values as a new revision. `GET .../values?revision=N` reads an earlier revision.

## What it doesn't protect against

Protect branches that can deploy. Review workflow changes and only use trusted runners. Jobs receive plaintext and can send it elsewhere, even when logs mask it. Revocation stops future reads. Rotate an exposed value at its source.

The server can decrypt values. Anyone who has both the database and the site key can do the same. Names, rules, Git content and issue text are outside this encryption. A job whose values cannot be decrypted fails. Deleting an environment is refused while jobs that deploy to it have not started.

## Upgrading an existing site

New values use AES-256-GCM and require a site-specific `SECRET_KEY` or `SECRET_KEY_URI`. The web installer generates a key for a fresh database if you haven't supplied one. Sites using the shared fallback cannot save new encrypted values. Reinstalling does not rotate existing keys.

Old revisions still need their original key. Never replace it to clear a warning. A replacement can make existing data unreadable. Plan a migration with a tested backup before changing keys. Older releases cannot read the new format. See [backup and recovery](operations.md#backup).

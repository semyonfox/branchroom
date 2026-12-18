# Environments

An environment, like `staging` or `production`, holds the values a deploy needs, such as a database address or an API key. Values never go into Git. They are stored encrypted on the server, every change makes a new revision, and every read is recorded.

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
- **Branches.** Only runs on matching branches may deploy, such as `main` or `release/*`. Write a full ref, such as `refs/tags/v*`, for tags. A job on any other ref fails and says why. New environments allow only the default branch. With no patterns every ref may deploy, and the settings page warns that a workflow anyone with write access pushes could then read the values.
- **Pulling.** Who may read the values outside CI: nobody, readers, writers or admins. New environments start at admins.
- **Agents.** Agents never get values, whatever their person could read. They work with environments through MCP: `environments` shows names, rules and what is missing, and `run_workflow` runs a deploy whose jobs use the values inside CI. The runner masks values in the logs agents read, and approval still waits for a person.

## Working locally

`gitea env` reads the values without keeping them in Git. Set `BRANCHROOM_URL` and `BRANCHROOM_TOKEN`, or pass `--url` and `--token`. The repository comes from the `origin` remote.

```sh
gitea env run --env dev -- pnpm dev    # the command gets the values, nothing is written to disk
gitea env pull --env dev               # writes .env, readable only by you
gitea env check --env dev              # names the manifest wants that the environment lacks
```

`pull` warns when Git doesn't ignore the file. Delete `.env` whenever you like and pull again, the server keeps the real copy.

A repository can list the names each environment needs in `.branchroom/env.yaml`. `pull` and `run` stop when one is missing, unless you pass `--allow-missing`, and the settings page shows what is missing.

```yaml
dev: [DATABASE_URL, STRIPE_KEY]
production: [DATABASE_URL, STRIPE_KEY]
```

## Servers and other CI

An environment token reads one environment and nothing else. Create one on the environment's settings page. It is shown once.

```sh
curl -H "Authorization: Bearer $BRANCHROOM_ENV_TOKEN" "https://git.example.com/api/env/values?format=dotenv" > .env
```

`format` is `json`, `dotenv` or `shell`. `gitea env pull --token bre_...` works too, without `--env` or a repository.

## History

Every change is a revision. Restore an earlier revision from the settings page or `POST .../environments/{name}/rollback`, which saves its values as a new revision. `GET .../values?revision=N` reads an earlier revision.

## What it doesn't protect against

Values a job receives are code's to use, so a workflow can still print them encoded or send them elsewhere. Keep the branches that may deploy protected, so only reviewed workflows get values. Anyone who received a value can copy it. Revoking access stops new reads, it can't take back old ones, so change a leaked value at its source. Values are encrypted with the server's `SECRET_KEY`, so anyone with the server and that key can read them all. Back the key up, because values can't be read without it. A job whose values can't be decrypted fails and says so. Deleting an environment is refused while deploys wait on it for approval.

# Command-line client

`cearta` covers a normal day from the terminal: your inbox, starting work on an
issue, pull requests, CI logs and releases. It is a single static binary for
Linux, macOS and Windows that talks to the REST API with an access token.

Build it with `make cearta`. The binaries land in `dist/cli/`.

## Sign in

Create a token in Settings > Applications, then pipe or paste it in. The token
is never passed as an argument, so it stays out of shell history and process
lists.

```sh
cearta auth login --host https://git.example.com
cearta auth setup-git     # let git push and fetch over HTTPS with the same token
cearta auth status
```

The token is stored in `cearta/config.json` in your user config directory, for
example `~/.config/cearta/config.json`, readable only by you. Set
`CEARTA_CONFIG_DIR` to keep it elsewhere. For CI and other automation, set
`CEARTA_HOST` and `CEARTA_TOKEN` instead of signing in. `auth logout` forgets
the token but does not revoke it. Delete it in Settings > Applications for that.

## Repository detection

Inside a clone, `cearta` works out the server and repository from the git
remotes, `origin` first. HTTPS, SSH and `git@host:owner/repo` remotes all work,
as do remotes with credentials in the URL and servers under a subpath such as
`https://example.com/git`. Outside a clone, or to pick another repository, pass
`--repo OWNER/NAME` and, when you are signed in to several servers, `--host`.

## A normal day

```sh
cearta inbox                      # reviews, failures and issues assigned to you
cearta start 12                   # create or switch to bug/12-fix-login from the default branch
git commit -am "Fix login" && git push -u origin HEAD
cearta pr create --draft
cearta ci list                    # runs for the current branch
cearta ci logs --failed
cearta pr ready
cearta pr view                    # checks, reviews and what blocks merging
cearta pr merge --style squash
```

`start` uses the same branch names as the issue page, so the server links the
branch and its pull request to the issue. If a linked branch already exists
locally or on the remote, it switches to that instead.

`pr merge` sends the head commit you reviewed and the target branch, so the
server refuses the merge if someone pushed or retargeted the pull request in
the meantime. The reviewed head is `--head`, your local commit when the branch
is checked out, or otherwise the head the server reports when you run the
command. If something blocks the merge, it lists what and exits without
merging. Add `--auto` to merge once checks and approvals pass.

Other commands: `issue list|view|create|close`, `pr list|diff|checkout`,
`release list|download|create`, `api` for any other endpoint and `completion`
for bash, zsh, fish and PowerShell. Read commands take `--json` and print the
server's JSON.

```sh
cearta release create v1.2.0 dist/app.tar.gz --notes-file CHANGES.md
cearta release download v1.2.0 --dir /tmp/app
cearta api /repos/{owner}/{repo}/branches
```

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Other error, such as the server being unreachable |
| 2 | Wrong usage, such as a missing argument |
| 3 | Not signed in, or the token was rejected |
| 4 | Permission denied |
| 5 | Not found, or you cannot see it |
| 6 | Blocked: the merge is not ready, the head or target changed, or there is a conflict |

## Other clients

The server reports itself to API clients as the Gitea version its source is
based on, with the Cearta version as build metadata, so Gitea's `tea` and the
Gitea SDK enable every feature they support. `GET /api/v1/version` also returns
the Cearta version on its own as `product_version`.

## Coding agents

[`cli/SKILL.md`](../../cli/SKILL.md) is a short skill file that teaches coding
agents to use `cearta`. Give agents a token through `CEARTA_TOKEN` with only the
scopes they need.

# Cearta operations

This runbook covers running Cearta with real restricted source. It assumes the
supported shape below. Anything outside it is unsupported, not merely untested.

## Supported deployment

- One self-hosted, single-tenant Gitea server run by a trusted operator.
- Git 2.43 or later, except 2.43.1. Cearta refuses to start with an older version.
- SQLite, PostgreSQL or MySQL. Cearta refuses to start on MSSQL. SQLite suits one person or a
  trial. Use PostgreSQL or MySQL for a team, because SQLite allows one writer at a time and
  a push that arrives while the server is busy can fail to update its pull request.
- HTTP or HTTPS. Cearta refuses to start under FastCGI.
- `[security] DISABLE_GIT_HOOKS = true`, the default. Cearta refuses to start
  otherwise, because editable server-side hooks run as the service account.
- A TLS-terminating reverse proxy when the server is reachable over a network.
- No Gitea Actions runner on the same host or under the same account. A runner there
  can read the restricted root.
- A dedicated service account. Anything else running as that account, such as another
  CI runner or agent, can read the restricted root.
- Git over SSH through Gitea's built-in server (`START_SSH_SERVER = true` on its own
  port) unless the service account is dedicated. The default mode writes users' keys
  into the service account's `~/.ssh/authorized_keys`.

Site administrators, host administrators and database operators are trusted. Cearta
does not protect restricted source from them. An internet-facing or multi-tenant
deployment needs an independent security review first, see
[production readiness](#production-readiness).

## Keep every repository private

On a dedicated internal host, set `PRIVATE_ONLY = true` under `[repository]`.
It implies `FORCE_PRIVATE` and also prevents administrators from making a
repository public through settings, the API or a first push. The web service
refuses to start if a public repository exists. Review existing visibility and
backups before enabling this option. It never converts an existing site for you.

Require sign-in, disable open registration, set `ENABLE_DEVICE_FLOW = false` under
`[oauth2]` if no device signs in with a code, and keep the host on a private network
with TLS. Check team membership, integrations, mirrors, runner access and backup
permissions separately. Encrypt the storage and its backups. The repository
setting controls visibility within Cearta. It cannot recall copies already
downloaded or prevent a reader from sending their copy elsewhere.

## Git object isolation

Keep confidential commits in a restricted workspace. Its Git objects live in a
separate bare repository. Ordinary Git requests only use the ordinary repository's
object store, even when the client already knows a restricted commit's object ID.

A client with repository access may still be able to fetch objects by ID even
when Git omits their refs from advertisements. Keep confidential data out of
the ordinary object store.

Use **Copy workspace page link** to send the same access-checked page to
teammates. The link contains the ordinary repository name. Keep the workspace
name, clone URL and review links inside the authorised group. Branch protection
controls updates. A name or branch protection rule cannot limit who reads an
ordinary branch.

## Install

1. Create the restricted root as the service account, mode `0700`, outside
   `[repository] ROOT` and outside the served `public`, `templates` and `options`
   directories. Its parents must not be writable by group or other unless sticky.

   ```sh
   install -d -m 0700 -o git -g git /var/lib/gitea/branchroom
   ```

2. Configure it.

   ```ini
   [branchroom]
   ENABLED = true
   RESTRICTED_ROOT = /var/lib/gitea/branchroom
   ;MAX_WORKSPACES_PER_OWNER = 10
   ;MAX_GIT_REQUEST_SIZE = 33554432
   ;GIT_REQUEST_TIMEOUT = 2m
   ```

3. Check `[server] LOCAL_ROOT_URL`. The receive hook calls it for every push. It must be
   loopback, a Unix socket, an IP assigned to this host, or HTTPS with a valid
   certificate. The default derived from `HTTP_ADDR = 0.0.0.0` is `localhost` and works.
4. At the reverse proxy, preserve `Authorization`, never cache `/_branchroom/` or
   `/{owner}/{repository}/-/branchroom`, and allow request bodies up to
   `MAX_GIT_REQUEST_SIZE`. Provisioning copies a repository inside the web request, so
   allow a proxy timeout longer than your largest repository takes to copy.
5. Start Gitea and run `gitea doctor check --run branchroom`.

Route keys in clone URLs are sensitive. Redact `/_branchroom/` paths from proxy and
analytics logs where you can.

## Limits

| Setting | Default | Meaning |
| --- | --- | --- |
| `MAX_GIT_REQUEST_SIZE` | 32 MiB | Largest push or fetch negotiation body. Bodies are held in memory, so this bounds memory per concurrent request. Larger requests from authorised users get 413. |
| `GIT_REQUEST_TIMEOUT` | 2 minutes | Time to read a request body and to run receive-pack. |
| Upload-pack | 10 minutes | Fixed process limit for serving a clone or fetch. |
| `MAX_WORKSPACES_PER_OWNER` | 10 | Workspaces in provisioning, ready or failed state per scope owner. |
| Provisioning | 1 hour | A provisioning attempt older than this is abandoned and can be retried or purged. |

Pushes can only create or fast-forward `refs/heads/branchroom/*`. Incoming objects are
checked with `receive.fsckObjects`, which rejects legacy defects such as zero-padded
file modes that an ordinary Gitea push accepts. While Cearta is enabled, the
ordinary repository refuses updates to `branchroom/*`. Use the restricted clone URL.
Existing branches with this prefix are kept.

Give contractors **Read only** on the ordinary repository, then grant discovery,
source read and source write in Cearta. Restricted pushes need ordinary code
Read because the store is separate and only accepts `refs/heads/branchroom/*`.
Only repository administrators can publish restricted commits to ordinary refs,
including branches, tags and refs used to open pull requests. This restriction also
applies when pushing to a fork of the ordinary repository, and to pull requests opened
from any other repository, fork or not.
Team grants still support discovery and source read only.

## Crawlers

Crawlers that follow every link walk blame, history and diffs for every file at every
commit, and can saturate a server with `git` processes. Cearta serves a
`robots.txt` that disallows those pages unless you provide
`custom/public/robots.txt`. Many AI crawlers ignore it, so on a public instance also:

- set `[service] REQUIRE_SIGNIN_VIEW = expensive`, which sends anonymous visitors of
  those pages to sign in
- enable `[qos]`, which serves signed-in users first when the server is busy
- rate limit blame, compare, archive, `.diff` and `.patch` per IP at the reverse
  proxy, or put a proof-of-work proxy such as [Anubis](https://github.com/TecharoHQ/anubis)
  in front of them

## Monitoring

- **Site administration > Health and limits** shows the database, disks, queues, runners, waiting jobs, scheduled
  tasks, GitHub sync, mirrors, company sign-in, the last backup and the last restore test, each with the next action.
  The page refreshes itself, and a part that breaks shows within a minute. Under it are the limits that make the
  site refuse or delete something.
- The `branchroom_integrity` cron task runs at start and every six hours. A failure
  becomes a system notice under Site administration. It verifies every audit chain,
  that each workspace has its store and a verified receive hook, and that no store
  lacks a workspace.
- A ready workspace whose store is missing, for example after restoring a dump taken
  without `--branchroom-stores`, is never served. Clones and pushes fail as if it did
  not exist, the handoff page leaves it out and its owner sees **copy missing** in
  the workspace settings. Restore the store, or purge the workspace.
- `gitea doctor check --run branchroom` runs the same check on demand. `--fix` only
  reinstalls receive hooks. It never deletes a store or repairs an audit row, since
  either would destroy restricted source or evidence. A broken audit chain means rows
  were changed outside Gitea and should be investigated as an incident.

## SQLite journal mode

A new site on a local disk uses SQLite's write-ahead log (`[database] SQLITE_JOURNAL_MODE = WAL`), so pages do not
wait while something is saved. An existing site keeps its mode until you set it.

- Never use `WAL` when the database is on NFS, SMB or another network mount, it can corrupt the database. The
  installer picks `DELETE` there, and the health page warns about it.
- The mode stays with the database file. To go back, set `DELETE` and restart, removing the line is not enough.
- With `WAL`, recent changes live in `gitea.db-wal`. Never copy `gitea.db` alone while the site runs, use `gitea dump`.

`go run ./contrib/branchroom/sqlite-journal-bench -dir DIR` compares both modes on your own disk. On a workstation NVMe
disk with 8 readers and 2 writers, `WAL` served about 29,500 reads a second against 4,600 with `DELETE`, and the slowest
1% of reads took 2 ms against 54 ms.

## Backup

`contrib/branchroom/backup.sh` runs `gitea dump`, tests the archive and records the result for the health page. Run
it every day as the service account:

```sh
GITEA=/usr/local/bin/gitea CONFIG=/etc/gitea/app.ini STATUS_DIR=/var/lib/gitea/data/ops-status \
  contrib/branchroom/backup.sh /backups --branchroom-stores
```

`STATUS_DIR` is `ops-status` inside `APP_DATA_PATH`. Leave `--branchroom-stores` out only on a site without private
workspaces. The archive holds every repository and `app.ini`, so encrypt it before it leaves the host. The script does
not delete old archives. Another backup tool can report with `ops-status.sh STATUS_DIR backup ok "message"`.

`gitea dump` leaves the restricted root out unless you add `--branchroom-stores`. With
it, the archive holds restricted source, so keep it at least as protected as that source.

1. Stop Gitea, or take an atomic filesystem snapshot of the database and the restricted
   root together. A store and its database row must come from the same moment.
2. `gitea dump --branchroom-stores --database <type> --file gitea-dump.zip` writes the
   stores under `branchroom/` with their modes, and creates the archive as `0600`.
   Encrypt it before it leaves the host.
3. Back up `custom/conf/app.ini` separately. It holds secrets. If you use
   `SECRET_KEY_URI`, also preserve the exact key it points to. Keep that key
   separate from the database backup and restrict access to both.

## Test a restore

A backup counts once it has been restored. `restore-check.sh` unpacks an archive into its own scratch directory, starts
a separate site from it on `127.0.0.1` and checks the database, every repository, attachment, LFS file and package file,
clones over HTTP, private workspaces, and that `SECRET_KEY` opens the stored secrets. Then it removes the scratch
directory.

```sh
GITEA=./gitea STATUS_DIR=./status contrib/branchroom/restore-check.sh /backups/cearta-20261224T030000Z.zip
```

Run it every month, best on another machine, and copy `status/restore.json` to the site's `ops-status` directory. It
needs free space for the unpacked archive, `python3`, `sqlite3` and a dump for SQLite. On PostgreSQL or MySQL, make one with
`--database sqlite3`, which tests the data but not the restore into your own database server. If `SECRET_KEY` is not in
`app.ini`, pass it with `KEY_FILE`.

The scratch site sends no mail, webhooks or mirror pushes. On Linux it also gets its own network without a way out,
where the system allows that.

## Restore

1. Restore the dump as for any Gitea instance. On SQLite, load `gitea-db.sql` with
   `contrib/branchroom/load-dump.py gitea-db.sql gitea.db`. `sqlite3` itself can only do it
   from version 3.50, and Ubuntu 24.04 ships 3.45.
2. As the service account, move `branchroom/` from the unpacked dump to the new
   `RESTRICTED_ROOT`. `unzip` and `tar -xpf` keep its `0700` mode. Check it with
   `stat -c %a`, because Gitea will not serve stores from a root that others can read.
3. Restore the original configuration and site key before starting Gitea.
   Point `RESTRICTED_ROOT` at the restored store. Verify you can read a test
   environment revision without logging its value.
4. Run `gitea doctor check --run branchroom`. If the executable, config or restricted
   root moved, it reports receive hooks that fail verification. Run it again with
   `--fix`, then once more without, which must be clean.
5. Clone a restricted workspace through its handoff page to confirm.

`contrib/branchroom/restore-drill.sh` rehearses all of this on throwaway instances,
deleting the original, restoring to different paths and pushing again afterwards. Run it after upgrading Gitea
or changing the backup procedure.

## Upgrade

Before merging Gitea's newest code, `contrib/branchroom/trial-merge.sh` lists the files that would clash and the new
database migrations. It changes nothing. The **Cearta trial merge** workflow runs it every Monday. With `STATUS_DIR` set,
the result also shows on the health page.

1. Back up as above.
2. Replace the binary at the same path and restart. Migrations run on start.
3. Run `gitea doctor check --run branchroom`. If the binary or config path changed, run
   it with `--fix`.

Publish approved restricted revisions before upgrading a site that ran under the
name Branchroom. The commit author changed with the name, so a publication left
pending goes stale and needs a new approval.

Check [environment key requirements](environments.md#upgrading-an-existing-site)
before the first write. To roll back across the change in encryption format,
stop the server and restore the old binary with its matching pre-upgrade data,
configuration and key. Restoring a snapshot also discards subsequent changes.

Cearta tracks its own migrations in the `branchroom_version` table, apart from
upstream's numbering, so upstream releases can add migrations freely. Earlier Cearta
builds numbered them inside upstream's sequence, first 352 to 358 and then 369 to 375.
On first start such a database is rewound to just before those numbers, upstream's
migrations run, and Cearta's replay under their own tracking. The replay changes
nothing they already created.

## Incidents

Suspected disclosure of restricted source:

1. Revoke the affected grants in **Settings > Restricted workspaces**. Each new request needs
   an active grant. Remove any remaining access through teams or direct grants.
   An already authorised clone or fetch request may finish, but each later Git
   request is checked again. A push the server already claimed may finish.
   Anyone who already has a clone or other copy keeps that data.
2. Rotate the clone URL if it was exposed. Revoking a grant leaves the URL valid
   for people who still have access. Rotation disables the old URL for all new requests.
3. Export the audit evidence first, because the audit page is a Cearta route too.
   To shut everything at once, set `[branchroom] ENABLED = false` and restart. Every
   Cearta route returns 404 and claimed pushes are rejected in the hook.
4. Read the audit trail. Open the scope's **Audit evidence** page in the repository's
   **Settings > Restricted workspaces**. Filter by actor, kind or UTC date range, check the chain
   status and select **Export evidence** to download JSON Lines. Exports contain
   the filtered events and decisions followed by a summary of the whole scope's
   chain verification. Each export is recorded in the audit trail. Decisions whose audit event is
   missing have sequence zero and empty hash fields in the export.
   Run the doctor check to confirm the chain is intact.
   Usernames are resolved when exporting. The recorded actor ID remains the identity
   in the hash chain.
   **Request authorised** records a permission decision. The audit trail does not
   record whether a clone or fetch delivered any data. Permission decisions expire
   when created because they cannot be reused. Grant creation and renewal
   events carry `not_before_unix` and `expires_unix` in `details`. Grant creation,
   renewal and revocation also store the grantee username or team name at the time
   of the change. Later renames do not change this evidence.
   **Push accepted** (`receive_accepted`) means Git confirmed the ref updates.
   **Push rejected** records a rejection. **Push outcome unconfirmed** means Git
   returned no complete status report and the outcome is unknown. Receive outcome
   events include ref names and old/new object IDs when available. Treat exports
   as restricted information.
5. Retire the workspace if it should no longer be used, then purge it when its source
   is no longer needed. Repository deletion keeps the audit chain.

## Production readiness

The November 2026 review (`review-2026-11.md`) covered restricted workspaces
on the supported deployment. Its findings predate the current
[deployment environments](environments.md).

- Restricted objects are never served by public Git, web, API, dump or local import
  paths, and every gateway cell of the access matrix is asserted.
- Grant, revocation, rotation, retirement, purge and deletion work end to end in a
  browser and with real Git clients.
- Backup, restore to new paths and hook repair work in a drill, and an upgrade
  rehearsal on a copy of the live LAN instance migrated and served its real workspaces.
- The Cearta suites pass on SQLite, PostgreSQL and MySQL. Both Docker images build
  and start with restricted workspaces enabled.

Not done, so not supported:

- An independent security review. Required before internet exposure.
- Restricted CI.
- SSH and LFS for restricted workspaces.
- Site-wide audit search, an audit retention policy and per-user rate limits.
  The audit evidence page covers one scope. API limits apply per token.
- One-use leases for environment values and external key management. The
  server can decrypt values with the site key. Keep it separate from database
  backups and review workflows before approving a deployment.

## Grant lifetimes and offboarding

`[branchroom] DEFAULT_GRANT_DURATION` defaults to `2160h` (90 days). New user
and team grants without an expiry, including the scope creator's discovery grant,
expire after this duration. It must be positive. `MAX_GRANT_DURATION` defaults to
`0`, meaning no cap. Both settings use Go durations, for example `168h` for seven
days. Explicit expiries beyond the maximum, and non-expiring grants when a maximum
is set, are rejected. The default lifetime is capped at the maximum.

Repository owners can renew active grants from the workspace settings. Choose the new
expiry in the renewal dialog. It starts at the default duration from now, capped at
the maximum. Renewal is audited.
Expiries within seven days are highlighted. Existing grants keep their expiry
until renewed or revoked.

Site administrators can inspect direct and team grants on the user edit page and
revoke all active direct grants. Each revocation is audited. Team access remains
until membership or the team's grant is removed. Prohibiting login blocks access
on the next request. Deleting an account or a team revokes its grants and
keeps the grant rows as audit history.

Use **Remove person** to revoke all direct grants in this repository at once.
The checked collaborator option also removes their repository collaboration.
Both changes are audited. Team membership must be removed separately.

## Repository-limited tokens

A token limited to selected repositories can only access those repositories,
including their issues, pull requests and Git data. It cannot create, fork or
generate or transfer repositories, accept or reject transfers, use site administrator
powers or impersonate another user.
Account and organisation resources, including emails, keys, teams, runners,
variables, secrets and token lists, return `403 Forbidden`.

The API also permits `GET /user` for identity, `GET /version`, `GET /settings/*`,
the token owner's profile at `GET /users/{username}`, and repository and issue searches.
Other user profiles return `403 Forbidden`. OAuth userinfo omits organisation and
team memberships.
Search results include only allowed repositories. Account notification and activity
API endpoints are blocked. Repository notification endpoints and RSS/Atom feeds
respect the repository list. Container catalog listing is unavailable.

Commit references cannot change issues outside the repository list. Scheduled
auto-merges retain the scheduling token's restrictions and cannot run after it
expires or is revoked.

## Secret push protection

Push protection is off by default. Turn it on with:

```ini
[repository.secret_scanning]
PUSH_PROTECTION = true
```

Push protection checks new commit content in Git pushes to branches, tags,
AGit and other commit refs, including restricted workspace pushes. It also checks
web and API file commits, PR merges and branch updates, merge queue landing and
tags created in Cearta. Merge commits are checked for lines added relative
to every parent. A match names the file, line and commit and shows a redacted prefix.

The scan excludes history already on ordinary branches or tags or reachable
from the previous tips of the refs being updated. It also excludes commit and
tag messages, non-commit ref targets, LFS payloads and binary files. The binary
exception is UTF-16 with a byte-order mark, up to 1 MiB per file. Wiki writes,
pull mirrors, push mirror exports, repository migration and import, PR preview
refs and merge queue staging are outside push protection. A destination that
receives a push mirror applies its own policy.

An ordinary hook batch of up to 500 refs, a restricted receive or a direct tag
creation is rejected if its scan exceeds 32 MiB or 30 seconds of wall-clock
time. Host load affects how much fits in 30 seconds. When
`ALLOW_BYPASS` is enabled, a person can review the commits and retry with a
reason to override a false alarm or an incomplete scan:

```sh
git push -o secret_scanning.allow="this key only exists in a test"
```

`secret_scanning.allow=true` is refused because it gives no reason. The override
leaves a notice under Site Administration, System Notices, with the pusher,
repository, refs, redacted matches and reason. Set `ALLOW_BYPASS = false` to
disable it.

Bot accounts and tokens with an agent identity can't override a match. The agent
has to remove the secret or ask a person to push the commits. Once they are on a
branch, the agent can carry on from them. An agent that pushes with a person's
own password, SSH key or ordinary token can't be told apart from that person, so
give each agent its own token.

For a timeout, retry when the host is less busy. Split large pushes into
smaller batches of commits where possible. If one commit adds over 32 MiB of
text, use an allowed override or import the history by migration.

Web merges, Sync Fork and Merge Upstream, web and API file edits, and web and
API tag creation have no override. If an operation hits a limit, retry a
timeout or reduce the size of the change. Where ref permissions allow it, an
operator can prepare the equivalent change locally and push from Git with
the override enabled. Use migration for bulk imports.

Push protection is enabled on the live host. git-sync sends no override, so a
rejected ref stops updating in Cearta and git-sync opens an issue without
the hook details. Remove any credentials from the incoming commits and
retry the sync. Use the same recovery options for updates that hit a limit.

### Custom secret patterns

Site administrators can add named Go regular expressions in `app.ini`:

```ini
[repository.secret_scanning.patterns]
internal_token = \bcompany_[A-Za-z0-9]{32}\b
```

Restart after editing the configuration. Invalid regexes and patterns that match
empty text prevent startup, even when push protection is off. Go regexes run in
linear time and do not support backreferences or lookaround. Keep the list small
and test patterns against representative credentials before enabling them.

Custom patterns supplement the built-in vendor list. They scan added lines only,
with the same size limits and placeholder exclusions. Matches use the same
redaction and bypass policy as built-in matches, including admin notices.
Matches of eight characters or fewer are fully hidden.

## Agent tokens and push receipts

New personal access tokens start with `brpat_` followed by 40 hexadecimal
characters. Existing hex tokens still authenticate. Runner registration tokens
are unchanged. Secret push protection recognises the new format, including live
tokens issued by this server.

When creating a token in account settings or through the API, optionally supply
an agent name, an HTTP or HTTPS task URL and a sponsor. API clients send
`agent_identity` with `agent`, `task_url` and `sponsor`. For personal tokens, the
sponsor is the token owner. Every new token of a bot account must name its agent and an
active person as its sponsor. The token list marks older ones without a responsible person.
On the command line, use `--agent` and `--responsible` with `gitea admin user generate-access-token`.
Token permissions and repository restrictions still apply.
Agent tokens cannot create access tokens, SSH keys, GPG keys, deploy keys, deploy tokens or OAuth
applications, or act as another user with `sudo`.
No token can create a token that expires later than itself. A token created
without an expiry by an expiring token expires at the same time.

The server records that identity when the token creates an issue, pull request,
comment or review. The web page shows a small attribution marker and API responses
include `agent_identity`. Revoking or regenerating the token does not erase earlier
attribution. Actions made with a password, SSH key or ordinary token have no agent
marker. Commit trailers do not supply this evidence.

Accepted Git pushes made with an agent token record the ref, old and new object
IDs, token ID, agent and task. The commit page and commit lists mark every commit the push
brought with its agent, model, harness and responsible person. The first agent push of a commit
counts. Pushes over SSH carry no token, so they have no marker. Ordinary repository receipts are stored separately from the
Cearta audit chain. Restricted workspace pushes include identity with their
existing receive outcome evidence. A rejected or unconfirmed restricted push is
not evidence that Git accepted the refs.

### Propose-only tokens

Choose **Propose changes only** when you create a token for an agent that should never land
its own work. The token covers one repository, needs an end date and an agent, and can only:

- read the repository
- open and update pull requests by pushing to `refs/for/<branch>/<topic>`
- edit the pull requests it opened, and comment

Everything else returns `403 Forbidden`, including merging, auto-merge, the merge queue, settings,
secrets and starting workflows. The same limits apply through MCP. API clients send the scope
`propose-only`.

## When someone leaves

Open **Site administration > User accounts**, choose the person, then **Leaving**. The page
counts what the account still has. **End all access** stops sign-in and ends sessions, access
tokens, SSH keys, passkeys, applications, private area grants including future ones, scheduled and
queued merges, environment tokens, shared repositories and organisation membership. It keeps the
account, its repositories and its history.

If something can't be ended, the page says what, and you can press the button again. The last owner
of an organisation stays until someone else owns it. The page also lists what is left for you to do,
such as changing secrets the person has read. Tokens of agents they were responsible for stop until
you name someone else. **Hand over the repositories** on the same page gives their repositories to
another person or organisation, see [handing over repositories](handover.md).

## Who can see a repository, and why

Repository administrators can open **Settings > Collaborators** and choose **Why?** next to a
person, or **Who can see this, and why** for any username. The page shows what the person can do and
what gives it to them, such as a team or a public repository.

## Audit log

The site audit log also records sign-ins, failed passwords (at most one entry per account and
minute), public access changes, environment changes and approvals, agent connections and runs,
merge queue and auto-merge changes, and leaving. Entries name environment values but never contain
them. If the database refuses an entry, the server log says so and the action still happens.

## PR factory labels

Import the **Cearta** label template into each repository. The scoped
`pr/in-progress`, `pr/needs-review` and `pr/ready` labels are exclusive. Applying
one replaces the other labels in the `pr/` scope. The `land` label is independent.

An agent marks work `pr/in-progress` while changing code or fixing checks, then
`pr/needs-review` when it needs a person's decision. After review, mark it
`pr/ready`. A maintainer adds `land` when they intend to merge and enables
**merge when checks succeed** on the PR. Labels describe intent. They do not
schedule a merge or bypass checks, reviews, permissions or branch protection.

If new changes need review, move back to `pr/needs-review`, remove `land` and
cancel the scheduled merge. Agents should read readiness again after a new head
commit and before asking to land. When using MCP `set_labels`, preserve unrelated
label names because it replaces the full label set.

## Restricted reviews

Open **Restricted reviews** from the Cearta access page. A current clone
grant lets you read reviews in that workspace. To let someone start a review,
add revisions or submit a verdict, select **Can review** when saving their
access in **Settings → Restricted workspaces**. Review access works with read-only clone
access. Remove clone access to block the person's next review-page request.

Start a review by naming an existing `branchroom/*` branch. Cearta compares
the pinned revision to the workspace's public base. After another push, use
**Add latest revision** to review the new commit. The previous diff and
responses stay on the earlier revision. Purging the workspace deletes those
reviews and retains the scope's audit chain.

Review comments and verdicts are visible inside the workspace only. The public
pull request list, search, inbox and notifications do not include them.

## Publish a restricted revision

1. In **Settings → Restricted workspaces**, give the release approver and publisher clone
   access and select **Can publish** for each user. Both also need ordinary
   repository code write access. For a protected target, the publisher needs
   push rights on that branch, including any push allowlist entry the branch
   requires. Archived repositories and pull mirrors cannot publish.
2. Open the latest restricted review revision, name the existing public target
   branch, and select **Preview publication**. If the public target has changes
   the restricted branch lacks, merge it into the restricted branch and add
   the new revision. Publication rejects binary changes, changed files with
   Git LFS pointers, added or updated submodule commits, and diffs that exceed
   the preview limit. Existing LFS files and submodules can stay as they are.
3. Read the proposed public diff and approve it. You can approve your own
   publication. The review status counts verdicts from people who can still
   review the workspace. Publication does not require an approving verdict.
4. Select **Publish changes**. Branch protections and secret push protection
   apply. The branch gets one commit with the approved tree. Restricted commits,
   review comments and verdicts stay private. Approved bytes can become
   readable as soon as the public pre-receive checks admit the push, even if a
   later step fails to move the branch.

A change to either branch head or the loss or expiry of the approving grant
requires a new preview and approval. If publishing was interrupted after the
commit landed, use **Record publication** to finish without pushing again.
Cearta credits the publisher only if the approval is still valid. A
rejected push shows the public hook's reason. Purging the workspace deletes
its publication records and retains the audit chain.

## Path reviewer rules

Repository administrators can require approvals for selected paths on a protected
branch. Create the branch protection first, then use
`PUT /api/v1/repos/{owner}/{repo}/branch_protections/path_reviewers/{name}`:

```json
{"rules":[{"pattern":"src/**","team":"security","required_approvals":2}]}
```

Use the protected branch rule's name, including any wildcard. Patterns use the
same path globs as protected files, with `/` separating directories. All matching
rules apply. The named team must belong to the repository's organisation and have
code write access. Membership is checked again when merging.

To require the applicable CODEOWNERS owners instead, replace `team` with
`"code_owners":true`. The target branch's CODEOWNERS file determines eligible
reviewers. Each applicable ownership rule needs the specified number of distinct
approvals. Missing owners, invalid ownership rules or a matching timeout block
merging. The PR author cannot count towards either kind of rule.

Only each reviewer's latest non-dismissed approval counts. Stale approvals follow
the branch's [stale-review policy](#stale-approvals). These rules apply to
ordinary, automatic and queued merges and appear as `path_reviews_missing` in
readiness. Existing administrator and bypass permissions still apply.

`GET` on the same endpoint lists the rules. `PUT` replaces the complete list and
`{"rules":[]}` clears it. Invalid replacements leave the existing rules intact.
Rules live in `branchroom_path_reviewer`, created by Cearta migration 13.

### Stale approvals

With "Dismiss stale approvals" or "Ignore stale approvals" enabled on the branch
rule, an approval only counts for the content the reviewer saw. This covers the
required approval count, path reviewers and code owners. The content is compared
again when merging, so a push that is still being processed cannot use an earlier
approval. Until it is processed, readiness reports `checking` and merging is
refused.

- An approval of the new commit counts, even if the reviewer gives it before the
  push has been processed. There is no need to approve again.
- A rebase, reworded commit or update from the target branch keeps the approval
  if the pull request's own changes stay the same.
- Changing the target branch keeps the approval if the head commit is still the
  approved one. If the head was rewritten after the approval, the changes are
  compared against the new target and may need another review.
- An approval stops counting if its commit can no longer be read, for example
  after a force push and repository cleanup. Ask for a new review.

With both options disabled, approvals carry over to later commits.

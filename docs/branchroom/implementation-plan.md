# Cearta implementation plan

- Status: November 2026 review implemented from `fb30e24774`, see `review-2026-11.md`. M0–M1 foundations, M4a–M4h.2a isolated-workspace storage, source policy, restricted Git HTTP read/write, clone handoff/locator rotation, and sealed source-write receive sessions. The M2a–M2c development-only environment plumbing was removed. V1 restricted workspaces not complete
- Working name: Cearta
- Fork status: maintained on this fork only; no Cearta upstream submission or architecture discussion is planned; a read-only Gitea remote is maintenance reference only
- Baseline inspected: `main` at `35786a6ca11c3b9bc5ea852e4aeab42a37fb6d1b` on 19 August 2026
- Last updated: 8 September 2026

This is the versioned implementation plan for this fork. A separately maintained
HTML copy is not built or published by this repository. Until a milestone lands, the
document describes intended behaviour, not a feature that is available.

## This fork today

Cearta starts as a clean Gitea fork, not as a partially implemented security
product. The inspected baseline has normal Gitea repository hosting, pull requests,
Actions, Git HTTP and SSH, repository-scoped permissions, and a single configured
repository root.

M0a adds a disabled-by-default `[branchroom]` configuration section, an explicitly
provisioned restricted repository root, overlap and symlink-alias validation, and a
low-level facade for an absolute repository location below that root. M0b.1 adds a
test-only public-base import. It uses a bare mirror clone with local optimization and
hard links disabled, removes its public remote, and proves that object directories
and files are not shared. It also proves that a new restricted commit, tree, and blob
are absent from the public store. M0b.2 verifies that ordinary public Git endpoints
do not accidentally select an unregistered restricted store: smart ref advertisement,
known-SHA fetch, dumb object access, remote archive, and ordinary SSH storage-path
resolution all stay in the public repository.

M1 adds ordered migration 352 and persisted scope, grant, decision, and hash-linked
audit-event records. A single server-internal evaluator composes an ordinary Gitea
code-read ceiling with an explicit Cearta discovery grant. It has no allow cache:
the next evaluation rereads the database, so a committed grant revocation applies to
the next protected request. The first protected operation, `GetScopeMetadata`, returns
only safe metadata and turns a denial or unknown scope into the same not-found result.
The evaluator has focused coverage for direct users, organization teams, and deploy
keys. Actions-task grants now record the real Gitea workflow filename, source
repository, source commit, ref, runner, task, and expiry facts, but no Actions, API,
or Git handler consumes them until it can derive those facts server-side from the
authenticated task.

The first owner-facing page is `/OWNER/REPOSITORY/settings/branchroom`. It is hidden
and returns 404 for every method while the feature is disabled. When enabled, only an
actual repository owner or an organization team with repository-admin access can
create a repository scope. Site administrators remain trusted operators because upstream
administrator tools can change user identities and membership.
Creating a scope writes the creator's explicit discovery grant and a safe audit event.
The page can also create and revoke a direct, active individual user's `discover`
grant for an active scope. Once M4d has verified a ready isolated workspace, it can
also grant that user source-read access; this is policy preparation,
not source exposure. The current settings page also supports team discovery and
source-read grants, direct source-write grants and grant time windows. Bots, deploy keys
and Actions tasks have no grant controls. Retired scopes are hidden from a new
repository owner after transfer. The page can provision an isolated workspace and manage
its retry, retirement and purge.

M4a adds ordered migration 353 and a persisted `branchroom_workspace` mapping. Its
logical workspace and physical-store identities are separate opaque UUIDs; the record
holds a scope, repository ID, pinned public-base commit, object format, state, and
safe failure code, never a filesystem path, remote URL, or LFS location. An
owner-authorized server-internal creator reserves a `provisioning` row, copies the
public store using the M0 import primitive, verifies the exact commit and object
format in the isolated store, then marks it `ready` and appends an audit event. A
failed import remains non-ready (and is marked `failed` when its safe failure record
commits), so it never becomes routable. M4a itself added no HTTP, SSH, LFS, API, or
clone URL that resolved a mapping to its isolated store.

M4b makes isolated storage manageable without exposing it. The owner-only settings
page can provision one active repository scope from the current default-branch commit
and show the safe workspace state plus its pinned public-base SHA. The handler never
accepts a store identifier or filesystem path, and the rendered page never contains a
store ID, workspace UUID, physical path, or clone URL. It cannot provision an
environment scope, retired scope, or scope in another repository. A `ready` mapping
has only the narrow Git HTTP read and write routes after a direct-user authorisation
decision. It still has no SSH, LFS, API, CLI or Actions route.

M4c adds a package-internal source-read resolver for a ready repository workspace.
It accepts only a repository ID, opaque workspace key, and direct user ID; it reloads
the user and their ordinary code-read permission, serializes with transfer and
deletion, rechecks the repository scope and workspace lifecycle under row locks, and
requires explicit `read_source` access. The accepted policy surfaces are `system` and
the dedicated M4e Git HTTP adapter. The Git HTTP adapter can match an eligible team
grant; deploy-key and Actions-task source grants do not match. It returns a restricted
repository facade only after the allow audit commits, and every denial returns the same
no-such-workspace result. M4d adds the narrowly scoped owner route to manage
source-read access for a ready workspace; it does not render a clone URL. The resolver is a
non-cacheable internal seam, not a general source-access feature.

M2a–M2c built a sealed development-only encrypted-environment store, an
environment-reference resolver and a disconnected public-content preflight scanner.
Nothing outside their own tests called them, so they were removed in November 2026.
Migration 354 and its two tables stay because migrations cannot be removed, and
repository deletion clears any rows left in them. [Deployment environments](environments.md)
use the site key to encrypt values and keep revisions, approvals, branch rules,
read records and environment tokens. The
separate key management and one-use leases of the M2 design remain future work.

Repository transfer retires every affected scope, revokes its active grants, and
retires its workspace mappings in the same transaction. Repository deletion fails
closed while any workspace store is unpurged, so restricted data is never silently
orphaned or erased. Once the stores are purged, deletion retires the scopes and keeps
scopes, grants, decisions and the hash-linked audit chain, ending the chain with a
`repository_deleted` event. Audit history therefore outlives the repository. There is
no retention period yet. `gitea doctor check --run branchroom` verifies every chain.

M4e, M4f, and M4g provide a narrow restricted Git HTTP read boundary: an authorized
direct user can retrieve a clone locator from a stable signed-in page, then Git
independently reauthorizes the actual protocol requests. A repository owner can hard
cut over the locator for a ready workspace without revealing either key in settings.
M4h.2a adds the matching restricted HTTPS source-write boundary. A ready-workspace
owner can create and revoke audited direct-user `write_source` grants. A push also
requires active source-read access and ordinary Gitea code-read and
code-write permission. The server issues a one-use, hash-only receive session and
passes its short-lived bearer only to the receive-pack child. It verifies the
server-owned hook, trusted quarantine objects, and fast-forward updates before Git
accepts a ref. The transport accepts only `refs/heads/branchroom/*`, rejects tags,
deletes, and non-fast-forward updates, limits each request to 1 MiB and 45 seconds,
and has no SSH or LFS equivalent. Revocation blocks a new receive session. A session
already claimed by the server may finish.
There is still no SSH, LFS, public Cearta API, production KMS,
environment-reference integration, materialization CLI, Actions integration, cache
isolation, or backup enforcement. This is not an end-to-end collaboration boundary.

The codebase is Go with a JavaScript and TypeScript frontend. It uses
`modelmigration/` for persisted-schema changes, `models/` for data and permission
logic, `services/` for server behaviour, `routers/` for HTTP and SSH-adjacent
handlers, and `modules/setting/` for configuration. Build and test guidance lives
in `docs/development.md` and `docs/testing.md`.

This fork is maintained on this fork only. A read-only reference to upstream Gitea
may help with maintenance releases; no Cearta upstream submission or
architecture discussion is planned, and a read-only Gitea remote is maintenance
reference only.

## The decision

Do not change Git itself in v1.

Cearta keeps ordinary Git repositories ordinary. It adds real access boundaries around work that must stay private:

- Public code and normal private repositories stay close to upstream Gitea.
- Restricted source work lives in separate bare Git repositories with separate object stores.
- A repository may hold safe references to environment files. The plaintext stays in an encrypted environment store outside Git.
- CI jobs and agents get short-lived access that names exactly what they can read or materialize.
- Making an embargoed patch public is a separate release action, not a normal merge.

The product can look like one project to a team. It must not use one shared Git object store for public and restricted source.

## What we are building

Cearta is a Git host for teams that need ordinary collaboration most of the time and hard boundaries some of the time.

It should support:

- a public repository with normal Git HTTP, SSH, pull requests, issues, and Actions
- restricted branches and pull requests for security fixes or internal work
- versioned environment files that authorized people and jobs can materialize
- scoped CI logs, artifacts, caches, notifications, search results, API responses, and webhooks
- task-scoped access for agents
- a deliberate release path from restricted work to public code

The first useful story is simple:

1. A maintainer creates a restricted security branch from public main.
2. The security group reviews it and runs private CI.
3. A release manager checks what will become public.
4. Cearta publishes only the approved patch, notes, and advisory.

### A restricted branch is a workspace, not a ref

"Restricted branch" is user-facing shorthand. In v1 it must be a restricted
workspace backed by a separate bare repository, with its own object store and a
mapping to its public base. It is not a special ref inside the public repository.

That distinction drives the later implementation choices:

- clone, fetch, and push must resolve the workspace before Gitea gives Git a storage path
- a restricted pull request needs a first-class mapping to the workspace and its scope
- public-base import must copy data into the restricted store without alternates, hard
  links, shared packs, shared indexes, or shared LFS storage
- promotion must create or apply a public patch deliberately. It cannot turn a private
  ref into a public ref

### Current mapping lifecycle

M4a makes the physical-store relationship explicit without making it reachable:

    provisioning -> ready -> retired -> purged
          |                    ^
          +-----> failed ------+

Only the gateway may resolve a `ready` mapping, and then only after it also
proves the owning scope is active and the authenticated request passes the policy
decision. `provisioning`, `failed`, and `retired` mappings have no transport behavior.
The current owner can purge ready, failed or retired stores, including stores whose
scopes were retired by transfer. Purge removes the filesystem store before marking the
mapping `purged`. Repository deletion releases only purged mappings. Provisioning rows
older than one hour can be retried or purged. Imports have a matching one hour hard
timeout.

## The Git constraint

Git commits are content-addressed. A commit points to one tree. That tree contains path names and blob IDs.

If two people receive different versions of the same tree, they do not have the same commit. The tree hash changes, then the commit hash changes, then every later commit built on it changes too.

That means a normal clone cannot safely contain a secret file and then hide it in the web UI. The client already has the blob.

Git namespaces and hidden refs do not solve this. They share the same object database, and Git documents that namespaces are not read access control.

### The v1 answer

For restricted source code, use a different physical bare repository and object store. All people allowed into that restricted workspace see the same real Git history and the same SHAs. People outside it cannot discover, advertise, or fetch its refs or objects.

For private environment values, do not store plaintext as Git blobs. Commit a safe reference instead:

    # tracked in the repository
    # .branchroom/env/production.toml
    environment = "production"
    revision = 42
    destination = ".env"

The encrypted environment store holds revision 42. A policy decision controls whether a person or job can write that revision to a temporary file.

### What this does not solve

An authorized person can copy plaintext after receiving it. A malicious workflow can try to send a secret over the network. Cearta stops new access after a grant is revoked and reduces accidental leaks. It cannot take back copied data.

Arbitrary private directories inside an ordinary public clone also stay out of v1. That needs a different Git view for each reader, which means rewritten history or a hardened custom Git gateway. Start with a restricted branch or an explicit private overlay.

## Threat model and failure behaviour

Cearta protects restricted work from public users, ordinary repository
collaborators, organization members without a grant, API tokens and deploy keys
without a grant, Actions jobs outside the scope, and every secondary read surface
that Gitea exposes.

It does not claim to protect restricted data from a Gitea process administrator who
can alter the running binary, a host administrator who can read process memory or
storage, a database or backup operator with unrestricted access, a key-provider
administrator, or an approved person or runner after plaintext has been delivered.
Those are deployment and operations trust boundaries. They need separate controls
before an internet-facing deployment.

Protected read, write, materialize, and publish operations should fail closed when
the policy evaluator, scope mapping, audit writer, or required storage authorizer
is unavailable. M1 must define bounded decision caching and revocation invalidation.
Revocation stops new requests. It cannot recall source bytes, logs, or environment
values that an authorized client has already received.

## Scope model

A scope is a named private area with a policy. A grant names a subject, an action, the thing it applies to, any conditions, an expiry, and revocation state.

A team name such as "core team" is not a permission by itself. The policy must state what that team can do.

    scope: security-fix-2026-14
    resource: acme/web restricted workspace

    security-team: read_source, push, review, run_restricted_ci
    release-team: approve_publication
    agent: no access by default

    scope: production environment
    owner: edit, read_history, manage_policy
    deploy-production job: materialize revision 42 once, until job ends
    contributor: no access

### Subjects

- People use existing Gitea users and organization teams.
- Workloads use a short-lived identity tied to one repository, workflow, ref, runner, and expiry.
- Agents get a task grant that names exact repositories, scopes, environment names, tools, network rights, and expiry.

### V1 actions

| Action           | Meaning                                                     | Example                                       |
| ---------------- | ----------------------------------------------------------- | --------------------------------------------- |
| Discover         | See a scope in a list, search result, or notification.      | A reviewer can find the restricted PR.        |
| Read source      | Fetch refs and inspect commits, trees, diffs, and files.    | The security team clones its workspace.       |
| Write source     | Push a server-defined private ref in an isolated workspace. | A maintainer updates an embargoed fix.        |
| Write and review | Comment, request changes, approve, or run checks.           | A maintainer reviews an embargoed fix.        |
| Materialize      | Receive one environment revision as a temporary file.       | A deploy job writes revision 42 to .env.      |
| Read history     | Inspect earlier environment revisions and audit entries.    | An environment owner investigates a rollback. |
| Publish          | Move selected restricted work into public history.          | A release manager publishes a security patch. |
| Manage policy    | Create scopes, grants, revocations, and retention rules.    | A project owner adds a reviewer.              |

Cearta starts with deny by default. A scope grant can only narrow ordinary Gitea repository access. It never gives someone broader repository access than Gitea already allows.

### Policy evaluator contract

Handlers should ask one server-internal evaluator instead of reading grants
themselves. Its input must include the authenticated identity, the ordinary Gitea
repository permission, the requested Cearta action, resource and scope IDs,
protocol or UI surface, and relevant conditions such as workflow, ref, runner,
environment revision, and expiry.

The evaluator returns an allow or deny decision with a decision ID, the applicable
scope, the reason safe to disclose, and an expiry. A handler may cache a decision
only until that expiry. Grant revocation must invalidate cached allows before the
next protected request. The evaluator must write an audit event without secret
values. If it cannot record a protected decision, it denies it.

## How it works for people and CI

### Embargoed security fix

1. An owner creates a restricted workspace from a chosen public main SHA.
2. Only approved users, teams, and jobs can find it, clone it, read its PRs, or see its checks.
3. The release role freezes the chosen restricted head.
4. Cearta produces a publication preview.
5. An approved release action applies the chosen patch to public main or a release branch.
6. The product keeps or removes the restricted workspace under its retention policy.

Private PR comments, failed checks, early patches, branch names, and internal discussion stay restricted. Publication does not copy them into public history by default.

### Environment files

The repository records a safe pointer and a desired output path. The environment service holds encrypted revisions.

    $ git clone branchroom:acme/web
    $ cd web
    $ branchroom env materialize staging

The service checks the developer grant before it releases plaintext. A developer may materialize staging while production remains unavailable.

A deployment job gets a one-use lease. It can materialize a named revision only when it is the approved workflow running on the approved ref and runner. The runner deletes the workspace and temporary credentials after the job.

## Architecture

Gitea remains the host for normal repository work. Cearta adds a policy layer and routes every protected operation through it.

    Gitea web and API                 Cearta policy service
    Gitea Git HTTP and SSH       <->  scopes, grants, decisions, leases,
    Gitea Actions scheduler            revocations, audit events

                                      Restricted store manager
                                      isolated bare repositories,
                                      base import, promotion, retention

                                      Environment service
                                      encrypted revisions,
                                      materialization, expiry

Both Git smart HTTP and SSH must ask the same policy code before Git advertises a ref or transfers an object. The web UI is not the security boundary.

### Gitea integration map

The plan builds on the existing permission calculation. It does not replace it.
`GetDoerRepoPermission` already handles ordinary users and task-specific Actions
identities. A Cearta allow must be an additional, narrower decision after the
existing Gitea permission ceiling.

| Concern                | Current seam in this checkout                                                                                             | Required Cearta work                                                                                                                    |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| Repository permissions | `models/perm/access/repo_permission.go`, especially `GetDoerRepoPermission`                                               | Compose a scope decision with existing user, organization-team, deploy-key, Actions-user, repository-unit, and token rules.                 |
| Git over smart HTTP    | `routers/web/repo/githttp.go`, especially `httpBase`                                                                      | Decide and route the workspace before ref advertisement or RPC. Test upload-pack, receive-pack, archive, and anonymous paths.               |
| Git over dumb HTTP     | `routers/web/repo/githttp.go`, `GetLooseObject`, `GetPackFile`, and `GetIdxFile`                                          | Deny object, pack, and index reads outside the scope, including known-SHA attempts.                                                         |
| Git over SSH           | `routers/private/serv.go`, `ServCommand`                                                                                  | Check the scope before returning `RepoStoragePath`. Cover deploy keys and the `refs/for` receive-pack path.                                 |
| Repository location    | `models/repo/repo_location.go`, `modules/setting/repository.go`, and `[repository] ROOT` in `custom/conf/app.example.ini` | Add a separate restricted root and a store mapping. Do not overload the normal repository root. Decide whether v1 permits restricted wikis. |
| LFS                    | `services/lfs/` and `[storage.lfs]`                                                                                       | Give restricted work a separate LFS namespace and verify batch, object, lock, and direct-download paths use the policy decision.            |
| Actions identity       | `models/perm/access/repo_permission.go`, `services/actions/auth.go`, and `services/actions/workflow.go`                   | Bind a lease to one task, repository, workflow, ref, runner, scope, and expiry. Existing task permissions remain the upper bound.           |
| Actions storage        | `modules/setting/actions.go`, `modules/storage/storage.go`, and `models/actions/artifact.go`                              | Route logs, artifacts, and caches to scope-separated storage. Never rely on a public object URL as an authorization check.                  |
| Metadata reads         | `routers/web/`, `routers/api/`, `services/feed/`, `services/webhook/`, search models, and notification models             | Inventory every query and response that can reveal names, counts, IDs, links, payloads, or status. Filter before pagination and indexing.   |
| Schema and API         | `modelmigration/migrations.go`, `docs/development.md`                                                                     | Add migrations in order. New API routes need Swagger comments, generated output, and validation.                                            |

The feature must use a single policy interface in server code. Page handlers,
transport handlers, background jobs, and storage adapters may call it, but none may
reimplement grant matching locally.

### New Cearta services

- Policy evaluator for scopes, grants, conditions, leases, and revocation.
- Restricted store manager for creation, public-base import, promotion, and retention.
- Encrypted environment revision store and a small command-line client.
- Workload identity and one-use environment lease issuer.
- Append-only scope audit stream.
- Scoped search, webhook, artifact, and cache policy.

## Data and key handling

The exact database schema can follow the first spike. These record boundaries need to exist from the start.

| Record                   | Purpose                                                                             | Must never contain                    |
| ------------------------ | ----------------------------------------------------------------------------------- | ------------------------------------- |
| Scope                    | Names a restricted workspace, environment, or later overlay.                        | Secret content                        |
| Grant                    | Names subject, action, resource, conditions, expiry, and revocation.                | A hidden broad admin bypass           |
| Restricted store mapping | Links a logical branch or PR to its isolated bare repository and public base.       | Public-store alternates               |
| Environment revision     | Holds immutable encrypted payload, key reference, revision number, and safe digest. | Plaintext in ordinary Git             |
| Lease                    | Names one job, one resource set, one expiry, and one request ID.                    | A reusable owner token                |
| Audit event              | Records who asked, what the service allowed or denied, when, and why.               | Secret values or raw environment text |

Use envelope encryption: each environment revision gets its own data key, and a
configured key provider encrypts that data key. That discussion is future
environment work, not current V1 behaviour.

KMS is not part of the self-hosted Git-only V1, and there is no environment store or
configuration section. If environment materialization returns to scope, it requires
its own key-management design and security review.

### First schema checkpoint

M1 needs a concrete relational design before routes or UI work. The initial records
should have stable IDs, timestamps, actor IDs, state, and explicit foreign keys.
The exact table names can follow local conventions, but the relationships cannot be
implicit:

| Record                   | Minimum relationship and fields to settle in M1                                                                                 |
| ------------------------ | ------------------------------------------------------------------------------------------------------------------------------- |
| Scope                    | Kind, display name, state, owner, and the logical repository or environment it protects.                                        |
| Grant                    | Scope, subject type and ID, action, conditions, not-before time, expiry, revocation time, and revoker.                          |
| Restricted store mapping | Scope, logical public repository, physical restricted repository identity, public-base SHA, object format, and retention state. |
| Environment revision     | Environment scope, revision, ciphertext reference, wrapped-key reference, safe digest, creator, and lifecycle state.            |
| Lease                    | Task, scope, revision set, workflow, ref, runner, request ID, expiry, and one-use state.                                        |
| Audit event              | Decision ID, actor, action, resource, result, safe reason, timestamp, and a tamper-evidence strategy.                           |

`Repository.IsPrivate` is not the data model for restricted source. It describes
ordinary Gitea privacy and still uses the normal repository store. The first
restricted-workspace migration should link to the logical public repository without
teaching generic repository queries to treat normal private repositories as scoped.

Every persisted model needs an ordered migration in `modelmigration/` and migration
tests. The design also needs a downgrade policy. Once a workspace has restricted
source or encrypted environment revisions, a rollback must not silently move data
into a shared store or discard the ability to read its audit history.

Repository deletion blocks on every unpurged mapping because a restricted bare store
cannot safely be removed inside a database transaction or silently left behind. After
the stores are purged it keeps the retired scopes, grants, decisions and audit chain. A
future legal-retention mode would add a retention schedule for that history.

## CI, runners, and agents

A runner that can read production data is part of the production boundary.

### Avoid an existing naming collision

Gitea already has an Actions feature named "scoped workflows." It controls where
workflow definitions come from. It is not a confidentiality boundary. Cearta
must use a distinct model, route, configuration, and UI name such as "Cearta
scope" or "restricted workspace" so a reviewer cannot mistake one for the other.

| Job type          | Allowed access                                                                  | Default safety rule                                 |
| ----------------- | ------------------------------------------------------------------------------- | --------------------------------------------------- |
| Normal PR job     | Read-only job token. No restricted refs or protected environments.              | Fork work gets no private data and no shared cache. |
| Restricted job    | Named restricted workspace. Logs, artifacts, and status inherit its scope.      | Use an ephemeral isolated worker.                   |
| Production deploy | One selected environment revision after approval. Optional cloud OIDC exchange. | The lease expires with the job.                     |

Rules that fail closed:

- Secret-bearing work runs only on ephemeral isolated workers.
- Restricted jobs cannot use host mode or a mounted Docker socket.
- Artifact upload defaults to off after a secret is materialized.
- Runner diagnostics and debug logs carry the job scope.
- Forked PRs never inherit production environments.
- A job cannot turn a user token into a broader job token.
- Leases name the job, workflow, ref, runner, revision, expiry, and request ID. They cannot be replayed.

Use OIDC for cloud access when possible. A signed short-lived workload identity is safer than placing a long-lived cloud credential in an environment file.

Agents start as ordinary contributors. Give an agent a restricted test job when it needs one. Do not hand it a long-lived secret. Record each agent lease and tool token in the audit trail.

## Publication flow

A normal merge must never quietly make an embargoed patch public.

The publication job:

1. Freezes the private source SHA and public target SHA.
2. Shows changed files, diff summary, resulting public SHA, release notes, advisory state, and approvals.
3. Applies the approved patch to the public target.
4. Publishes the release and advisory at the chosen time.
5. Applies the restricted workspace retention policy.

Only a release role with the publish action can run this job.

## Roadmap

### M0: fork discipline and threat model

Prove storage isolation before a protected feature is exposed. Keep active work on
this fork. A read-only upstream reference is optional maintenance plumbing. Any
future upstream discussion starts with the design and threat model, not a large patch.

M0a establishes the configuration and repository-location primitive. The setting is
off by default. When an operator enables it, they must supply an existing restricted
root that does not overlap the public repository root, even through a symlink. The
primitive does not create a workspace or route Git requests.

M0b.1 proves a safe public-base import in a unit test. It mirrors one public bare
repository into a configured restricted root with `--no-local` and `--no-hardlinks`,
then removes the clone remote. The test checks bare repositories, matching copied
refs, separate object directories, no alternates, no remote, no shared object files,
and a new restricted commit/tree/blob that the public store cannot read. M0b.2 adds
the meaningful route-level regression tests before a logical workspace exists. It
does not test Cearta authorization: there is no workspace URL, mapping, or
policy decision yet.

Work:

- Record the fork baseline and the supported Gitea upgrade procedure.
- Add a disabled-by-default feature flag and configuration validation. Do not change
  normal Gitea behaviour while it is off.
- Write the threat model, trust-boundary diagram, and protected-operation inventory.
- Build a test-only isolated-store spike with one public repository and one
  restricted bare repository. It must use a different bare repository and no alternates,
  shared packs, hard links, shared LFS root, or shared backup job. M0b.1 covers the
  bare Git store, alternates, and hard links. LFS and backup isolation remain open.
- Write hostile protocol tests before product UI: ref advertisement, ref fetch,
  known commit/tree/blob SHA fetch, dumb HTTP object access, LFS batch/object access,
  SSH clone, SSH push, archive download, and direct storage URLs. M0b.2 now covers
  the ordinary public HTTP variants plus the ordinary SSH storage-path assertion.
  LFS, direct storage URLs, and scoped SSH clone/push await a logical workspace.

Verification:

- Run the smallest focused Go tests while adding the spike, then the matching
  integration Git HTTP, SSH, and LFS tests.
- Run `make build` and `make checks` before the milestone closes.

Exit gate: normal Gitea clone, push, pull request, Actions, and upgrade tests still
pass. The team agrees which attackers and administrators are trusted. An actor with
ordinary public-repository access cannot find any restricted object through a
test-only store.

### M1: scopes and audit

Add scope records, grants, revocation, policy decisions, and an append-only audit
trail. Start with people, teams, and workflow identities. Build the admin screen and
API after the server policy API exists.

#### Implemented foundation

- Migration 352 creates `branchroom_scope`, `branchroom_grant`,
  `branchroom_decision`, and `branchroom_audit_event`. The audit stream carries a
  per-scope sequence and SHA-256 chain; decisions and events use safe UUID
  correlation keys.
- `services/branchroom.Evaluator` is the only policy entry point in this slice. It
  executes `discover` only for the exact `scope/<id>` metadata resource. The
  `materialize` action is no longer evaluated. Denied decisions do not return scope
  metadata. Every future action remains fail-closed until a handler defines its
  ordinary Gitea permission ceiling.
- A scope creation transaction checks real repository ownership, persists the scope,
  gives the creator an explicit discovery grant, and appends a `scope_created` audit
  event. Site-administrator status is deliberately ignored by that ownership check.
- The settings page is server rendered. It hides its navigation item and gives a 404
  for direct GET and POST requests when disabled. It does not pretend that a scope
  creates a protected branch or storage location.
- The owner-only settings page can create and revoke direct active-individual
  `discover` grants for active scopes. The service resolves the target only after it
  verifies ownership and scope state; it records only the immutable grant ID in the
  audit event. The current settings page supports team discovery and read grants, direct
  source-read and source-write grants, and grant time windows. Bot, deploy-key and
  Actions-task grants have no controls. Retired scopes remain hidden, but the current
  owner can purge their stores.
- Repository transfer retires scopes, revokes active grants, and appends a safe
  lifecycle event. Repository deletion retires scopes and keeps their grants,
  decisions and audit chain.

The M1 exit gate remains open: current policy coverage is limited to discovery
metadata and a deliberately narrow owner grant-management path. There is no public
Cearta API, and no restricted workspace transport has been wired to the evaluator.
Before any Actions, API, or Git surface uses task grants, it must resolve the actor,
ordinary permission ceiling, and workflow facts from Gitea's authenticated context
rather than accepting caller-supplied values.

Work:

- Add the first models and ordered migrations for scopes, grants, decisions, and
  audit events. Keep encrypted payloads and physical storage paths out of generic
  activity records.
- Define a server-internal evaluator interface and make one low-risk protected
  operation use it end to end.
- Compose decisions with Gitea's existing repository permission calculation instead
  of replacing users, teams, deploy keys, token scopes, or Actions task permissions.
- Define grant conditions, expiry, cache lifetime, revocation invalidation, safe
  denial messages, audit retention, and audit-query permissions.
- Add admin and API design only after the evaluator has integration coverage. API
  work includes Swagger comments, `make generate-swagger`, and
  `make swagger-validate`.

Verification:

- Unit-test the evaluator's allow, deny, expiry, and revocation cases.
- Add migration tests and integration tests for user, team, deploy-key, and Actions
  task composition.

Exit gate: revoking a user blocks newly requested access across every protected entry
point already wired to the evaluator. Every allow and deny can be explained without
showing private content.

### M2: versioned environment files

Build the encrypted environment store, safe Git reference format, explicit
materialize command, protected-path checks, and basic plaintext-secret detection.
Keep Gitea Actions secrets for compatibility, but do not make them the product
model.

#### Removed M2a–M2c development foundation

A sealed development-only store, lease service, reference resolver and preflight scanner
were built and then removed in November 2026 because no surface called them. Migration
354 and its tables remain. The work below starts again from a key-management design.

Work:

- Specify and strictly parse the tracked reference format. Environment name,
  revision, and destination must be validated before a materialization request.
- Only if environment materialization returns to scope, choose a revision-store key
  provider through its own key-management design and security review. Until then no
  provider is selected and none blocks the self-hosted Git-only V1.
- Materialize only through a lease. Reject path traversal, absolute destinations,
  symlink escapes, repeated lease use, expired leases, and unapproved runners.
- Define protected paths, detector patterns, allowed false-positive bypasses, and
  audit rules for push, pull-request creation, import, and publication.
- Keep ciphertext, key references, and safe digests separate from plaintext. Logs,
  errors, artifacts, and audit events must not contain the value.
- If environment materialization returns to scope, its own key-management design and
  security review must cover explicit key rotation/recovery rules, an isolated runner
  root lifecycle, safe completion/reconciliation for failed physical writes, and the
  repository retention collector. That collector must preserve a durable per-scope
  revision high-water mark or tombstone: a numeric tracked revision must never be
  reused for different ciphertext after retention. The development-file seam stays
  refused in production and is not a supported deployment mode.

Verification:

- Test that a public clone contains only the safe reference.
- Test allowed and denied materialization, expiry, revocation, destination handling,
  and redaction.
- Test that reference resolution chooses the requested immutable revision rather than
  the newest one, and fails after scope retirement or transfer without writing an
  audit event, decision, or lease.
- Test protected-path and plaintext-detector rules against CRLF, token-format, path
  alias, oversize, redaction, and false-positive cases before wiring any write path.
- Run focused backend tests and one integration path that creates, materializes, and
  expires a revision.

Exit gate: a public clone contains no plaintext environment content. A core developer
can get only an allowed environment. Audit logs contain no secret values.

### M3: scoped CI and workload identity

Add approval gates, one-job environment leases, ephemeral runners, scope-separated
logs and artifacts, teardown checks, and optional OIDC exchange for deploys.

Work:

- Bind a workload identity to one Actions task, workflow revision, repository, ref,
  runner, scope, and expiry. A workflow cannot widen it.
- Define the runner topology that is supported for secret-bearing jobs. Host-mode
  runners and mounted Docker sockets are out of scope for that topology.
- Route scoped logs, artifacts, caches, coverage, and runner diagnostics through
  the same policy decision and a separate storage namespace.
- Turn artifact upload off after materialization unless an explicit policy permits a
  named safe output.
- Add deterministic teardown checks for workspace files, temporary credentials,
  caches, and runner registration.

Verification:

- Test a trusted deployment job, a forked pull request, a changed workflow, a wrong
  ref, an expired lease, and a stale runner.
- Run focused Actions tests plus an integration path with an ephemeral runner.

Exit gate: a trusted deployment job gets one chosen revision. A fork job, changed
workflow, or wrong ref cannot. Teardown confirms no secret-bearing workspace or
cache remains.

### M4: restricted branches and pull requests

Build the isolated repository root, public-base import, Git HTTP and SSH scope
gateway, restricted-workspace and pull-request models, scoped search,
notifications, webhooks, checks, and artifacts. Start with a closed beta for
security fixes.

#### Implemented M4a: non-routable workspace mapping

- Migration 353 adds the one-workspace-per-scope mapping with separate opaque logical
  and store UUIDs, a full public-base commit ID, object format, lifecycle state, and
  no filesystem path.
- `CreateRepositoryWorkspace` is server-internal and owner-authorized. It validates
  the exact public commit, reserves `provisioning`, imports with no local optimization
  or hard links, removes the public remote, re-verifies the isolated copy, and commits
  `ready` with a safe audit event.
- Tests prove the resulting restricted commit is absent from the public store, failed
  imports stay non-routable, a transfer retires the mapping, and repository deletion
  refuses to orphan a mapping.
- This slice intentionally adds no route, clone URL, setting-page control, API,
  permission grant, or LFS namespace. `ready` means storage verified, not access
  authorized.

#### Implemented M4b: owner-only storage provisioning

- The existing owner-only settings page can provision one active repository scope
  from the current default-branch commit. The server resolves and verifies the full
  commit ID itself; the browser supplies only a scope ID.
- The page shows `ready`, `provisioning`, `failed`, `retired` or `purged` state and the public-base SHA,
  never a physical path, store ID, workspace key, or clone URL. Environment, retired,
  disabled, foreign-repository, duplicate, and non-owner requests fail closed.
- Provisioning is synchronous. Unpurged mappings block repository deletion. Failed and
  abandoned provisioning can be retried, and ready, failed, retired or abandoned stores
  can be purged. M4b itself added no retry, delete, source grant, Git
  route, LFS namespace, or API.

#### Implemented M4c: internal direct-user source authorization

- `authorizeWorkspaceRead` is package-internal and accepts only a repository ID,
  opaque workspace UUID, and direct user ID. It never accepts a scope ID, store ID,
  caller-supplied policy actor, permission ceiling, or protocol surface.
- It locks the repository lifecycle, scope, and workspace in that order, reloads the
  active individual user and ordinary Gitea code-read ceiling, then evaluates an
  explicit `read_source` grant (direct-user, or org-team subject whose team belongs
  to the repo-owner organization) for `workspace/<opaque-key>` on the internal
  system surface. Team grants may also carry `discover`; `write_source` stays
  user-subject only and can succeed only through the sealed receive admission. A non-ready workspace produces an audited safe denial;
  unknown, malformed, disabled-feature, and pre-policy mapping denials stay opaque.
- The returned facade is not a cacheable capability. M4e adds one narrowly bounded
  Git HTTP caller; there is still no generic web, API, SSH, LFS, Actions, or CLI
  caller. A high-volume transport gateway will need a less contentious lifecycle
  serialization mechanism before it calls this once per protected Git operation.
- Focused tests cover discovery-only, not-yet-valid, expired, revoked, direct active
  grants; ordinary-permission denial; malformed and foreign keys; workspace retirement;
  transfer; and ambient-transaction rejection. Source-read grants are currently
  structurally limited to direct users.

#### Implemented M4d: controlled source-read grants

- A repository owner can create or revoke a direct active individual's `read_source`
  grant only after the repository scope has a valid `ready` isolated workspace. The
  browser supplies a scope ID and username only; it never supplies a workspace key,
  store ID, physical path, clone URL, or source object.
- Creation locks the repository lifecycle, scope, and workspace in the same order as
  workspace authorization; revocation serializes with the lifecycle and scope. The
  operations reject disabled, retired, foreign, environment, non-owner, duplicate,
  and non-ready creation targets without creating a grant or an audit event; successful
  changes are audited.
- The settings page displays safe direct-user grant state and explicitly says that a
  source-read grant does not itself reveal a clone URL. M4e makes it one required
  check for a narrow Git HTTP read route; SSH, LFS, API, CLI, Actions, and other public
  source routes still do not call the resolver.

#### Implemented M4e: narrow smart Git HTTP read path

- Migration 355 gives every workspace an independent, cryptographically random,
  lowercase base32 route key. It is a non-correlating locator rather than an
  authorization credential; migration backfill generates fresh random values and
  preserves existing values on retry.
- The only registered restricted route is
  `/_branchroom/{owner}/{repository}/{route-key}.git`. It accepts only GET/HEAD
  `info/refs?service=git-upload-pack` or `git-receive-pack`, plus POST `git-upload-pack`
  or `git-receive-pack`; every other method, query shape, service, object, archive,
  LFS, and wildcard path returns the same generic not-found response before policy
  evaluation.
- A valid operation requires Basic authentication from an active individual, ordinary
  Gitea code-read permission, a ready repository workspace bound to that exact
  repository and route key, and active source-read access from an individual or an
  eligible org team. PATs need
  `read:repository`; public-only PATs, browser sessions, bearer/OAuth credentials,
  Actions identities, bots, deploy keys, and unsupported token scopes fail closed.
  Authorization repeats separately for advertisement and RPC.
- The read gateway runs `git upload-pack --stateless-rpc` against the isolated facade.
  M4h.2a adds a separate `git receive-pack --stateless-rpc` path with its own
  authorization and one-use server-issued admission. Neither path calls normal Git
  HTTP repository resolution, and neither exposes a physical path, store ID, workspace
  UUID, ref, or object through denial responses. Responses are `private, no-store`,
  vary by `Authorization`, and skip the normal `go-get` metadata interceptor.
- Integration coverage proves a granted user clones a restricted-only commit from the
  isolated store while normal public Git HTTP cannot advertise it. It also covers
  anonymous/session/bearer indistinguishability, token scope restrictions, feature
  gates, wrong-repository route-key replay, malformed/unsupported request auditing,
  revocation between advertisement and RPC, and all deliberately absent HTTP surfaces.
- This is an experimental transport proof, not a full workspace: the settings page
  reveals no route key or clone URL, and there is no SSH, LFS, API, Actions, PR,
  search flow. Retry and purge are available through the current settings page.

Both RPCs accept gzip bodies capped at 1 MiB decoded, with 45 seconds to read the
body. Receive-pack shares that 45 second request budget. Upload-pack has a separate
10 minute process timeout. Only password Basic and personal access tokens are accepted.
OAuth2 JWTs in either Basic credential position and Actions tokens are refused.

#### Implemented M4f: authorized clone handoff

- The stable signed-in page `/{owner}/{repository}/-/branchroom` returns source
  handoffs only for an active direct individual with ordinary Gitea code-read
  permission, `discover` through a direct or eligible team grant, and active
  source-read access for a ready repository workspace. It returns the same not-found response to everyone else,
  including an owner or site administrator without those grants.
- The page URL itself has no workspace, scope, route key, store ID, or source object.
  It renders only each authorized scope name and that scope's opaque clone URL.
  It uses `private, no-store`, varies by Cookie and Authorization, disables referrers,
  and opts out of indexing. Ordinary repository pages and settings continue to reveal
  no clone locator.
- Page rendering reads fresh lifecycle, user, permission, scope, grant, and workspace
  state without using the decision evaluator, so refreshes do not append policy
  decisions or audit events. The M4e gateway remains the authority for source access:
  it reevaluates and audits advertisement and RPC separately.
- Integration coverage proves grants are intersected, another user's scope and locator
  do not render, the authorized URL clones the isolated store, and revoking source
  access removes both the handoff and fresh Git access.

#### Implemented M4g: owner-only clone-locator rotation

- The owner-only settings page can rotate the independent opaque route key for an
  active repository scope with a valid `ready` workspace. The request names only the
  scope. It does not accept or display a route key, workspace key, store ID, path, or
  clone URL.
- Rotation is a hard cutover. Once its transaction commits, the old locator has no
  alias, redirect, or grace period, and a fresh request using it returns the same
  non-disclosing result as an unknown locator. A Git protocol phase authorized before
  the commit may finish.
- Rotation changes only the locator. The Git gateway still checks ordinary Gitea
  code-read permission and active source-read access. A refreshed handoff still
  requires `discover` through a direct or eligible team grant and active source-read access as well.
- The safe audit event records that a route key was rotated, but no audit record
  contains the old or new key, a clone URL, a filesystem path, or a store ID.
- Focused model, service, settings, handoff, and Git HTTP checks cover hard cutover,
  stale-key failure, fresh authorized handoff, grant preservation, and rejection of
  retired or non-ready state.

#### Implemented M4h.2a: restricted HTTPS source-write receive path

- Owners of a ready workspace can create and revoke audited direct-user
  `write_source` grants. A push needs ordinary Gitea code-read and code-write
  permission, active source-read access, and that direct `write_source` grant.
  Source-read access may come from a direct grant or an eligible organization team.
- The route independently authorizes receive-pack advertisement and RPC. It accepts
  Basic authentication from an active individual and requires a `write:repository`
  scoped PAT when a PAT is used. Browser sessions, bearer/OAuth credentials, Actions,
  bots, deploy keys, and unsupported token scopes fail closed.
- Migrations 356 and 357 store a one-use receive session and its completion outcome with
  only its UUID key, a SHA-256
  bearer hash, scope, workspace, repository, direct-user binding, expiry, state, and
  terminal outcome. The server issues and claims it after authorization, then passes
  the raw bearer only to the receive-pack child. It never appears in a browser,
  database, log, audit event, or error.
- The pre-receive hook verifies the trusted Git quarantine and the server-owned hook
  tree. It accepts only valid, reachable commits in the workspace object format. A
  push can create or fast-forward only `refs/heads/branchroom/*`. Tags, deletes,
  non-fast-forward updates, malformed objects, and mixed object formats fail.
- The receive RPC has a 1 MiB request limit and a 45 second process limit. It uses a
  separate `git receive-pack --stateless-rpc` child, never normal Git HTTP storage
  lookup or ordinary hook dispatch. SSH and LFS have no write route.
- Claim is the receive authorization boundary. Revoking a grant, changing ordinary
  permission, retiring a workspace, or transferring the repository blocks a new
  receive session. One already claimed session may finish, but disabling Cearta
  rejects it in the hook. Interrupted claimed sessions are reconciled as failed.

#### Remaining V1 receive work

- Keep actual Git-push adversarial integration coverage for revocation between
  advertisement and RPC, replay and concurrency, lifecycle races, hook and
  configuration tampering, limits, and known-SHA public-store isolation.
- Exercise self-hosted recovery, restricted backup/restore, and stale-session
  reconciliation before treating the transport as a broader collaboration workflow.

The self-hosted V1 supports direct-user clone and protected push over the
isolated HTTPS transport, plus scoped review on the web. Out of V1 stay SSH, LFS, normal Git HTTP outside the
restricted route, API and CLI, archives and raw paths, public pull requests, search,
notifications and webhooks, Actions, runners, artifacts and caches, environment
materialization and KMS, promotion and retention, hosted and multitenant operation,
per-role histories, and partial clones.

Work:

- Extend the transport only after separate design and review for SSH and LFS. Do not
  route dumb HTTP, archive, generic repository object lookups, or normal Git HTTP
  receive-pack to a restricted store by accident.
- Decide v1 behaviour for wikis, repository archives, blame, raw-file URLs, badges,
  releases, packages, dependency metadata, imports, exports, mirrors, forks, and
  attachments. Unsupported operations must reject a restricted workspace clearly.
- Restricted reviews use the workspace's public base and a pinned source
  revision. Clone access gates reading, and a direct review grant gates writing.
  Review history stays on Cearta's scoped pages.
- Test direct storage URLs, cache keys, index queries, and backup jobs as
  authorization boundaries, not only web pages.

Verification:

- Extend Git HTTP, SSH, LFS, API, search, notification, webhook, Actions artifact,
  and web UI integration tests with scoped and unscoped actors.
- Run targeted tests during each slice, then the relevant integration suite and
  `GITEA_TEST_E2E_FLAGS='<filepath>' make test-e2e` for UI flows.

Exit gate: an unauthorized actor cannot discover, advertise, fetch, or SHA-fetch a
restricted ref or object through HTTP, SSH, API, search, or a secondary store.

### M5: publication and security release flow

The publication preview belongs to a private review revision. A direct publish
grant, source read access and repository code write access gate preview,
approval and publishing. The approver can publish their own approval.

- The preview freezes the restricted head and public target. The target must
  already be an ancestor of the restricted head. Cearta renders the whole
  proposed diff and refuses oversized diffs and Git LFS pointers.
- Approval pins both heads and the proposed commit SHA. A branch-head change
  or a revoked or expired approving grant requires a new approval.
- Cearta constructs a single unsigned commit in a disposable repository
  from the public target and the approved tree. It pushes as the publisher
  through the normal public hooks with a lease on the target. A retry records
  a candidate already on the branch without pushing again.
- The restricted object store and the private review remain separate. Advisory
  coordination and post-release retention automation are follow-up work.

Verification covers the exact public tree, absence of restricted commits and
omitted blobs, stale inputs, revoked approval, public hook rejection and retry
after the target moved ahead of the publication receipt.

### M6: agent integration and operational beta

Add task-scoped agent grants, agent audit views, GitX-aware job preflight, backup
and recovery drills, upgrade runbooks, observability, an external security review,
and a small hosted beta.

Work:

- Add task grants that name exact repository, scope, environment, tools, network
  rights, and expiry. Agents begin with no restricted access.
- Keep GitX preflight separate from authorization. Record its declared tool
  permissions and the Cearta decision in the audit trail.
- Define scope-separated backup, restore, key recovery, and deletion procedures.
  Restore drills must show that public and restricted stores do not become joined.
- Add redacted metrics, operational alerts, a rebase and upgrade runbook, and an
  incident procedure for suspected disclosure.
- Obtain an independent security review before exposing restricted Git transport to
  untrusted internet users.

Verification:

- Run backup and restore drills for public repositories, restricted repositories,
  environment revisions, policy records, and key material separately.
- Test agent task expiry, tool-scope denial, lease replay, and recovery without a
  wider grant.

Exit gate: restricted agents cannot leave their task scope. Recovery restores each
store without widening access. An independent review closes the major findings.

### M6 delivery plan for Cearta as the primary forge

Proposed 24 December 2026. Start with one writable forge per repository.
People and agents should be able to go from a task to a reviewed, tested
commit even when GitHub is unavailable. GitHub can remain the upstream during
migration or receive a copy after cutover. Leave unrestricted two-way editing
out of the primary path.

**Source boundary.** The checkout at `334b69946e` contains the merge queue,
Actions and [forge import](forge-import.md). The rc.13 patch adds GitHub sync,
task agents, runner setup, the issue table and native CLI work against a
different tree. It does not apply cleanly here. Paths below for those features
refer to the patch. The rehearsal used an rc.14 server and rc.12 CLI. First
locate the matching release revisions, compare the affected functions and
reproduce each failure there. Repeat client failures with a matched CLI.
Do not apply the release patch wholesale or assume a patch omission survived
into rc.14.

#### Evidence and limits

- Nine isolated runs landed 243 changes with one successful PR check per
  head (242 opens and one synchronisation) and 243 successful `merge_group`
  runs matching the landed commits. PR runs record the head but may execute
  a temporary merge. A separate incompatible pair passed individually. The
  queue landed the first and rejected the second.
- On SQLite in memory-backed storage with one account, one repository and
  one three-slot runner, eight short checks took 36.83 s to queue and land
  serially, 16.95 s at depth four and 11.85 s grouped by four. Enqueue p95
  rose from 1.12 s to 9.52 s at depth four without grouping. These small
  samples motivate tracing lock contention.
- With forge and runner capped at 0.65 and 0.35 CPU respectively, depth and
  minimum group eight, the 100-change queue took 432.42 s including admission.
  From resume it took 416.80 s and consumed 266.25 forge and 13.36 runner
  CPU seconds. At least 768 preview refs were rewritten. Observation began
  after 21 landings. Four target updates rewrote 75, 71, 66 and 63 previews.
- With a 15-minute instead of one-minute minimum-group timeout, 96 changes
  drained in 344.84 s after admission, using 219.94 and 12.32 CPU seconds.
  Twelve pushes landed eight each with 528 preview writes. Run order, load
  and divisibility changed too. Neither comparison isolates the timer or
  attributes CPU to previews. Neither tests concurrent identities.
- All 23 MCP tools were exercised. Keep the existing Git and jj submission,
  concurrent push rejection, owner checks, push options, agent audit and
  revocation, gated deployments, restricted review and publication, and
  release-only reads. The rehearsal covered selected paths with synthetic
  jobs. It did not establish tenant isolation, audit integrity, model
  behaviour, SSH, Sapling, encrypted environment handling or production scale.

#### 1. Pin the reviewed change first (P0)

Start in the release tree with `tests/integration/github_fake_test.go` and
`tests/integration/github_sync_test.go`. Map a same-repository child PR at A,
squash its parent, retarget and restack the child to B, then deliver the old
GitHub payload twice. Assert the branch, pull head, API and diff remain at B.
Try direct merge, automatic merge and queue admission with the old review.
All must refuse. This is the first slice, before optimising any worker.

In `services/githubsync/import.go`, both creation and refresh call
`updatePullHead`. The patch writes the remote SHA to a non-mirror pull ref
without an expected old value, then computes the merge base. The fast-forward
policy in `refs.go` does not protect this separate write.

1. Resolve the mapped source repository, branch and base before applying
   metadata. Compare the last reconciled head, current source tip, pull ref
   and incoming SHA. Defer missing objects. For a local branch require the
   incoming head to match the current tip. Preserve fork identity and the
   mirror-owned fetch path. Never match a fork by branch name alone.
2. On divergence preserve both versions, expose a conflict with both SHAs
   and block publication. For an agreed update verify the base and use a
   conditional ref update. Re-read after a race or crash before advancing
   the mapping in `models/repo/github_sync.go`. A repeat must converge or
   remain blocked. Never repair by force.
3. Recheck the source, diff head, expected head and base at merge and in
   `services/mergequeue/service.go` and `services/pull/merge_queue.go`.
   Invalidate obsolete approvals and candidates. Require fresh review where
   policy demands it and checks on the exact new candidate. Test a push
   during import, a changed base, a fork, an absent object and a clean
   fast-forward. Exit when a reconciled B can land once and A cannot.

#### 2. Establish ownership and reconcile GitHub (after 1)

Use the existing modes in `services/githubsync/sync.go` and the settings
preflight in `routers/web/repo/setting/github_sync.go`.

| Operating state | Ref and discussion ownership | CI and landing |
| --- | --- | --- |
| Follow | GitHub owns both. Local issues and PRs are refused | GitHub only |
| Code both ways | Ref exchange, discussions still upstream | Keep GitHub in charge during transition |
| Full sync rehearsal | Both accept edits, reconcile mapped objects only in a fixture | Pick one CI owner and one merge endpoint |
| Cearta primary (proposed) | Cearta owns refs, tasks, reviews and merges. Optional outbound projection | Cearta checks and queue only |

A disconnected native repository is the first primary mode. Add outbound
projection only once it can refuse upstream drift. Full sync exported edits
but a local squash appeared closed and unmerged, and the child retained its
old base. A regular local merge and an upstream squash were recognised.

- In `import.go`, `export.go` and `services/pull/stack_rebase.go`, persist
  source IDs, last agreed base and head, merge method and landed SHA. Compare
  both sides against the last agreement. Retarget children in stack order,
  read back each change and stop on conflicting edits. Distinguish closed,
  provider-confirmed merged and landed elsewhere. Link the actual commit
  when GitHub cannot represent a squash. Never issue a second merge.
- Extend the existing markers and hashes in `text.go`. Allocate mappings
  before rendering references. Translate local issue and PR references in
  descriptions and comments both ways using parsed Markdown. Preserve code,
  URLs and qualified references. Keep unresolved links pointed at their
  source where visible. Test simultaneous allocation of the same number,
  reruns with no echo, partial export and edits on both sides.
- Preflight visibility, workflow write scope, labels, review identity,
  status provider and unsupported fields. Retain private-to-public refusal
  and divergent tag protection. Show imported reviews as unofficial and
  checks with origin and SHA. Never treat a matching name as local approval.
  Report missing labels or map them explicitly. Reject a connection that
  cannot enforce its selected ownership.
- In `routers/api/v1/github_webhook.go` and `services/githubsync/{sync,client}.go`,
  keep signature verification and the per-repository lock. Deduplicate
  deliveries, coalesce object IDs, fetch current state and checkpoint pages.
  Give deltas priority over periodic repair, with a fair turn for each
  repository sharing a provider budget. Skip unchanged review and comment
  pages using validators. The patch stops below a fifth of quota. All 91
  connections in one observation paused together. Respect reset and retry
  headers, stagger resumption and expose last success, lag, next attempt,
  reserve pause and errors separately. Replay duplicates, reordered and
  missed deliveries, secondary limits and a noisy neighbour. No calls
  during enforced backoff and no starved repository after recovery.

#### 3. Wire one trusted check path and recover lost work (after 1, use 2 for connected repositories)

1. Enable Actions, review [workflow compatibility](github-actions-compatibility.md)
   and register an isolated repository runner. Verify heartbeat, labels,
   available slots and a real checkout. Use separate pools for untrusted PRs,
   trusted builds and approved deployments. No deploy credentials in PR jobs.
   Keep the release runner matching in `services/actions/runner_match.go`.
   Distinguish no matching runner, offline, busy and awaiting approval in
   authorised PR and job views.
2. Run the same required job on `pull_request` and `merge_group`. Verify
   both reported contexts before enabling protection and **Require merge
   queue**. `MergeQueueRequiredContexts` maps e.g. `test (pull_request)` to
   `test (merge_group)`. Check out the event SHA. Keep deployment on the
   protected landed ref behind [environment approval](environments.md).
   Reserve push jobs for distinct work. Warn about overlapping trigger
   filters and workflows on both providers. Outbound pushes and PRs ran
   twice in rehearsal. Inbound pushes suppressed local CI. Ignore echoes
   and untrusted imports, require explicit local admission for imported
   work and prove one run per intended event at the chosen provider.
3. Trace `NewPullRequest` in `services/pull/pull.go` through the post-transaction
   notification to `services/actions/notifier.go` and `services/actions/notifier_helper.go`.
   SIGTERM left one of 97 saved PRs without a run until an empty commit.
   The exact loss point is unknown. Persist event intent with the PR and
   reconcile incomplete intents at startup and periodically. Reuse workflow
   filtering, fork approval and permission checks. Deduplicate run creation
   by repository, event occurrence, PR or ref, workflow revision and SHA.
   Record intentional skips separately and preserve explicit reruns.
4. Inject stops before and after commit, notification, run insertion and
   acknowledgement. Replay concurrently. Require one eligible run without
   another push, zero unauthorised runs and no missing check counted green.
   Exercise queue publication interrupted after Git succeeds using existing
   `RestoreInterruptedMerge`. Reconcile against the actual target before retry.

#### 4. Connect people, agents and clients (after 3)

- **Solo.** Start with a native repo, a passing workflow, minimum group one
  and no artificial wait. Offer the queue when protection needs it. Keep
  ordinary reviewed-head PR merge available where policy allows.
- **Team.** Require owners and fresh approvals on protected paths. Test
  unmatched owners and changed heads. Keep restricted work in its separate
  workspace through private review and explicit publication. Verify the
  published tree and new commit, unchanged main, grant revocation and
  release-only access without source or archive access.
- **Agents.** Reuse `services/taskagent/{notifier,run}.go` and
  `routers/api/v1/repo/issue_agent_run.go`. A writer assigns a configured bot
  to an issue. Dispatch a trusted workflow with issue and run IDs only.
  Its job claims the sponsored, expiring repository token once. Read task
  data as untrusted input, push a topic branch, link a PR, wait through
  [MCP](mcp.md) or REST and report the outcome. Task completion grants no
  merge authority. Narrow the existing repository grant to the required
  ref and tools before unattended scale. Share quotas across transports.
  Verify duplicate assignment, retry with a new attempt, cancellation,
  expiry, cross-repository denial, no bot recursion and retained attribution.
- **Client contracts.** In `web_src/js/components/IssueTable.vue` serialise
  numeric edits for `routers/web/repo/issue_table_edit.go`. A number returned
  400 while a string persisted. Extend `tests/e2e/issue-table.test.ts` for
  zero, decimals, clearing, reload and stale 409. In `routers/api/mcp/tasks.go`
  document and validate REST integer priorities alongside existing names
  and numeric strings. Reject invalid values with a field error.
- **CLI.** Check `cli/stack/stack.go` against `routers/api/v1/repo/pull_stack.go`.
  Empty layers refused the last Git PR. Permit a singleton only after
  verifying its identity, reviewed head and target, with normal merge gates.
  Test concurrent pushes, squash, rebase and cleanup only of unchanged,
  landed local branches. In `cli/release.go` create a missing destination
  before temporary files or report an actionable error. Verify archive
  integrity and refusal for an unwritable destination.

#### 5. Reduce queue work before increasing depth (after 3)

Instrument each change separately. Keep [FIFO and exact prefix checks](merge-queue.md)
throughout. Compare [GitHub merge groups](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue)
and [GitLab merge trains](https://docs.gitlab.com/ci/pipelines/merge_trains/)
for event handling and invalidation.

1. **Admission.** In `routers/api/v1/repo/{pull,pull_merge_queue}.go` distinguish
   recalculation from permanent rejection. Replace the transient 405 with
   a documented pending code and retry hint. Preserve expected-head checks
   and return the existing entry for an identical retry without changing
   its position. Reject a different head. Race retries
   with a rule edit and a new head. Only one entry may survive.
2. **Refresh.** Trace the immediate and post-receive paths at
   `services/pull/merge.go:204` and the base scan at `services/pull/pull.go:586`.
   Count distinct generations separately from duplicate notifications.
   Coalesce by repository, base generation, PR and head. Supersede obsolete
   previews, prioritise active reviews and the next queue window, and age
   remaining work into service. Expose stale previews and refresh on demand.
   Preserve head synchronisation, conflict detection and review invalidation.
3. **Locking.** `handleBranch` in `services/mergequeue/mergequeue.go` holds
   the same branch lock as `Enqueue` through `processQueue`. Measure wait
   and hold separately. Reserve an ordered prefix under lock, prepare Git
   objects outside it, then re-lock before exposing refs or starting jobs.
   Validate reservation, order, base, heads, permissions and rule revision
   again at publication. Allow tail appends. Expire abandoned reservations.
   Race two workers, dequeue, retarget, revoke, restart and direct target
   push. Discard invalid suffixes and cancel their jobs via
   `services/actions/cancel.go`. Late results must have no effect.
4. **Batching.** `mergeReadyEntries` times from `CreatedUnix`. Old entries
   flushed groups of 4, 4, 5 and 3 despite a large backlog. Trial a two-second
   window from the first green prefix while more checks are in flight.
   Flush immediately when full, alone or out of possible followers. Bound
   extra delay per ready prefix even after restart. Never reset the deadline
   on arrivals. Compare against fixed grouping with sparse and failing tails.
5. **Depth and fairness.** `buildEntries` uses `MaxEntriesToBuild`.
   [ADR 0002](../adr/0002-simulate-adaptive-merge-queue-depth.md) keeps
   `Estimate.Depth` in simulation. Replay observed durations and failures
   first, then log shadow decisions. Cap speculation by the configured
   limit, compatible free slots and wasted runner minutes. Reduce it after
   invalidations. Keep fixed depth as fallback. Schedule fairly across
   tenants and repositories at `CreateTaskForRunner` in `models/actions/task.go`.
   Keep the pick limiter in `services/actions/task.go`, reserve
   interactive capacity and cap active attempts per sponsor. Preserve FIFO
   within each branch.
6. **Build reuse.** A separate GCC replay compiled 36 instead of 228 objects
   with identical executable hashes, averaging 1.52 versus 5.41 CPU seconds.
   Trial immutable outputs keyed by trust domain, source, dependencies,
   toolchain, platform and flags. Reject untrusted writers and mismatched
   digests. Compare cold and warm outputs. Always run candidate integration
   checks and never copy a green verdict.
7. **Readers.** Two hundred empty queue reads at eight in flight took 3.20 s
   and 0.79 forge CPU seconds. Start with conditional snapshots in
   `routers/api/v1/repo/pull_merge_queue.go` invalidated by queue transitions and
   `services/mergequeue/notify.go`. Share computation per branch and visibility,
   reauthorise each read and mutation, and sequence updates. Add streaming
   only if needed. Test reconnect gaps, revoked readers and slow consumers
   against fresh snapshots. Never cache permission to merge.

#### 6. Prove capacity and rehearse cutover (after 2 to 5)

These are proposed release gates, not measured capacity. Run at least five
interleaved baseline and candidate trials with identical limits, host load
recorded and ref monitoring from before admission. Report p50 and p95 for
PR creation, enqueue, lock wait and hold, dispatch, first green, landing and
preview age. Separate preparation, admission and drain. Count Git processes,
ref writes, SQL time, queue age, throttling, duplicate and missing runs,
cancel latency, invalidated minutes, cache hits, sync lag and quota by pool.
Use bounded metric labels and correlate redacted traces by event and run.

| Fixture | Initial budget |
| --- | --- |
| Same 100 short jobs per stage, capped as above | Median drain at most 360 s, at most 2.3 forge and 0.15 runner CPU seconds per landing during drain, at most 550 preview writes |
| Eight concurrent admissions and sparse arrivals | Enqueue p95 below 2 s, lock hold p95 below 250 ms, no batching wait for one, inactive previews current within 60 s of quiescence |
| 200 authorised observers of one stable branch | Below 0.4 forge CPU seconds per update including delivery, p95 freshness below 2 s |
| Restart and provider outage | Recover eligible intents within 60 s of readiness, no duplicate side effects, local landing independent of upstream availability |

Repeat on persistent PostgreSQL with 1, 10, 50, 100, 200 and 400 distinct
sponsored clients across one hot branch, many branches and multiple tenants.
Run sustained arrivals for 30 minutes per level with mixed reads, writes,
real builds, 0%, 5% and 20% failures, runner loss and cancellation. Measure
arrival versus completion rate, per-tenant p95 and recovery after overload.
At the advertised tier require stable backlog, no starvation, interactive
p95 below twice the unloaded baseline and zero incorrect landings or access
leaks. Bound excess admission with retry hints. Publish only tested capacity.

1. Inventory mirror, external synchroniser, webhook, CI and merge writers
   per ref. An external synchroniser can propagate branches, tags and
   deletions in both directions. Actual overlap needs an operator check.
   Exclude the pilot from competing writers before promotion. Preserve
   backups independently of replication.
2. Rehearse [migration](forge-import.md) in isolation. Compare ref tips,
   LFS hashes, wiki, releases, issue and PR mappings, teams, branch rules
   and the migration report. Keep imported hooks disabled. Recreate required
   integrations deliberately. Test a restore and record the last agreed tips.
3. With owner approval, freeze writes, drain jobs, take a final delta,
   verify parity and switch remotes, CI, hooks and protections together.
   Canary one solo repository, then a team, then bounded agent cohorts.
   Enable optimisations independently after a clean observation period.
4. On drift, duplicate CI, missing checks, isolation failure or sustained
   budget breach, stop expansion. Disable the offending optimisation first.
   For ownership rollback freeze both sides, preserve new commits and
   discussion deltas, reconcile against the checkpoint and verify parity
   before restoring the former writer and CI. Keep conflicts read-only for
   explicit resolution. Never force-push, replay deployments or bypass gates.

**Decisions before rollout.** Choose the pilot and cutover owner, whether
GitHub needs an outbound copy or continued upstream collaboration, who may
approve protected changes and deployments, and the runner spend and latency
target for the first supported agent tier. Default to disconnected primary,
human approval for protected team changes and fixed depth until the trials
justify more.

## Security gates

These are product requirements. If one fails, the related feature remains behind a flag.

- Public users cannot enumerate or fetch a restricted ref, commit, tree, blob, or LFS object by name or known SHA.
- HTTP, SSH, API, web UI, search, feeds, notifications, webhooks, and caching give the same scoped answer.
- A public clone gets neither private environment bytes nor an object ID that commits to their plaintext.
- Restricted pull request logs, coverage, artifacts, and runner diagnostics inherit the pull request scope.
- Secret-bearing teardown removes workspaces, temporary files, credentials, and caches.
- Protected public paths reject plaintext secret content and provide a useful next step.
- Grant revocation blocks new Git access and materialization immediately. Audit history remains intact.
- Publication preview shows the full proposed diff, source and target SHAs, candidate SHA, approval, and publication state.
- Backups and restores preserve scope separation. They never join public and restricted object stores.

### Acceptance-test inventory

The security gates need named tests, not only a checklist. Each new protected route
must be added to this inventory before it is enabled.

| Surface                          | Verified starting point                                                            | Required proof                                                                                                                                                                                     |
| -------------------------------- | ---------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Restricted smart Git HTTP        | `routers/web/repo/branchroom_githttp.go`                                           | Authorized users can upload-pack. Receive-pack needs code-write, source-read, and direct write-source access; only fast-forward `refs/heads/branchroom/*` pass. Other cases are non-disclosing.    |
| Dumb Git HTTP                    | `GetLooseObject`, `GetPackFile`, and `GetIdxFile` in `routers/web/repo/githttp.go` | A known restricted blob, tree, commit, pack, or index cannot be fetched by URL.                                                                                                                    |
| SSH                              | `routers/private/serv.go`                                                          | An unauthorized user or deploy key cannot receive a restricted storage path, clone, fetch by SHA, or push.                                                                                         |
| LFS                              | `services/lfs/`                                                                    | Batch, object, lock, and direct-download paths do not reveal restricted object IDs or bytes.                                                                                                       |
| Web and API                      | `routers/web/` and `routers/api/`                                                  | Lists, counters, pages, raw files, archives, diffs, blame, autocomplete, and pagination hide inaccessible work before response construction.                                                       |
| Search, feeds, and notifications | Search models, `services/feed/`, and notification handlers                         | An inaccessible workspace contributes no name, count, ID, link, payload, or timing clue.                                                                                                           |
| Webhooks                         | `services/webhook/`                                                                | Creation, delivery, replay, payload persistence, retry, and diagnostics inherit the scope.                                                                                                         |
| Restricted review routes         | `routers/web/repo/branchroom_review.go`                                            | A revoked or ungranted reader, impersonated session, or anonymous caller gets the same 404. Creating reviews, adding revisions and submitting responses also require a live direct review grant.   |
| Other restricted review views    | Cearta-owned review, revision and response tables                              | The full review cycle leaves ordinary issue, comment, notification, feed and webhook-task rows unchanged.                                                                                          |
| Publication preview and approval | `TestBranchroomPublication`                                                        | Restricted routes show the proposed diff and live review status. Changes to either head or revocation of the approving grant make the approval stale.                                              |
| Publication isolation and retry  | `TestBranchroomPublication`                                                        | The public branch gets the approved tree without restricted commits or omitted blobs. Duplicates and retries after a ref move do not push again. The public secret scanner can reject the tree.    |
| Actions                          | Actions models, services, and storage                                              | Logs, artifacts, caches, coverage, statuses, runner diagnostics, and job tokens cannot cross the scope.                                                                                            |
| Object storage and backups       | Storage adapters and deployment jobs                                               | A signed or direct object URL, backup, restore, garbage collector, or cache key cannot bypass the policy or combine stores.                                                                        |

## What to take from other platforms

| Platform | Bring over                                                                                      | Do not mistake it for                                                                        |
| -------- | ----------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| Gitea    | MIT Go base, teams, repository UX, Actions, ephemeral runners, normal Git compatibility.        | Repository-wide roles and Actions secrets are not scoped confidential work.                  |
| GitHub   | Environment approvals, OIDC workload identity, CODEOWNERS, private-fork security advisory flow. | Protected branches and environments do not hide source directories in a normal clone.        |
| GitLab   | Short-lived job tokens, environment-scoped file variables, project allowlists.                  | A protected branch is not an isolated confidential object store.                             |
| Forgejo  | Runner scoping and the clear warning that host runners are not a security boundary.             | Exact GitHub Actions behavior should not become a product promise.                           |
| Gerrit   | Separate rights for access, review, approval, and submit.                                       | Private changes are unsafe for embargoed fixes when commits share a repository object store. |
| OneDev   | First-class job configuration and private build inputs.                                         | It is not the starting base. Cearta stays Go and Gitea-based.                            |

## Where GitX fits

GitX stays standalone at first.

GitX helps people inspect and pin developer tools before they run. Cearta controls source, reviews, environment files, and workload access. They solve different problems.

The first integration can be small:

1. A scoped Cearta job runs GitX preflight before it runs a repository tool.
2. The job audit records the pinned source, declared tool permissions, policy decision, and task identity.

GitX is not the secret boundary. Its current permission declarations warn people, but they do not sandbox code. Cearta still needs isolated runners and narrow leases.

## Not in v1

- Per-role rewritten Git history.
- Arbitrary private source folders in an ordinary clone.
- A full secret-manager replacement.
- Custom partial-clone access control.

Research later:

- A private source overlay for code that can stay outside the public tree.
- A hardened partial-clone gateway. Git partial clone was made for performance, and it can still leak metadata.

## Operational work

Restricted stores must not overlap public repositories, local storage, CustomPath or
StaticRootPath. Local imports cannot read from the restricted root. `gitea dump`
excludes restricted stores, which need a separate backup. MSSQL is unsupported when
Cearta is enabled.

Server-side hooks and runners on the same host can read restricted stores as the service
account. Moving the executable, configuration or restricted root requires regenerating
the installed receive hooks.

- Track Gitea releases closely in this fork. Keep the fork delta small, package the
  changes cleanly, and test every rebase before shipping. A read-only upstream remote
  is a maintenance choice only. Cearta changes stay in this fork.
- Start self-hosted or single-tenant. Do not add hosted multi-tenant work until storage, tenancy, keys, audit retention, and abuse controls each have an owner.
- Test backups and recovery for public repositories, restricted repositories, encrypted environment revisions, policy data, and key recovery separately.
- Threat model every new scoped service. Pay for an external review before an internet-facing beta exposes restricted Git transport.
- Say exactly what a scope protects and what it does not. Do not blur code-owner review rules, branch protection, encryption, and confidentiality.
- Define incident handling before beta: revoke grants and leases, isolate the runner,
  preserve non-secret evidence, assess secondary stores, notify the affected owner,
  and decide whether the restricted workspace needs retirement.

The first demo worth showing is one security fix end to end. Create a restricted branch from a public repository. Review it privately. Run a scoped CI job. Approve a release. Publish the patch and advisory. Prove that a public contributor cannot see the pre-release work.

## Decisions before implementation

These choices do not change the v1 design. They set the first deployment shape.

| Decision                   | Recommended first choice                                                                                                        |
| -------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| Deployment                 | Self-hosted or single-tenant.                                                                                                   |
| Identity                   | Native Gitea users and organization teams. Add SSO and SCIM after scope rules settle.                                           |
| Key provider               | Deferred: no provider for self-hosted Git-only V1; decide only if environment materialization returns to scope.                 |
| Naming                     | Keep Cearta as a working name. Keep code and protocol names easy to rename later.                                           |
| Restricted source identity | A user-facing restricted workspace backed by a new physical bare repository. It is never a hidden ref in the public repository. |
| Public-base import         | Copy into the restricted store without Git alternates, hard links, shared packs, shared indexes, or shared LFS storage.         |
| Promotion                  | Freeze both SHAs and apply one server-controlled patch or cherry-pick to the public target. Do not promote a ref.               |
| Scope cache and revocation | Short-lived allow decisions with explicit invalidation. A revoked grant blocks the next protected request.                      |
| Audit integrity            | Write an append-only event with tamper evidence. Define who can read it and what happens when the writer is unavailable.        |
| Secret-bearing runner      | An ephemeral isolated runtime with no host mode or mounted Docker socket. Define the supported implementation before M3.        |

## Source material

- [Git object model](https://git-scm.com/book/en/v2/Git-Internals-Git-Objects.html)
- [Git namespace security guidance](https://git-scm.com/docs/gitnamespaces)
- [Git content filters](https://git-scm.com/docs/gitattributes)
- [Gitea source and MIT license](https://github.com/go-gitea/gitea)
- [Gitea repository permission code](https://github.com/go-gitea/gitea/blob/main/models/perm/access/repo_permission.go)
- [Gitea Git HTTP handler](https://github.com/go-gitea/gitea/blob/main/routers/web/repo/githttp.go)
- [Gitea SSH serve path](https://github.com/go-gitea/gitea/blob/main/routers/private/serv.go)
- [Gitea Actions job-token permissions](https://docs.gitea.com/usage/actions/token-permissions/)
- [Gitea runner security guidance](https://docs.gitea.com/usage/actions/act-runner/)
- [Gitea Actions secrets](https://docs.gitea.com/usage/actions/secrets/)
- [GitHub temporary private fork flow](https://docs.github.com/en/code-security/tutorials/fix-reported-vulnerabilities/collaborate-in-a-fork)
- [GitHub environments](https://docs.github.com/en/actions/reference/workflows-and-actions/deployments-and-environments)
- [GitHub Actions OIDC](https://docs.github.com/en/actions/how-tos/secure-your-work/security-harden-deployments/oidc-in-aws)
- [GitLab CI job tokens](https://docs.gitlab.com/ci/jobs/ci_job_token/)
- [Forgejo runner security](https://forgejo.org/docs/latest/admin/actions/security/)
- [Gerrit private-change pitfalls](https://gerrit-review.googlesource.com/Documentation/intro-user.html)
- [SOPS key management](https://getsops.io/docs/usage/key-management/)

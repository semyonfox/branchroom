# Security

This page says what Cearta protects on its [supported deployment](operations.md#supported-deployment)
and what it leaves to you. It comes from an internal review in December 2026 by the
people who build Cearta. That review is not an independent audit and does not replace
one, or the experience of real users. Get an outside review before you expose a server
to the internet or to people you do not trust.

## Who is trusted

Site administrators, host administrators, database operators, the service account and
the runners you register are trusted. Cearta does not protect anything from them.

Everyone else is not trusted with more than their role allows. The review tested each of
these against every Cearta page and API it adds:

- signed-out visitors and signed-in users with no access
- members with narrow access, such as a team limited to **Releases**
- readers, writers and repository owners
- people removed from a repository or team
- agent tokens, repository-limited tokens and environment tokens

## What is protected

- **Repository content.** Issues, pull requests, stacks, readiness, diffs, Markdown views
  and `llms.txt` follow the same checks as the pages they describe. People without access
  get `404`.
- **Narrow team access.** A member limited to **Releases** can list releases and download
  their files, and sees no code, issues or pull requests. Issue and pull request search
  only returns results from repositories where you can read that part.
- **Agent tokens.** An agent token cannot read or change environment values, change environment
  rules or tokens, approve a deployment, create access tokens, keys or OAuth applications,
  or act as another user. A [propose-only token](operations.md#propose-only-tokens) can only
  suggest changes.
  MCP tools run through the same checks as the token that calls them.
- **Token lifetime.** A token cannot create another token that lasts longer than itself.
  A token it creates without an expiry expires with it.
- **Repository-limited tokens.** See [repository-limited tokens](operations.md#repository-limited-tokens).
- **Private-only mode.** With `PRIVATE_ONLY = true`, new repositories stay private
  whether they are created, generated from a template, forked, pushed to create or
  changed through settings or the API. The server refuses to start while a public
  repository exists.
- **Environment values.** A token needs `write:repository` to read them. Values are encrypted with a key derived from the site key and
  bound to their repository, environment, revision and name. See
  [environments](environments.md).
- **Restricted workspaces.** Their Git objects live in a separate store that ordinary Git
  requests never read. See [Git object isolation](operations.md#git-object-isolation).

## What is not protected

- Anything a trusted person above can reach, including the database and the site key.
  Together they decrypt every environment value.
- Copies people already have. Removing someone does not recall their clones or downloads.
- Environment tokens outlive the person who made them unless you use the
  [leaving page](operations.md#when-someone-leaves).
- Packages follow their owner's visibility, not private-only mode.
- Jobs on your runners receive plaintext values and can send them anywhere.
- Denial of service. API limits apply per token, not per person or address.

## Deployment checklist

1. Run the [supported deployment](operations.md#supported-deployment) on a private
   network, behind TLS.
2. Set `PRIVATE_ONLY = true` under `[repository]` and `REQUIRE_SIGNIN_VIEW = true` under
   `[service]`. Turn off open registration.
3. Set a site-specific `SECRET_KEY` or `SECRET_KEY_URI`. Back it up away from the
   database backup. Without it, environment values cannot be read.
4. Give agents their own tokens with an agent identity, limited to the repositories they
   work on. Never give an agent a token with administrator or account scopes.
5. Cap lifetimes with `MAX_TOKEN_DURATION` under `[security]` and `MAX_GRANT_DURATION`
   under `[branchroom]`.
6. When someone leaves, use the [leaving page](operations.md#when-someone-leaves) and
   rotate any value they could read.
7. Protect branches that can deploy and review workflow changes before you approve them.
8. Back up and rehearse a restore as in [backup](operations.md#backup), including the
   restricted root and `app.ini`. `gitea dump` puts `app.ini` and its keys in the same
   archive as the database, so encrypt the archive before it leaves the host.

# Company sign-in

People can sign in with the accounts your company already has. When someone leaves or changes team there, their
access here follows at the next sync, also when they never sign in again.

## Set it up

1. Register Cearta at the provider as a web application (OpenID Connect, confidential client). The redirect address
   is `https://git.example.com/user/oauth2/NAME/callback`, where `NAME` is the name you give the source in step 2.
2. Open **Site administration > Identity & Access > Authentication Sources**, add an **OAuth2** source with provider
   **OpenID Connect**, and fill in the client ID, the secret and the discovery address.
3. Add the scopes below and turn on **Enable user synchronization**.
4. Sign in once with a company account, then open **Health and limits**. The **Company sign-in** row says when accounts
   cannot be checked.

| Provider | Discovery address | Scopes |
|:---------|:------------------|:-------|
| Keycloak | `https://HOST/realms/REALM/.well-known/openid-configuration` | `email profile offline_access` |
| authentik | `https://HOST/application/o/SLUG/.well-known/openid-configuration` | `email profile offline_access` |
| Entra ID | `https://login.microsoftonline.com/TENANT/v2.0/.well-known/openid-configuration` | `email profile offline_access` |

`offline_access` gives Cearta a refresh token. Without one there is nothing to ask the provider with, so a removal is
only noticed at the next sign-in.

## Groups

Name the claim that lists a person's groups, then map groups to teams, to administrators, or require a group to get in
at all. The provider has to put that claim in the ID token or the user info, for refreshed sessions too. Test this by
removing yourself from a harmless group and running **Synchronize external user data** under
**Monitoring > Cron Tasks**.

## What a sync does

The sync runs once a day unless you change `[cron.sync_external_users] SCHEDULE`. For every company account it asks the
provider for a new session.

| Answer from the provider | Result here |
|:-------------------------|:------------|
| The session is refused | The account is deactivated. This includes local accounts that were linked to the provider. |
| The required claim is missing | The account is deactivated |
| Groups changed | Teams, administrator and restricted status follow |
| No answer, or an error | Nothing changes, the task reports the error and the other accounts are still checked |

The account is active again after the next successful company sign-in. Accounts an administrator deactivated stay that
way. The last active administrator is never deactivated by a sync, so keep one local administrator account as well.

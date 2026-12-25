# Project handover

A project must not get locked up because its owner died, left, went quiet or lost access, and nobody may use the same route to take one.

## What others do

| Who | What it does | What goes wrong | For us |
| --- | --- | --- | --- |
| [GitHub](https://docs.github.com/en/repositories/creating-and-managing-repositories/access-to-repositories) | You name one successor, who can archive or transfer your public repositories 7 days after showing a death certificate, or 21 days after an obituary. They can't sign in as you. | It only covers death. For an owner who is just unreachable, [support decides case by case](https://github.com/github/docs/issues/40673). Private repositories are not covered. | Copy naming someone in advance and never sharing the login. Cover absence too. |
| [GitLab](https://docs.gitlab.com/user/profile/account/delete_account/) | No successor. Deleting a user deletes their projects, and "delete user and contributions" also deletes groups they alone own. Its docs warn this "may result in removing more data than intended" and suggest blocking instead. | One click destroys projects others work on. | Show what goes, and offer a transfer first. |
| [PyPI](https://docs.pypi.org/project-management/name-retention/) | A stranger can ask for an abandoned project after three contact attempts over six weeks and a year without releases. Never against a reachable owner. | According to [crates.io](https://rust-lang.github.io/rfcs/3646-remove-crate-transfer-mediation-policy.html), PyPI can't keep up with the requests. | Copy repeated contact and "a reachable owner always wins". Avoid open requests. |
| [npm](https://docs.npmjs.com/policies/disputes) | Doesn't transfer a name because someone else wants it. | Abandoned stays abandoned, forking is the way out. | A stranger forks. |
| [crates.io](https://crates.io/policies) | Stopped helping with transfers in 2024. Now never without the owner's explicit approval, "for security reasons". | Same as npm. The RFC also warns that a request button invites harassment. | Only someone the owner chose may ask, and an objection blocks asking again for a while. |
| [Debian](https://www.debian.org/doc/manuals/developers-reference/developers-reference.en.html#package-salvaging) | Salvaging a neglected package: public notice, 21 days in which any objection ends it, then 7 more days in a delayed queue. | Relies on honest people, as its FAQ says. | Copy the shape: notice, a fixed wait, one objection is enough. |
| [Apache](https://cwiki.apache.org/confluence/spaces/COMDEV/pages/406621299/PMC+Management+of+Inactive+Members), [CNCF](https://contribute.cncf.io/projects/lifecycle/archiving/) | A group owns the project. Inactive people are asked first and may come back. Archiving needs a two-week comment period and a two-week vote. | Needs a group. | Warn when a project depends on one person. An organisation with two owners is the best fix. |

Two takeovers shaped the rules most. The [event-stream](https://gist.github.com/dominictarr/9fd9c1024c94592bc7268d36b8d83b3a) author gave the package to the first person who offered help, then gave up his own access and could not repair it. In [xz](https://research.swtch.com/xz-timeline), several accounts pressed a tired maintainer for months to hand over.

Our inference: a waiting time doesn't stop either, because both owners agreed. What helps is that nobody can ask in public, that the site never suggests a person, and that naming a successor gives them nothing while the owner is around. A patient attacker who gets named still has to wait, get past the owner's notices and convince an administrator.

## Rules

- An owner names one person or organisation, who has to accept. Either side can end it at any time.
- The successor gets repositories, never the account.
- Private repositories are left out unless the owner opts in. A public repository of a limited or private profile counts as private.
- Only the successor can claim. For an organisation, any of its owners can.
- The wait is 30 days, counted from the claim or from the last time the owner opened a page, whichever is later.
- The owner gets an email at once and then every week, at the primary and every confirmed address, and a banner on every page. The email has an objection link that works without signing in, for owners who lost access.
- One objection ends the claim. The same successor can't claim again for 90 days. After a withdrawal or a refusal it is 7 days, so repeated claims can't flood the owner.
- After the wait an administrator decides. Not the claimant, not the successor, and not an owner of the successor organisation.
- Inactivity alone never moves anything.

## States

| State | Next |
| --- | --- |
| Named | Accepted, declined, withdrawn |
| Accepted | Claimed, withdrawn by either side |
| Claimed | Objected, withdrawn, refused, approved after the wait |
| Approved | Ends when every repository moved. Stays open while some could not, so an administrator can try again |

There is one row per owner, so two claims can't run at once. Every change is a conditional update on the state it read, and approval checks the row again before each repository. An objection in the last second stops whatever has not moved.

## Who can do what

| | Owner | Successor | Administrator | Agent |
| --- | --- | --- | --- | --- |
| Name, change, opt in private repositories | Yes | | | |
| Accept, claim | | Yes | | |
| Object | Yes, also from the email | | | |
| Withdraw | Yes | Yes | | |
| Approve, refuse | | | Yes, if not involved | |
| Read the state | Yes | Yes | Yes | With its owner's token |

All changes need a signed-in person in the browser. The API is read-only and MCP has no tool for it, because a token doesn't prove that a person decided. An impersonated session can't make any of these changes either. `GET /api/v1/user/successor` shows the state. Bot accounts can't be named.

## What happens to the rest

| | On handover |
| --- | --- |
| Issues, pull requests, wiki, releases, webhooks, deploy keys, repository secrets and runners | Move with the repository, as in any transfer. The new owner's workflows can use the secrets, and the page says so before an owner names someone. |
| Collaborators | Keep their access |
| Restricted workspaces | Every transfer retires them and revokes their grants. The administrator has to tick a box for repositories that have one. |
| Private areas | Keep their people. The new owner isn't told about areas they were not named in, a site administrator is. |
| Task agents, GitHub connection | Disconnected, as in any transfer |
| Account secrets, runners and packages | Stay with the old account. Packages can still be downloaded. |
| The old account and its tokens | Unchanged. **Leaving** ends its access. |
| Organisations the owner runs alone | Not moved. The administrator sees them and adds an owner by hand. |

## Traps this fixes

| Trap | Before | Now |
| --- | --- | --- |
| Deactivated owner | Git refused everyone, while pages and the API still worked. [Added in 2020](https://github.com/go-gitea/gitea/pull/13527) so repositories of inactive accounts can't be visited. | Git keeps working. Blocking it is a separate switch on the account. The upgrade turns it on for accounts that were inactive already, until they come back, so nothing opens up by surprise. |
| Purge | The dialog named nothing it would delete | Lists it, and offers a handover first |
| Bot without a responsible person | The token kept working, even after that person was deleted. A rename broke the link. | The token stops until an administrator names someone else. The link follows the account, not the name. |

Bots stop instead of being flagged because the rule is that someone always answers for an agent, and a flag needs someone to read it.

## Audit

Naming, accepting, withdrawing, claiming, each notice, objecting, refusing, approving and every single transfer are audit events of the owner's account.

## Limits

- A site administrator can still transfer any repository directly, which is audited. On a site with one administrator this is the only way when that person is the successor.
- Bots that use an SSH key have no responsible person on record.
- Without a mail server the owner only sees the banner. The decision page says which notices went out.

# Handing over repositories

People leave, disappear or die. This page is about what happens to their repositories, and what to set up before that.

If other people depend on your work, the best protection is an organisation with two owners. Nobody has to claim anything when one of them is gone. For repositories under your own account, name a successor.

## If you own repositories

Open **Settings → Successor**, enter a person or an organisation and choose **Ask them**. They get nothing until they accept, and no access after that either while you are around. You can name someone else or remove them at any time.

Your private repositories stay out unless you tick **Also hand over my private repositories**. If your profile isn't public, all of your repositories count as private.

A successor never gets your account, password, tokens or account secrets. They do get the secrets and webhooks of the repositories that move, because their workflows need them. Name someone you would trust with those.

If they ask for your repositories while you are still here:

- Your primary address and every confirmed address of your account get an email at once and then every week.
- Every page shows a message.
- Choose **I'm still here, stop this** in either place. The link in the email works without signing in, so it also helps when you have lost access.

They can't ask again for 90 days. Opening pages also starts the 30 days again, but only an objection ends the claim. Scripts and Git jobs that use your tokens don't count.

## If someone named you

Open **Settings → Successor** and choose **Accept** or **Decline** under **People who named you**. You can step down later.

When the person is gone, choose **Ask for their repositories** and say what happened. The owner has at least 30 days to object. After that an administrator decides, and you get an email when it is done. If you withdraw or an administrator refuses, you can ask again after 7 days.

For an organisation, any of its owners can do this.

## If you run the site

You get an email when a claim can be decided. Open **Site administration → Handovers**. The page shows the reason, the last sign-in, how often the owner was told and what would move. Try to reach the owner another way before you approve. If no mail server is set up, the owner was never told.

You can't decide a claim you made or would gain from. Another administrator has to.

A repository stays behind when the new owner already has one with that name, when another transfer is waiting, or when it has a [restricted workspace](private-staging.md). Handing over a workspace retires it for good, so you have to tick a box. Fix what is in the way and choose **Try the rest again**, or close the claim.

Organisations that person ran alone are listed but not moved. Add another owner to them. Packages stay with the account and can still be downloaded.

### Without a successor

Open the person's account, then **Leaving**. **Hand over the repositories** gives them to someone else directly. This has no wait, because it is for cases you have already checked. Every transfer is in the audit log.

### Deactivating and deleting accounts

Deactivating an account stops the person. Others keep their Git access to its repositories. To stop that too, tick **Block Git Access to Their Repositories** on the account. After the upgrade this is already on for accounts that were inactive before, until they are activated again. Archive downloads and pages still work, so make a repository private if nobody should see it.

Before a purge, the dialog lists every repository, organisation and package it deletes, and links to the handover.

### Agents

A bot's access token stops working when the person responsible for it is deleted, deactivated or can't sign in. The bot's account page marks it as stopped. Choose **Change the responsible person** there and the same token works again.

## What agents can't do

Naming, accepting, claiming, objecting and deciding need a person signed in to the site. A bot can't be a successor. `GET /api/v1/user/successor` shows the state, and MCP has no tool for it.

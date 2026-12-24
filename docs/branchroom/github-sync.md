# GitHub sync

Keep a repository on GitHub and use Cearta beside it. Changes come over from GitHub, and can go back too. You can disconnect at any time and both sides keep everything.

Open the repository settings and choose **GitHub sync**. Only repository admins see it, and only when the site has mirrors enabled.

## Connect

Enter the GitHub repository as `owner/name`, a token and a sync direction. A pull mirror can only connect to the GitHub repository it mirrors. Any other repository can connect to one that has the same history, for example one you migrated without the mirror option.

After connecting, Cearta shows a webhook secret once. Add a webhook on GitHub with the payload URL shown on the settings page, content type `application/json`, that secret and every event. Without a webhook, Cearta still checks GitHub every ten minutes. Connect again to get a new secret.

## Sync directions

| | GitHub is in charge | Code both ways | Both sides are in charge |
| --- | --- | --- | --- |
| Branches and tags | From GitHub | Both ways | Both ways |
| Issues and pull requests | From GitHub | From GitHub | Both ways |
| Comments and reviews | From GitHub | From GitHub | Both ways |

**GitHub is in charge** is the default. Nothing is written to GitHub. Issues and pull requests are opened on GitHub, so new ones are refused here and GitHub's numbers stay free. A pull mirror keeps pulling Git exactly as before. Any other repository only moves a branch forward, so commits made here are never overwritten.

The two-way directions turn a pull mirror into a regular repository you can push to.

## Branches and tags

A branch moves forward on whichever side is behind. A push to GitHub is never forced, and nothing is ever deleted on GitHub.

- A branch with new commits on both sides stops. Each side keeps its commits, and the settings page shows both. Merge or rebase so one side contains the other, push it to either side, and sync carries on.
- A branch deleted here stays on GitHub. A branch deleted on GitHub is deleted here too, unless it has new commits here, is protected here or is the default branch.
- A tag that differs between the sides stops and is never moved.
- Git LFS files are not copied, only the pointers to them.

Changes from GitHub land here as if the person who connected sync had pushed them. Branch protection they can not push past stops the branch. Secret push protection checks commits from GitHub like a push. Commits from GitHub never start workflows here, because they were not written by anyone with access to this repository. GitHub runs its own workflows on what Cearta pushes, so switch them off there once they run here.

## Issues, pull requests, comments and reviews

Cearta copies issues, pull requests, comments, reviews and review comments, with titles, text and open or closed state. Labels, milestones, assignees and reactions are not copied. Something deleted on one side stays on the other. A review comment on a line arrives as a plain comment that names the file and line.

An issue or pull request keeps its GitHub number where that number is free here. Otherwise it gets the next number that is free on both sides. Each item is linked to the same item on the other side, so nothing is copied twice, also after a crash or a retried request.

People who signed in here with their GitHub account appear as themselves. Everyone else keeps their GitHub name.

With both sides in charge:

- Text written to GitHub ends with a line that says who wrote it on Cearta, and a hidden marker. An `@name` in it mentions that GitHub account.
- When both sides edit the same text before a sync, the later edit wins. The earlier one stays in the edit history.
- A pull request from a fork here, or an AGit pull request, is not opened on GitHub.
- A review is an approval or a change request on GitHub only when the token's own GitHub account wrote it here. Any other review, and every review by an agent, becomes a comment that says who decided what.

A review from GitHub never counts towards branch protection here.

## The token

Use a fine-grained token for the one repository. It is stored encrypted and never shown again. Connecting needs `[security] SECRET_KEY` to be set, because that key encrypts it.

| Direction | Repository permissions |
| --- | --- |
| GitHub is in charge | Metadata: read, Contents: read, Issues: read, Pull requests: read |
| Code both ways | Also Contents: read and write, and Workflows: read and write if workflow files change |
| Both sides are in charge | Also Issues: read and write, Pull requests: read and write |

A classic token needs the `repo` scope, and `workflow` to push workflow changes. A GitHub App instead of a token is planned.

## Status

The settings page shows the last imported commit, the last complete sync, which side is in charge, the problems from the last sync and every stopped branch or tag. Polling a repository where nothing changed does not count towards GitHub's hourly limit. Sync pauses when a fifth of that limit is left, so the owner of the token can still use GitHub, and carries on when GitHub resets it. A long history can take several hours to copy. A revoked token stops sync until you connect again with a new one.

## Disconnect

**Disconnect from GitHub** stops syncing and forgets the token. Nothing on GitHub is changed and everything copied here stays. A mirror becomes a regular repository. Connecting the same GitHub repository later carries on where sync stopped, without copying anything twice.

## Rules that still apply

Blocked hosts and the allowed host list apply to every sync. Sync never writes to a public GitHub repository from a private repository here, which also holds with `PRIVATE_ONLY`. Only the repository's own branches and tags are sent, never a restricted workspace. Archived repositories do not sync.

# GitHub sync

Keep a repository on GitHub and use Cearta beside it. Changes come over from GitHub, and can go back too. You can disconnect at any time and both sides keep everything.

Open the repository settings and choose **GitHub sync**. Only repository admins see it, and only when the site has mirrors enabled.

## Connect

Enter the GitHub repository as `owner/name` or its address, a token and who is in charge. A pull mirror can only connect to the GitHub repository it mirrors. Any other repository can connect to one that has the same history, for example one you migrated without the mirror option. An empty repository works too, but one created with a README has a history of its own and its default branch will not sync. A private GitHub repository only connects to one that is private here.

After connecting, Cearta shows a webhook secret once. Add a webhook on GitHub with the payload URL shown on the settings page, content type `application/json`, that secret and every event. Without a webhook, Cearta still checks GitHub every ten minutes.

## Who is in charge

| | Work here | Read only | Code both ways | Both sides |
| --- | --- | --- | --- | --- |
| Branches and tags | From GitHub | From GitHub | Both ways | Both ways |
| Opening issues and pull requests | On GitHub | On GitHub | On GitHub | Either side |
| Comments, reviews, titles, closing | Either side | On GitHub | On GitHub | Either side |
| Merges | Asked for here, done by GitHub | On GitHub | On GitHub | Either side |

**Work here, GitHub stays in charge** is what the connect form suggests. People review, comment and merge from Cearta, and each action goes to GitHub under their own GitHub account. **Read only** sends nothing to GitHub.

The two both-ways modes are experimental. They have only been tested against a copy of GitHub's API, never against GitHub itself.

While GitHub is in charge:

- New issues and pull requests are opened on GitHub, so its numbers stay free. The buttons here take you there.
- Pushes, branch and tag changes and merges are refused here on every route, including the merge queue and scheduled merges. Push to GitHub and the commits arrive here.
- What was written here before stays here and is not sent later.

A pull mirror keeps pulling Git exactly as before while it is read only. The other modes turn it into a regular repository.

## Your GitHub account

To act on GitHub from here, each person links their own account under **Settings, GitHub account** with a personal access token. A fine-grained token needs write access to contents, issues and pull requests. A classic token needs the `repo` scope. The token is stored encrypted, never shown again and deleted when you unlink it or your account is deleted.

Without a linked account you can read everything, but a comment, review or merge is refused with a link to that page. Nothing is ever sent as somebody else. When GitHub stops accepting your token, only your own changes wait until you add a new one. The page of the issue or pull request says so.

Linking also gives you what you wrote on GitHub, and requests for your review and mentions of your GitHub name reach your inbox.

## Checks and merging

Results of GitHub's checks appear on commits as `GitHub: name` and count as checks here, so a branch protection rule can require `GitHub: build`. Reading them needs a token that can read checks. If the token can not, a waiting check says so.

The merge button asks GitHub to merge in your name. The page shows that it is waiting until GitHub has merged, and GitHub's reason if it refuses. The request is sent once, also when the connection drops. Bypassing rules, scheduling a merge and deleting the branch have to be done on GitHub. Branch protection here still applies before anything is sent, and approvals made on GitHub do not count towards it. Turn off a rule here that GitHub already enforces.

**Send stack to GitHub** on a stack's page tells GitHub which pull requests build on each other. Merging one of them on GitHub also merges the ones below it, so the merge form asks you to confirm that.

## Repeated checks

**Repeated checks** in the GitHub sync settings counts how much runner time on GitHub went on files the same workflow had already passed, for example a push run and a pull request run of the same commit. It reads up to 100 recent runs when you press the button, lists the matching ones with links and stores nothing. The token needs read access to Actions.

Some of these runs are there on purpose, so look at the list before you change a workflow. Running on `push` for the main branch only removes most of the others, on GitHub and here.

## Switch over from GitHub

**Switch over from GitHub** in the settings shows a checklist. The first four points have to be fixed before you can switch, the rest are for you to judge. Type the repository name to confirm. One last sync runs, and if it finds a problem nothing changes. Then the GitHub token is deleted and all work happens here. Drafts on GitHub get a `WIP:` prefix.

You can keep a copy on GitHub. It overwrites GitHub's branches and tags with every push here and deletes branches that are not here. A branch that GitHub protects is only copied when its rules let this account push to it. An SSH address uses the repository owner's SSH key.

**Go back to GitHub** pushes the commits made here to GitHub, never by force, and puts GitHub in charge again. If a branch has different commits on each side, or GitHub's rules refuse the push, it stops there. Issues, pull requests and comments made here since the switch stay here. The page lists the issues and pull requests once, including those merged here that may still be open on GitHub.

To rehearse, import the repository a second time under another name and work in that copy.

## Branches and tags

A branch moves forward on whichever side is behind. A push to GitHub is never forced, and nothing is ever deleted on GitHub.

- While GitHub owns the merges, a branch that was force-pushed on GitHub follows it when nothing was added here and branch protection here allows it. While both sides take work, a rewound branch is left as it is on each side and the settings page names it.
- A branch with new commits on both sides stops. Each side keeps its commits, and the settings page shows both. Merge or rebase so one side contains the other, push it to either side, and sync carries on. While only GitHub takes code, nothing can be pushed here. Add the commits to the branch on GitHub, or press **Use GitHub's version** to drop them.
- A branch deleted here stays on GitHub. A branch deleted on GitHub is deleted here too, unless it has new commits here, is protected here, is the default branch or an open pull request still needs it. In the last case it goes when the pull request closes.
- A tag that differs between the sides stops and is never moved.
- Git LFS files are not copied, only the pointers to them.

Changes from GitHub land here as if the person who connected sync had pushed them. Branch protection they can not push past stops the branch. Secret push protection checks commits from GitHub like a push. Commits from GitHub never start workflows here, because they were not written by anyone with access to this repository. GitHub runs its own workflows on what Cearta pushes, so switch them off there once they run here.

## Issues, pull requests, comments and reviews

Cearta copies issues, pull requests, comments, reviews and review comments, with titles, text and open or closed state. Labels, milestones, assignees and reactions are not copied. Something deleted on one side stays on the other. A review comment on a line arrives as a plain comment that names the file and line. One made here goes to GitHub on its line. Attachments, review requests and dismissals made here are not sent.

An issue or pull request keeps its GitHub number where that number is free here. Otherwise it gets the next number that is free on both sides. Each item is linked to the same item on the other side, so nothing is copied twice, also after a crash or a retried request.

People who linked their GitHub account or signed in here with it appear as themselves. Everyone else keeps their GitHub name.

With both sides in charge:

- Text written to GitHub ends with a line that says who wrote it on Cearta, and a hidden marker. An `@name` in it mentions that GitHub account, unless it is the name of somebody here who has a different name on GitHub.
- When both sides edit the same text before a sync, the later edit wins. The earlier one stays in the edit history.
- A pull request from a fork here, or an AGit pull request, is not opened on GitHub.
- Someone who linked their GitHub account writes there as themselves, everybody else through the account that owns the token.
- A review is an approval or a change request on GitHub only when its author writes there as themselves. Any other review, and every review by an agent, becomes a comment that says who decided what.

A review from GitHub never counts towards branch protection here.

## The token

Use a fine-grained token for the one repository. It is stored encrypted and never shown again. Connecting needs `[security] SECRET_KEY` to be set, because that key encrypts it.

| Who is in charge | Repository permissions |
| --- | --- |
| Read only | Metadata: read, Contents: read, Issues: read, Pull requests: read, Commit statuses: read |
| Work here | The same. People write with their own tokens |
| Code both ways | Also Contents: read and write, and Workflows: read and write if workflow files change |
| Both sides | Also Issues: read and write, Pull requests: read and write |

Checks may need a classic token, because fine-grained tokens can not read all check results. A classic token needs the `repo` scope, and `workflow` to push workflow changes. A GitHub App instead of a token is planned.

## Status

The settings page shows the last imported commit, the last complete sync, which side is in charge, the problems from the last sync and every stopped branch or tag. Polling a repository where nothing changed does not count towards GitHub's hourly limit. Sync pauses when a fifth of that limit is left, so the owner of the token can still use GitHub, and carries on when GitHub resets it. A long history can take several hours to copy. A revoked token stops sync until you save a new one under **Replace the token**. The webhook keeps its secret. To get a new one, disconnect and connect again.

## Disconnect

**Disconnect from GitHub** stops syncing and forgets the token. Nothing on GitHub is changed and everything copied here stays. A mirror becomes a regular repository. Connecting the same GitHub repository later carries on where sync stopped, without copying anything twice.

## Rules that still apply

Blocked hosts and the allowed host list apply to every sync. Sync never writes to a public GitHub repository from a private repository here, which also holds with `PRIVATE_ONLY`, and never copies a private GitHub repository into a public one here. Both are checked every time, so sync stops with a reason when one side changes. Only the repository's own branches and tags are sent, never a restricted workspace. Archived repositories do not sync.

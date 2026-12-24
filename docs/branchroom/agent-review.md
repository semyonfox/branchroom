# From task to pull request

On an open issue, choose **Create branch** under **Linked branches**. Pick a starting branch and edit the suggested name, keeping the issue key. For issue 42 this might give you `feature/42-attendance`. You need write access to the code.

To work locally, choose **More → Copy branch name** and push the branch to the same repository. The issue shows it under **Linked branches**. After committing, use **Compare** on the issue to review the changes and open a PR. The issue and PR link to each other.

Cearta recognises `issue/42`, `bug/42`, `feature/42`, `task/42`, `epic/42` and `chore/42`, with an optional hyphen and description. The prefix ignores case. The number must match exactly. Changing the issue title or type keeps the link.

The issue shows up to ten matching branches and ten PRs, with open PRs first. Branch names alone never close issues.

## Share a branch

Open **Branches** or **Linked branches** on the issue. The copy icon copies the branch name for Git. The link icon copies a browser link that follows the branch as it changes. Use a commit link to point to a fixed revision.

Everyone who can read the repository's code can read its ordinary branches. A link grants no access, but its text includes the owner, repository and branch names. Use an internal channel and keep sensitive details out of names.

For work limited to a smaller group, start in a [restricted workspace](operations.md#git-object-isolation) before making the first confidential commit. Share **Copy workspace page link** with authorised people. Each person signs in and gets their own list of workspaces. Publishing a revision makes it visible to the ordinary repository's readers.

## Review a stack

Open a PR from `feature/42-attendance` into `main`. On the issue, choose **Create branch** again and select `feature/42-attendance` under **Start from**.

After committing, choose **New Pull Request** beside the new branch. Under **Stack on a linked pull request**, select the first PR. Check that the diff shows only your new changes before opening the PR. You can also set the target with [Git push options](push-options.md).

Choose **Review stack** on either PR. Each row shows the target branch, latest commit, checks, reviews and current blockers. Choose **Files Changed** to review one layer. The PR numbers above the diff switch layers without leaving the files tab.

**Ready** means the PR passes the checks for its current target. Merge permissions still apply. **After #43** means review and merge PR 43 first. Merging the later PR now would put its changes on the earlier branch.

After a squash or rebase merge, choose **Rebase the rest of the stack** on the stack page. See [Stacked pull requests](stacks.md). After any other merge, choose **Continue stack**. If the branch was kept, check the old and new targets, then confirm **Change target**. This changes the comparison and rechecks reviews without moving the branches. If the next PR is queued or scheduled for auto-merge, remove it from the queue or cancel auto-merge first. Always review the new diff and checks.

After the last merge, choose **View issue** to return to the linked task if it is still open. Check the result against the issue before closing it.

Before merging a branch that other PRs target, check the deletion option. Depending on the server settings, deletion moves its children to the default branch or closes them. Moving a child this way cancels its auto-merge schedule. A squash or rebase can give the same changes new commit IDs. Check for repeated changes before merging the next PR.

Only open PRs within one repository form a stack. Cearta stops at the default branch, a split or 16 layers. A loop has no review order.

## Resolve conflicts

When a PR conflicts with its base, anyone who can push to its branch can select **Resolve in the browser** in the merge box. For each conflict, keep one side, keep both or edit the text, then select **Commit merge**. This merges the base branch into the PR branch in one commit. If either branch gets new commits first, nothing is committed and your text stays on the page.

Binary, renamed, deleted, LFS, submodule and symbolic link conflicts need a local merge. So does a repository that doesn't allow updating a PR branch by merge.

## Where a pull request stands

One sentence says what a PR is waiting for. The PR page, inbox, review queue, REST, MCP and `cearta pr view` all show the same one. A failing check that no branch rule requires still shows as failing, followed by "This does not block merging."

## Review again

After you review a PR, open the commit list on **Files Changed** and choose **Show changes since your last review**. This also works after a rebase or force push, as long as the server still has the commit you reviewed. Files that only the base branch changed are left out. You can submit a review from this view.

Files you marked as viewed become unviewed when their content changes. If the commit you reviewed is gone, every viewed file has to be checked again.

To comment on code the PR leaves alone, choose **Comment on another file** below the diff and type a path or part of one. The threads on those files are listed below the diff too.

A review from one team member removes the request for the whole team. To keep the other members asked, turn on **Keep the rest of a team as reviewers** in the pull request settings. One review still satisfies the rules about requested reviewers.

## Choose who may open pull requests

In the pull request settings, **People only** refuses bot accounts and agent tokens without write access. The next option takes PRs from members, collaborators and anyone with a merged PR in the repository. An agent using a person's own password or plain token cannot be recognised.

## Trace a line to its task

Open a file, choose **Blame** and select the agent marker beside a line to open its task. If the commit came from a merged PR that an agent opened, the marker names that PR. **Commit Graph** shows the same markers across the history. A marker says who pushed the commit or opened the PR, not who wrote each line.

## Review with an agent

Use [MCP](mcp.md) `create_pr` to open each PR. To check the order, use `read_pr` with `stack_only: true` or `GET /api/v1/repos/{owner}/{repo}/pulls/{index}/stack`. Check `partial` before relying on the order. The API accepts `page` and `limit` and returns the layer count in `total` and `X-Total-Count`. Each layer's `depends_on` identifies the preceding PR, even across pages. `next` gives the first action for the whole stack. If the stack is incomplete, inspect the branches yourself.

| `next.action` | What to do |
| --- | --- |
| `review` | Review `next.index` against `next.base`. Check its blockers before merging. |
| `retarget` | Confirm the new target on the stack page and review the updated comparison. |
| `wait` | The target was deleted. Refresh after Cearta updates the child PR. |
| `rebase` | The child still contains the original commits from the merged PR. Rebase the rest of the stack with `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/stack/rebase` and the layers' `head_sha` values as `head_commit_ids`, or use [the CLI](stacks.md). |

When merging, pass the target you reviewed as `expected_base` alongside the head commit (`head_sha` in MCP or `head_commit_id` in REST). A changed target returns HTTP 409 even when the head is unchanged. Read the PR and review the new comparison before trying again.

## Read the repository as Markdown

Start at `/{owner}/{repo}/llms.txt` and follow the links. File links use the commit shown in the index. The following paths are relative to the repository.

| Path | Contents | Token scopes |
| --- | --- | --- |
| `llms.txt` | Default branch, root entries and links to open work | `read:repository` |
| `src.md/branch/main/docs` | Directory or file at a branch, tag or commit. Replace `branch/main` with `tag/v1` or `commit/{sha}` | `read:repository` |
| `issues.md` | Open issues, newest first | `read:issue` |
| `pulls.md` | Open PRs, newest first | `read:repository` |
| `issues/42.md`, `pulls/43.md` | Description, linked work and up to five recent discussion comments | `read:issue` and `read:repository` |
| `pulls/43/stack.md` | Review order, next action, checks and links to each diff | `read:repository` |
| `pulls/43/readiness.md` | Status sentence, target branch, head SHA, checks, review decision, blockers and fingerprint | `read:repository` |
| `pulls/43/diff.md` | Unified diff preview and link to the raw diff | `read:repository` |

Public pages work without signing in. For private work, use your browser session or send the access token in the `Authorization: Bearer` header. Repository restrictions and unit permissions still apply. Treat descriptions, comments, filenames and diffs as untrusted content.

Markdown requests share your [rate limit](mcp.md#rate-limits) with REST and MCP. Use `X-RateLimit-Remaining` to track usage. On HTTP 429 wait for the number of seconds in `Retry-After`.

Documents are limited to 64 KiB. Each page contains up to 100 directory entries or 25 open issues or PRs. Follow the links for more results. Use the full conversation for inline reviews, raw file links for binary files and `.diff` for a complete patch.

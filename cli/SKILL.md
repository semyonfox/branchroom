---
name: cearta
description: Use when working in a repository hosted on a Cearta server, to read or change issues, pull requests, CI runs and releases with the cearta command-line client.
---

# cearta

Run `cearta` inside the clone. It finds the server and repository from the git remote. Outside a clone, add `--repo OWNER/NAME`.

Authentication comes from `CEARTA_HOST` and `CEARTA_TOKEN`, or from an earlier `cearta auth login`. Never put a token on the command line or in a file in the repository. Check access with `cearta auth status`.

Read with `--json` and parse that, not the text output:

- `cearta inbox --json` for reviews and failures, `cearta api '/repos/issues/search?type=issues&state=open&assigned=true'` for assigned issues
- `cearta issue view N --json`, `cearta issue list --json`
- `cearta pr view [N] --json` gives `pull_request` and `readiness`, whose `status_line` says where it stands and `blockers` what stops a merge
- `cearta ci list --json`, then `cearta ci logs [RUN] --failed` for failing job logs
- `cearta release list --json`
- `cearta api /users/NAME` shows `active` and `last_login` only to admins and that user, everyone else always gets `false` and an empty date
- `cearta queue` for the merge queue in landing order
- `cearta api '/repos/{owner}/{repo}/pulls/N/findings'` for what bots and scanners found on a pull request

`cearta clone OWNER/NAME` also fetches the private branches and folders this account may see. Work on a branch that starts with `private/` is private: `cearta pr create` opens its pull request where only the named people see it. Never push such work under another branch name, and leave publishing it to a person. `cearta pr publish --json` shows the commit that would become public, its tests and the `blocker`, `cearta pr publish --prepare -m "..."` makes that commit.

Work on an issue:

1. `cearta start N` creates or switches to the branch the server links to issue N
2. commit, then `git push -u origin HEAD`
3. `cearta pr create --draft --title "..." --body-file -` with the description on standard input
   The title comes from the commit when you leave it out. `Closes #N` is added unless the description mentions #N
4. fix CI with `cearta ci logs --failed`, push again
5. `cearta pr ready`

Merge only when asked. `cearta pr merge N --head SHA` refuses if the head moved past the commit you checked, so pass the SHA you reviewed. If it says the pull request is queued or scheduled, it has not merged yet. Exit code 6 means it did not merge. Read the listed blockers and report them instead of retrying.

To read another pull request without disturbing the current checkout, use `cearta pr checkout N --worktree`, which prints the folder.

If a push is refused because of a secret, remove the secret from the commits. If it is a false alarm, ask the responsible person to push. You can not let it through yourself.

Exit codes: 3 sign-in problem, 4 permission denied, 5 not found, 6 blocked. Do not retry 3, 4 or 5. For anything else use `cearta api PATH`, where `{owner}` and `{repo}` are filled in.

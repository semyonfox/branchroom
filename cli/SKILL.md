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
- `cearta pr view [N] --json` gives `pull_request` and `readiness`, whose `blockers` say what stops a merge
- `cearta ci list --json`, then `cearta ci logs [RUN] --failed` for failing job logs
- `cearta release list --json`

Work on an issue:

1. `cearta start N` creates or switches to the branch the server links to issue N
2. commit, then `git push -u origin HEAD`
3. `cearta pr create --draft --title "..." --body-file -` with the description on standard input
4. fix CI with `cearta ci logs --failed`, push again
5. `cearta pr ready`

Merge only when asked. `cearta pr merge N --head SHA` refuses if the head moved past the commit you checked, so pass the SHA you reviewed. Exit code 6 means it did not merge. Read the listed blockers and report them instead of retrying.

Exit codes: 3 sign-in problem, 4 permission denied, 5 not found, 6 blocked. Do not retry 3, 4 or 5. For anything else use `cearta api PATH`, where `{owner}` and `{repo}` are filled in.

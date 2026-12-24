# Findings

Bots and scanners can report problems on a pull request without leaving a trail of comments. Each one shows a single list, grouped by file, above the changed files. A finding on a changed line also shows under that line.

A report replaces the previous one from the same account:

- A finding that is still there stays one entry, even when its line moved.
- A finding that is no longer reported counts as fixed and disappears.
- A dismissed finding stays dismissed, also on other branches and after the merge.

Each source sets the check `scan/<source>`. It fails while an error is open and passes otherwise. Require it in the branch protection rule to block merges. Findings that the target branch has as well are not shown on the pull request and don't fail its check. That needs a scan of the target branch, so run scanners on pushes to it too.

People who can write to the code can dismiss a finding as a false alarm, or open it again. Agents can report findings but can not dismiss them.

## Upload from a workflow

Any scanner that writes SARIF 2.1.0 works, with the same step as on GitHub:

```yaml
on:
  push:
    branches: [main]
  pull_request:

jobs:
  scan:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      security-events: write
    steps:
      - uses: actions/checkout@v4
      - run: your-scanner --sarif results.sarif
      - uses: github/codeql-action/upload-sarif@v4
        with:
          sarif_file: results.sarif
```

Give each upload its own `category` when one tool runs several times on a commit. Jobs for pull requests from forks have a read-only token and can not upload.

Levels follow GitHub: `error`, `warning` and `note`. A rule with a `security-severity` of 7 or more counts as an error. Suppressed results are left out. An upload can be 10 MiB compressed and 64 MiB unpacked, with 1 to 20 runs and up to 5,000 results in total.

## Upload with the API

`POST /api/v1/repos/{owner}/{repo}/code-scanning/sarifs` takes the same body as GitHub's route: `commit_sha`, `ref` and `sarif`, the file compressed with gzip and encoded as base64. The token needs `write:commitstatus` and its owner needs write access to the code.

## Report from a review bot

Send everything the bot found in one request:

```sh
curl -X PUT https://git.example.com/api/v1/repos/alice/demo/pulls/31/findings \
  -H "Authorization: token $TOKEN" -H "Content-Type: application/json" -d '{
    "source": "Style bot",
    "commit_sha": "<full head commit>",
    "findings": [
      {"path": "src/app.go", "line": 12, "severity": "warning", "rule": "unused", "message": "x is never used"}
    ]
  }'
```

Include `findings` even when the list is empty. An empty list closes everything the bot had open for this source. Send at most 5,000 findings per report. The API keeps the first 255 characters of each rule and 4,000 characters of each message. Both report and SARIF uploads return `X-Cearta-Truncated: true` if either was shortened.

A report for an older commit than the last one is refused with 409. A finding is recognised by its rule, file and the text of its line. Send your own `fingerprint` if you have a better way to tell.

`GET` on the same address lists the open and dismissed findings. `GET /api/v1/repos/{owner}/{repo}/findings?ref=main` does the same for a branch, for people who can write to the code.

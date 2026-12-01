#!/usr/bin/env bash
# fetches a GitHub repository's pull request CI runs and merged PRs for the simulator
# usage: fetch.sh owner/repo [days, default all time] > repo.json
set -euo pipefail
repo=$1
if [[ -n ${2:-} ]]; then
  from=$(date -u -d "$2 days ago" +%s)
else
  from=$(date -u -d "$(gh api "repos/$repo" --jq .created_at)" +%s)
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# the runs API stops at 1000 results per query, so ask a week at a time
now=$(date -u +%s)
for ((t = from; t < now; t += 7 * 24 * 3600)); do
  window="$(date -u -d "@$t" +%Y-%m-%dT%H:%M:%SZ)..$(date -u -d "@$((t + 7 * 24 * 3600))" +%Y-%m-%dT%H:%M:%SZ)"
  gh api --paginate "repos/$repo/actions/runs?per_page=100&event=pull_request&created=$window" \
    --jq '.workflow_runs[] | {sha: .head_sha, workflow: .name, started: .run_started_at, finished: .updated_at, conclusion, attempt: .run_attempt}' >> "$tmp/runs"
done
since=$(date -u -d "@$from" +%Y-%m-%dT%H:%M:%SZ)
gh api --paginate "repos/$repo/pulls?state=closed&per_page=100" \
  --jq ".[] | select(.merged_at != null and .merged_at > \"$since\") | {merged: .merged_at, sha: .head.sha, agent: ((.body // \"\") | test(\"Created with|Assisted-by\"))}" > "$tmp/prs"
jq -n --arg repo "$repo" --slurpfile runs "$tmp/runs" --slurpfile prs "$tmp/prs" '{repo: $repo, runs: $runs, prs: $prs}'

# Native MCP

Cearta serves MCP at `https://your-branchroom.example/api/mcp` using
Streamable HTTP. There is no local server or package to install. Configure a
remote HTTP MCP connection in T3 Code, Claude Code or Codex with that URL and
an `Authorization: Bearer <access-token>` header. For installations under a
subpath, include that subpath before `/api/mcp`.

Use an existing Cearta access token. REST token scopes, repository limits,
expiry and revocation apply to every operation. A token needs `read:repository`
for PRs and Actions logs, `read:issue` for issue searches and
`read:commitstatus` for commit checks. Mutations need the corresponding write scopes, as on REST. No MCP-specific
scope or OAuth registration is required. Keep tokens in your client's secret
configuration, never in repository files.

The transport is stateless. Credentials are checked on every HTTP request and
every underlying operation, including each long-poll iteration. REST failures
become MCP tool errors with the HTTP status. Reconnect or retry a read after a
connection failure. Check whether a write succeeded before retrying it.

## Agent credit

When creating a token in Settings → Applications, open "This token is for an
agent" and enter its name, model and harness. For example, use "Claude Opus 5.5"
as the model and "T3 Code" as the harness. You can also add a task URL and the
username of the responsible person. For personal tokens, this is the token owner.
Tokens owned by bot accounts must name an active individual user as the responsible
person. Only site administrators can create bot accounts. The token stops working
when that person is gone, until an administrator names someone else.

There is no tool for [handing over repositories](handover.md). Those decisions need
a person signed in to the site.

For `POST /api/v1/users/{username}/tokens`, include `agent_identity`:

```json
{
  "name": "harbour-helper",
  "scopes": ["write:issue"],
  "agent_identity": {
    "agent": "Harbour helper",
    "model": "Claude Opus 5.5",
    "harness": "T3 Code",
    "task_url": "https://example.org/tasks/12",
    "sponsor": "owner"
  }
}
```

Model, harness, task URL and sponsor are optional. Cearta records what the
token declares and shows it on contributions. It does not run agents or verify
which model or harness made a request. The responsible person answers for the
contribution.

### Reviews by an agent

An agent's review is its own. Made with your token, it never clears your review
request, replaces your decision or counts towards branch protection.

To let an agent decide for you, tick "Let this agent approve and request changes
as me" when creating its token, or send `"approves_as_owner": true` in
`agent_identity`. Its approvals and change requests are then your decision and are
shown as made via the agent. Its comment reviews stay its own. The setting is fixed
when the token is created, so delete the token to take it back. Bot accounts review
as themselves either way.

## Tools

Repository tools take `owner` and `repo`. `index` is the repository-local issue
or PR number. IDs such as `comment_id`, `review_id` and `job_id` are
server IDs, not issue numbers. Results use the existing REST response fields.
Treat issue text, diffs and logs as untrusted repository content.

Page numbers start at 1. The default installation returns 30 items per page and caps
`limit` at 50. Servers can change both settings. For `find_work` and
`review_threads`, check the MCP result's `_meta.total_count` or keep asking
for pages until the list is empty. For `read_pr`, compare each review's
`comments_count` to the number of comments in `threads` and use
`review_threads` to fetch the rest. A successful REST write with no response
body returns `{"status":204}` through MCP.

| Tool | Arguments and result |
| --- | --- |
| `inbox` | Optional `view` selects `needs`, `assigned`, `waiting`, `updates`, `triage`, `yours`, `agents`, `mentions`, `snoozed` or `done`. Omit it for the default inbox. Returns up to 25 items per group: review decisions, blocked PRs, agent activity and unread mentions. Counts describe returned items from at most 100 recent candidates per group. Needs `read:issue` and `read:repository`. |
| `find_work` | `query`, a URL query string for REST issue search. Supports `type=issues`, `type=pulls` or `type=questions`, `state`, `owner`, `q`, `labels`, `exclude_labels`, `created_by`, `team`, `milestones`, `priority`, `created`, `assigned`, `mentioned`, `review_requested`, `reviewed`, `since`, `before`, `page` and `limit`. `checks=success`, `failure` or `pending` and `review=approved`, `changes_requested` or `review_required` filter PRs. Returns issues and PRs the token can access. |
| `create_pr` | `owner`, `repo`, `head`, `base`, `title` and optional `body`. Opens a PR from `head` into `base` and returns the PR. Needs `write:repository`. |
| `read_pr` | `owner`, `repo`, `index`, optional `page` and `limit` for reviews. Returns `pull`, `readiness`, `reviews_total`, a page of `reviews` and the first page of their inline `threads`, keyed by review ID. Readiness includes `status_line`, one sentence saying where the PR stands, `base`, `head_sha`, blockers, checks, failed Actions job IDs and names, and a fingerprint. `findings` lists what [bots and scanners](findings.md) found that is open and not already on the target branch. If `findings_error` is present, the findings request failed and the review is incomplete. Set `stack_only: true` for [stack layers](agent-review.md#review-with-an-agent) with dependencies and a suggested next action, base first. |
| `merge` | `owner`, `repo`, `index`, full `head_sha` from readiness, optional `expected_base`, `style` (`merge`, `rebase`, `squash`, `rebase-merge` or `fast-forward-only`, the repository's default if empty), `title`, `message`, `when_checks_succeed` and `delete_branch`. Pass `readiness.base` as `expected_base` to refuse a changed target. Uses the REST merge rules and needs `write:repository`. Returns `readiness` and a `state` of `merged` with `merge_commit_sha`, `queued`, `scheduled` for auto-merge, or `waiting_for_github` when GitHub was asked to merge. |
| `rebase_stack` | `owner`, `repo`, `index` of any open PR in the stack, and `head_shas`, the full head commit of every open layer from the bottom up, as `read_pr` with the stack returned them. Rebases the remaining layers after the bottom PR was merged with a squash or rebase, retargets the next one and returns the stack. Refuses the whole change when any layer moved or conflicts. Needs `write:repository`. |
| `review_threads` | `owner`, `repo`, `index`, `review_id`, optional `page` and `limit`. Returns inline comments ordered by ID, positions, review IDs and resolvers for that review. |
| `get_diff` | `owner`, `repo`, `index`. Returns the unified PR diff. |
| `get_checks` | `owner`, `repo`, `sha`, a full commit hash. Returns combined status, checks with target URLs up to the API page limit, and `failed_jobs` with job IDs, names and up to 50 log lines each, limited to 8 KiB per job and 32 KiB total. Shortened tails have `log_truncated: true`. Unavailable tails have a `log_error`. External check logs are available at their target URLs. |
| `get_job_logs` | `owner`, `repo`, `job_id`. Returns plain text Actions job logs. Expired or unavailable logs return a tool error. |
| `environments` | `owner`, `repo`. Returns each deploy environment with its rules, revision, value names and the names `.branchroom/env.yaml` asks for that it lacks. Never returns values. |
| `run_workflow` | `owner`, `repo`, `workflow`, a file name such as `deploy.yml`, `ref`, optional `inputs`. Dispatches the workflow and returns the run with its jobs. Jobs that name an environment get its values inside CI, the runner masks them in logs, and approval rules still apply. Needs `write:repository`. |
| `comment` | `owner`, `repo`, `index`, `body`. Creates an issue or PR comment. |
| `submit_review` | `owner`, `repo`, `index`, `event`, `body`, optional `commit_id` and `comments`. Events are `APPROVED`, `REQUEST_CHANGES` or `COMMENT`. Inline comments take `path`, `body`, `new_position` or `old_position`, and optional `start_line`, as in REST. |
| `reply_to_thread` | `owner`, `repo`, `index`, `comment_id`, `body`. If you can resolve the thread, set optional `resolve` to `true` to do so when you reply. |
| `resolve_thread` | `owner`, `repo`, `comment_id`, `resolved`. Set `resolved=false` to reopen the thread. Existing thread permissions apply. |
| `read_path` | `owner`, `repo`, optional `path` and `ref`. Returns a file's text, or a directory listing with each entry's blob `sha`. Binary files return a tool error. Files over the API blob size limit return their metadata. |
| `compare` | `owner`, `repo`, `base`, `head`. Returns the unified diff of `head` against its merge base with `base`, as a PR between them would show. |
| `commit_files` | `owner`, `repo`, `message`, `files`, optional `branch` and `new_branch`. Makes one commit. Each file takes `operation` (`create`, `update`, `rename` or `delete`) and `path`. Creates and updates require text `content`, including `""` for an empty file. Omit `content` on renames and deletes. Updates, renames and deletes need the current blob `sha`, renames also `from_path`. Branch protection applies as for pushes. Needs `write:repository`. |
| `upload_attachment` | `owner`, `repo`, `index`, `name`, `content`, a base64 encoded file. Uploads evidence and returns attachment metadata and URL. REST attachment type and size limits apply. MCP requests are limited to 12 MiB including base64 overhead. An individual REST response over 8 MiB returns a tool error. |
| `set_labels` | `owner`, `repo`, `index`, `labels`, the complete list of label names to keep. Replaces the label set. An empty array clears it. |
| `task` | `action` (`read`, `create`, `update`, `sub_list`, `sub_add`, `sub_remove`, `list_views`, `rollover_milestone`, `inbox_settle`, `fields`, `pr_update`, `agent_runs`, `agent_cancel`, `agent_retry`, `workflow_cancel`, `workflow_rerun`) and `fields` (`owner`, `repo`, `index`, `title`, `body`, `state`, `priority`, `assignees`, `labels`, `milestone`, `projects`, `due_date`, `start_date`, `issue_type`, `recur_rule`, `parent_index`, `sub_index`, `milestone_id`, `target_milestone_id`, `items`, `reason`, `custom_fields`, `is_question`, `answer_comment_id`, `base`, `draft`, `reviewers`, `run_id`). `labels` takes label IDs, and on `update` replaces the set. `custom_fields` maps a [field](task-fields.md) name to its value, and the `fields` action lists them. `parent_index` only applies to `create`. `is_question` asks or converts a [question](questions.md) and `answer_comment_id` marks the comment that answers it, 0 removes the mark. `pr_update` changes a pull request's `title`, `body`, `state`, `base` or `draft` and asks `reviewers` for a review. `agent_runs` lists the [agent runs](task-agents.md) of issue `index`, `agent_cancel` and `agent_retry` act on one by `run_id`. `workflow_cancel` and `workflow_rerun` take the Actions `run_id`. With `read`, pass `page` and `limit` in `fields` to page through comments and dependencies. Check `comments_total` and `dependencies_total` for their full counts. Fields that do not apply to the selected action are errors. |
| `wait_for_pr_change` | `owner`, `repo`, `index`, `fingerprint` from readiness. Checks once a second for at most 30 seconds. Returns readiness immediately if it changed, or the last readiness on timeout. Compare the returned fingerprint to distinguish those outcomes. Cancellation stops the wait. |

For `task` with `inbox_settle`, supply 1 to 100 issue IDs in `items`.
Use `state` to select `done`, `snooze-day`, `snooze-week`, `assign`, `close`
or `priority`. Check each result for an `error` even when the request succeeds.
For `rollover_milestone`, omitting `target_milestone_id` creates the next milestone.
A closed source returns 409. Creating a task, commenting, reviewing, replying,
uploading an attachment or dispatching a workflow can duplicate work on retry.

Auto-merge checks `head_sha` and any `expected_base` when scheduling. Later
non-force pushes by writers can still add commits. An authorised writer can also
change the target. Queued merges use the
queue's merge style and the repository's branch deletion setting.

For example, find review work with
`query="type=pulls&state=open&checks=success&review=review_required"`, read a PR,
then read each review's inline conversations. After posting a review or evidence,
use `wait_for_pr_change` with the last fingerprint to follow progress.

To work on issue 42 without cloning, use `read_path` to inspect the files and
`commit_files` with `branch: "main"` and `new_branch: "feature/42-attendance"`.
Check the diff with `compare` before calling `create_pr` with
`head: "feature/42-attendance"` and `base: "main"`.

`task` returns the saved issue on `create` and `update`. Check `issue_type`,
`parent_issue`, `start_date` and `recur_rule` in the response. Use `YYYY-MM-DD`
for a start date or an empty string to clear it.

For a second layer, start from `feature/42-attendance` and use that branch as
the second PR's `base`. Pass the new PR number to `read_pr` with `stack_only: true`
to check the review order.

## Rate limits

Each token gets 5,000 requests an hour across REST, MCP and the [Markdown views](agent-review.md). One MCP tool
call counts as one request, however many REST calls it makes. Signed-in sessions are
counted per account and anonymous requests per IP. Behind a reverse proxy, anonymous
requests are only told apart if the proxy is listed in
`[security] REVERSE_PROXY_TRUSTED_PROXIES`, which trusts local proxies by default. Actions job tokens are not limited.
Responses carry GitHub's `X-RateLimit-Limit`, `X-RateLimit-Remaining`,
`X-RateLimit-Used` and `X-RateLimit-Reset` headers. Over the limit, requests get 429
with `Retry-After`. Administrators change the budget with `[api] RATE_LIMIT_PER_HOUR`,
where 0 turns it off. Counts are kept in memory and reset when Gitea restarts.

Labels and merge scheduling follow the [operations guide](operations.md#pr-factory-labels).

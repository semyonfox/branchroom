# Hand a task to an agent

Assigning an issue to a connected agent starts one of your Actions workflows with the issue number. The workflow runs your agent. Cearta does not host or pay for models.

## Connect an agent

1. Create a bot account for the agent and give it write access to the repository's issues. An agent that opens pull requests needs write access to code too.
2. Add a workflow that accepts `workflow_dispatch` inputs named `issue` and `agent_run`.
3. As a repository admin, open **Settings → Agents**. Choose the bot, the workflow file name and optionally a branch or tag.

[`contrib/branchroom/fake-agent`](../../contrib/branchroom/fake-agent) is a working example that needs no model credentials. It reads the issue, comments and reports that it is done.

## What happens

Assigning the bot as someone with write access starts a run. The issue sidebar shows its status:

| Status | Meaning |
| --- | --- |
| Queued | The workflow was started and has not claimed its token yet |
| Working | The agent claimed its token |
| Needs input | The agent is waiting for a person. Its token is revoked when the workflow ends. Answer on the issue and choose **Retry** |
| Done, Failed | The agent reported a result, or the workflow ended |
| Cancelled | Someone chose **Cancel**, unassigned the agent or closed the issue |

Each issue has one run per agent. Assigning it again while it runs does nothing. **Retry** starts a new attempt with a new token while the issue is open and the agent is still assigned. Re-running the workflow under Actions doesn't, because each attempt claims its token once. Unassigning, cancelling or closing the issue revokes the token and cancels the workflow run. An agent that closes its own issue keeps running until it reports. From a terminal, use `cearta agent list`, `stop` and `retry` with the issue number.

Disconnecting an agent cancels its workflow runs, removes its run history and revokes its tokens. Deleting its account does the same, but a workflow that is already running has to be cancelled under Actions. Transferring the repository disconnects its agents.

## Contract

The workflow receives two inputs, both decimal numbers:

- `issue` is the issue number
- `agent_run` is the run ID

Nothing else from the issue is passed. Read the title and body through the API and treat them as untrusted data. Never put them in a shell command, a file path or the workflow's expressions. Pass the inputs through `env:` as the example does.

The workflow claims the agent's token with its job token, once. That needs `permissions: issues: read`, which the example sets. Give the job no more than it needs, its own token works until the job ends.

```
POST /api/v1/repos/{owner}/{repo}/issues/{issue}/agent_runs/{agent_run}/token
Authorization: token <job token>
```

```json
{"token": "…", "expires_at": "2026-12-23T15:00:00Z"}
```

The agent's token:

- belongs to the bot account and only works in this repository
- can read and write issues and code within the bot's own permissions
- expires after two hours, or sooner if the server caps token lifetimes
- records the person who assigned the task as its sponsor
- never counts as a person's approval on a pull request

Report progress with the agent's token:

```
PATCH /api/v1/repos/{owner}/{repo}/issues/{issue}/agent_runs/{agent_run}
{"status": "working" | "needs_input" | "done" | "failed", "message": "…"}
```

The optional `message` can contain up to 255 characters. Longer messages return HTTP 422.

`done` and `failed` revoke the token. If the workflow ends without a report, the run becomes done when the workflow succeeded and failed otherwise.

## Limits

- Only people with write access to issues start agents. A bot, or a token acting for an agent, assigning a task starts nothing, so agents cannot start each other in a loop.
- Agents must be bot accounts. Cearta never makes a token for a person this way.
- Actions must be enabled in the repository. Webhook delivery is not available.

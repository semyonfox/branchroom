"""Seed the disposable rehearsal through Cearta's own REST and MCP endpoints."""

import base64
import http.client
import io
import json
import secrets
import zipfile
from datetime import datetime, timedelta
from pathlib import Path

README = """# Training planner

Plan up to three pool sessions for the week. The printable sheet works offline.

## Get the planner

1. Choose **View downloads** and download **training-planner-1.0.zip**.
2. Unzip the folder and open **weekly-plan.html** in a browser.
3. Enter your sessions. Print the sheet or save it as a PDF before closing it.

## Development

The planner is a single HTML file. The next change adds a weekly attendance
report for coaches. Follow [the request](/harbour/training-planner/issues/1) to see the review.
"""

CHANGES = [
    (
        "sessions",
        "Count completed training sessions",
        "Only count sessions that took place. A cancelled session should never lower attendance.",
        """export type Session = {
  cancelled: boolean;
  present: boolean;
};

export function completed(week: Session[]) {
  return week.filter(session => !session.cancelled);
}
""",
    ),
    (
        "attendance",
        "Calculate weekly attendance",
        "Show a percentage for weeks with training. Leave the rate empty when the pool was closed.",
        """import {completed, type Session} from './sessions';

export function attendance(week: Session[]) {
  const sessions = completed(week);
  if (!sessions.length) return null;

  const attended = sessions.filter(session => session.present);
  return Math.round(100 * attended.length / sessions.length);
}
""",
    ),
    (
        "report",
        "WIP: Show the rate in the coach report",
        "Check the wording for weeks without sessions before merging this last change.",
        """import {attendance} from './attendance';
import type {Session} from './sessions';

export function weeklyReport(week: Session[]) {
  const rate = attendance(week);
  return rate === null ? 'No sessions' : rate + '% attendance';
}
""",
    ),
]


def seed(host, port, password, contributor):
    owner, repo = "harbour", "training-planner"
    project = f"/{owner}/{repo}"
    api = "/api/v1/repos" + project
    environment = api + "/environments/staging"
    tokens = "/api/v1/users/rowan/tokens"
    human = "Basic " + base64.b64encode(f"{owner}:{password}".encode()).decode()
    writer = "Basic " + base64.b64encode(f"rowan:{contributor}".encode()).decode()

    def request(method, path, body=None, auth=human, expected=(200, 201, 204)):
        headers = {"Content-Type": "application/json", "Authorization": auth}
        if path == "/api/mcp":
            headers.update({"Accept": "application/json, text/event-stream", "MCP-Protocol-Version": "2025-06-18"})
        if isinstance(body, bytes):
            headers["Content-Type"] = "application/zip"
        elif body is not None:
            body = json.dumps(body)
        conn = http.client.HTTPConnection(host, port, timeout=30)
        try:
            conn.request(method, path, body, headers)
            response = conn.getresponse()
            if response.status not in expected:
                raise SystemExit(f"Demo stopped at {method} {path} (HTTP {response.status}).")
            data = response.read()
            return json.loads(data) if data and 200 <= response.status < 300 else None
        finally:
            conn.close()

    created = request(
        "POST",
        "/api/v1/user/repos",
        {
            "name": repo,
            "private": True,
            "auto_init": False,
            "default_branch": "main",
            "description": "Training sessions and weekly attendance for Harbour Swim Club. Fictional demo.",
        },
    )
    if not created["private"]:
        raise SystemExit("The demo needs a private repository.")
    planner = Path(__file__).with_name("weekly-plan.html").read_bytes()
    request(
        "POST",
        api + "/contents",
        {
            "branch": "main",
            "message": "Add the printable weekly plan",
            "files": [
                {"operation": "create", "path": name, "content": base64.b64encode(data).decode()}
                for name, data in [("README.md", README.encode()), ("weekly-plan.html", planner)]
            ],
        },
    )
    release = request(
        "POST",
        api + "/releases",
        {
            "name": "Weekly plan 1.0",
            "tag_name": "v1.0.0",
            "target_commitish": "main",
            "body": "Unzip **training-planner-1.0.zip** and open **weekly-plan.html** in a browser. "
            "Print your plan or save it as a PDF before closing the page.",
            "draft": True,
        },
    )
    archive = io.BytesIO()
    with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as package:
        package.writestr("weekly-plan.html", planner)
    request("POST", f"{api}/releases/{release['id']}/assets?name=training-planner-1.0.zip", archive.getvalue())
    # publish after the upload, an immutable release takes no more files
    request("PATCH", f"{api}/releases/{release['id']}", {"draft": False})
    request("PUT", api + "/collaborators/rowan", {"permission": "write"})
    request(
        "POST",
        api + "/branch_protections",
        {
            "rule_name": "main",
            "enable_push": False,
            "required_approvals": 1,
            "dismiss_stale_approvals": True,
            "block_admin_merge_override": True,
        },
    )
    request("PUT", environment, {"require_approval": True, "branches": ["main"], "pull_access": "write"})
    marker = secrets.token_urlsafe(32)
    request("PATCH", environment + "/values", {"set": {"REPORT_SIGNING_KEY": marker}})
    if request("GET", environment + "/values", auth=writer)["values"]["REPORT_SIGNING_KEY"] != marker:
        raise SystemExit("The contributor could not read back the example value.")

    grant = request(
        "POST",
        tokens,
        {
            "name": "pace-demo",
            "scopes": ["write:repository", "write:issue"],
            "repositories": [f"{owner}/{repo}"],
            "agent_identity": {"agent": "Pace", "harness": "Demo script"},
            "expires_at": (datetime.now().astimezone() + timedelta(minutes=10)).isoformat(),
        },
        auth=writer,
    )
    agent = "Bearer " + grant["sha1"]
    scope = {"owner": owner, "repo": repo}

    def tool(name, arguments):
        response = request(
            "POST",
            "/api/mcp",
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {"name": name, "arguments": arguments},
            },
            auth=agent,
        )
        result = response.get("result")
        if not result or result.get("isError"):
            raise SystemExit(f"Demo stopped during the {name} MCP request.")
        return result["content"][0]["text"]

    try:
        rules = tool("environments", scope)
        if marker in rules or "REPORT_SIGNING_KEY" not in rules:
            raise SystemExit("The agent environment listing failed its privacy check.")
        request("GET", environment + "/values", auth=agent, expected=(403,))
        task = request(
            "POST",
            api + "/issues",
            {
                "title": "Show weekly attendance to coaches",
                "issue_type": "feature",
                "priority": 3,
                "body": "Give coaches a weekly attendance rate for each swimmer. Exclude cancelled sessions. "
                "If there was no training, show “No sessions” instead of 0%.",
            },
        )
        base, pulls = "main", []
        for suffix, title, body, code in CHANGES:
            head = f"feature/{task['number']}-{suffix}"
            tool(
                "commit_files",
                {
                    **scope,
                    "message": title,
                    "branch": base,
                    "new_branch": head,
                    "files": [{"operation": "create", "path": f"src/{suffix}.ts", "content": code}],
                },
            )
            change = json.loads(tool("create_pr", {**scope, "base": base, "head": head, "title": title, "body": body}))
            pulls.append(change["number"])
            base = head

        plan = json.loads(tool("read_pr", {**scope, "index": pulls[1], "stack_only": True}))
        if (
            plan.get("partial")
            or [row["index"] for row in plan["layers"]] != pulls
            or "approvals_missing" not in plan["layers"][0]["blockers"]
            or plan.get("next") != {"action": "review", "index": pulls[0], "base": "main"}
        ):
            raise SystemExit("Cearta could not confirm the expected review order.")
    finally:
        request("DELETE", f"{tokens}/{grant['id']}", auth=writer)

    request("GET", api, auth=agent, expected=(401, 403, 404))
    return f"{project}/issues/{task['number']}", f"{project}/pulls/{pulls[1]}/stack"

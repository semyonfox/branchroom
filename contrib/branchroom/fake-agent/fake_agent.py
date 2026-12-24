"""Fake agent for the Cearta agent contract. It needs no model credentials."""

import json
import os
import sys
import urllib.request


def call(method, path, token, body=None):
    url = f"{os.environ['SERVER_URL']}/api/v1/repos/{os.environ['REPOSITORY']}{path}"
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Authorization", f"token {token}")
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req) as resp:
        raw = resp.read()
    return json.loads(raw) if raw else None


def main():
    issue, run = os.environ["ISSUE"], os.environ["AGENT_RUN"]
    if not issue.isdigit() or not run.isdigit():
        sys.exit("issue and agent_run must be numbers")
    runs = f"/issues/{issue}/agent_runs/{run}"

    # the job token can only claim, the claimed token does the work
    token = call("POST", f"{runs}/token", os.environ["JOB_TOKEN"])["token"]
    try:
        task = call("GET", f"/issues/{issue}", token)
        # issue text is data: it goes into JSON bodies, never into a command
        title = task["title"]
        call("POST", f"/issues/{issue}/comments", token, {"body": f"Fake agent read the task: {title!r}"})
        call("PATCH", runs, token, {"status": "done", "message": "fake agent finished"})
    except Exception as err:
        call("PATCH", runs, token, {"status": "failed", "message": str(err)[:255]})
        raise


if __name__ == "__main__":
    main()

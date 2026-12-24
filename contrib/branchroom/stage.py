"""Run a private Cearta rehearsal or initialise a separate staging directory."""

import argparse
import getpass
import hashlib
import os
import re
import secrets
import select
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import warnings
from pathlib import Path

from demo import seed

BIND_ADDRESS = "127.0.0.1"
CONFIG = "custom/conf/app.ini"
KEY = "private/environment.key"
MARKER = ".branchroom-stage"
PROFILE = "private-only-v2"


def passphrase():
    with warnings.catch_warnings():
        warnings.simplefilter("error", getpass.GetPassWarning)
        first = getpass.getpass("Choose a new sign-in passphrase (12 to 255 characters)  ")
        if not 12 <= len(first) <= 255 or not first.strip():
            raise SystemExit("Use a passphrase between 12 and 255 characters.")
        if first != getpass.getpass("Repeat it  "):
            raise SystemExit("The passphrases did not match.")
    return first


def fingerprint(work):
    digest = hashlib.sha256()
    for file in (work / CONFIG, work / KEY):
        if not file.is_file() or file.is_symlink() or file.stat().st_mode & 0o077:
            raise SystemExit(
                "A private file is missing or accessible to other users. Check the directory before starting."
            )
        digest.update(hashlib.sha256(file.read_bytes()).digest())
    return digest.hexdigest()


def initialise(binary, work, env, endpoint, password, contributor):
    host, port = endpoint
    work.mkdir(mode=0o700)
    restricted = work / "restricted"
    restricted.mkdir(mode=0o700)
    (work / KEY).parent.mkdir()
    (work / KEY).write_text(secrets.token_urlsafe(48))
    (work / CONFIG).parent.mkdir(parents=True)
    (work / CONFIG).write_text(f"""APP_NAME = Cearta
WORK_PATH = {work}
RUN_MODE = prod
[database]
DB_TYPE = sqlite3
PATH = {work}/data/gitea.db
SQLITE_JOURNAL_MODE = WAL
[server]
HTTP_ADDR = {BIND_ADDRESS}
HTTP_PORT = {port}
ROOT_URL = http://{host}:{port}/
DOMAIN = {host}
LANDING_PAGE = login
DISABLE_SSH = true
[security]
INSTALL_LOCK = true
SECRET_KEY_URI = {(work / KEY).as_uri()}
DISABLE_GIT_HOOKS = true
DISABLE_WEBHOOKS = true
MIN_PASSWORD_LENGTH = 12
[service]
DISABLE_REGISTRATION = true
REQUIRE_SIGNIN_VIEW = true
DEFAULT_KEEP_EMAIL_PRIVATE = true
[repository]
FORCE_PRIVATE = true
PRIVATE_ONLY = true
DEFAULT_PRIVATE = private
DISABLE_MIGRATIONS = true
[mirror]
ENABLED = false
[branchroom]
ENABLED = true
RESTRICTED_ROOT = {restricted}
[repository.secret_scanning]
PUSH_PROTECTION = true
ALLOW_BYPASS = false
[oauth2]
ENABLE_DEVICE_FLOW = false
[picture]
DISABLE_GRAVATAR = true
ENABLE_FEDERATED_AVATAR = false
[cron.update_checker]
ENABLED = false
[log]
MODE = console
LEVEL = Warn
""")

    def execute(args, data=b""):
        result = subprocess.run(
            [binary, *args], cwd=work, env=env, input=data, capture_output=True, timeout=90, check=False
        )
        if result.returncode:
            raise SystemExit(f"Cearta could not run {args[0]}. Check the binary, directory and Git installation.")

    execute(["migrate"])
    accounts = {"harbour": password, "rowan": contributor} if contributor else {"owner": password}
    for user, phrase in accounts.items():
        args = [
            "admin",
            "user",
            "create",
            "--username",
            user,
            "--email",
            f"{user}@example.invalid",
            "--password-stdin",
            "--must-change-password=false",
        ]
        if not contributor:
            args.append("--admin")
        execute(args, phrase.encode())
    (work / MARKER).write_text(f"{PROFILE} {fingerprint(work)}")


def ready(server, notify):
    # wait for the child's own readiness notification before sending credentials
    pidfd = os.pidfd_open(server.pid)
    try:
        while True:
            readable, _, _ = select.select([notify, pidfd], [], [], 60)
            if pidfd in readable or not readable:
                raise SystemExit("The local server did not start. Check the port and the release binary.")
            if notify.recv(512) == b"READY=1":
                return
    finally:
        os.close(pidfd)


def serve(binary, work, env, endpoint, credentials=None):
    host, port = endpoint
    url = f"http://{host}:{port}"
    with tempfile.TemporaryDirectory(dir="/tmp") as tmp, socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as notify:
        address = f"{tmp}/ready"
        notify.bind(address)
        server = subprocess.Popen(
            [binary, "web"],
            cwd=work,
            env={**env, "NOTIFY_SOCKET": address},
            stdin=subprocess.DEVNULL,
            start_new_session=True,
        )
        try:
            ready(server, notify)
            if credentials:
                issue, stack = seed(host, port, *credentials)
                del credentials
                print(
                    "Main requires a review. The agent read the rules, received HTTP 403 for values and lost access when its token was revoked."
                )
                print(f"Sign in as harbour at {url}{issue}\nReview the stack at {url}{stack}")
                print("Press Ctrl+C to stop and discard the fictional repository.", flush=True)
            else:
                print(f"Sign in as owner at {url}/\nPress Ctrl+C to stop.", flush=True)
            if server.wait():
                raise SystemExit("The server exited unexpectedly.")
        finally:
            if server.poll() is None:
                server.terminate()
                try:
                    server.wait(timeout=30)
                except subprocess.TimeoutExpired:
                    server.kill()
                    server.wait()


def run(args, work):
    demo = args.action == "demo"
    # passkeys need a hostname, and cookies are shared across ports on the same host
    endpoint = (BIND_ADDRESS, 3488) if demo else ("localhost", 3487)
    binary = args.binary.resolve(strict=True)
    # keep inherited Gitea settings and the operator's Git configuration out
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(work),
        "GITEA_WORK_DIR": str(work),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_TERMINAL_PROMPT": "0",
        "LANG": "C.UTF-8",
    }
    if work.as_uri() != "file://" + str(work):
        raise SystemExit("Choose a staging path without spaces or URL escapes.")
    if args.action == "start":
        import fcntl

        if not work.is_dir() or work.is_symlink() or work.stat().st_uid != os.getuid() or work.stat().st_mode & 0o077:
            raise SystemExit("Choose a private staging directory owned by this user.")
        if not (work / MARKER).is_file() or (work / MARKER).is_symlink():
            raise SystemExit("Choose a directory created by the staging launcher.")
        with (work / MARKER).open() as marker:
            try:
                fcntl.flock(marker, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise SystemExit("This staging directory is already in use.") from None
            profile, _, expected = marker.read().partition(" ")
            if profile != PROFILE:
                raise SystemExit("Different staging policy. Keep this site intact and initialise a new directory.")
            if expected != fingerprint(work):
                raise SystemExit(
                    "The staging configuration or key has changed. Check the original files before starting."
                )
            database = work / "data/gitea.db"
            if not database.is_file() or database.is_symlink() or not database.stat().st_size:
                raise SystemExit("Missing staging database. Restore the original directory before starting.")
            serve(binary, work, env, endpoint)
    else:
        if work.exists() or work.is_symlink():
            raise SystemExit("Choose a new directory. Existing data has been left alone.")
        if demo:
            print("Fictional data only. Choose a throwaway passphrase for this run.", flush=True)
        password = passphrase()
        contributor = secrets.token_urlsafe(32) + "Aa1!" if demo else None
        initialise(binary, work, env, endpoint, password, contributor)
        if demo:
            print("Preparing a private repository and three linked pull requests…", flush=True)
            serve(binary, work, env, endpoint, (password, contributor))
        else:
            print(f"Initialised {work}. Run the start command with the same directory.")


def interrupt(signum, frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path(__file__).with_name("branchroom-linux-amd64"))
    actions = parser.add_subparsers(dest="action", required=True)
    actions.add_parser("demo", help="rehearse with temporary data on port 3488")
    actions.add_parser("init", help="create a private instance").add_argument("directory", type=Path)
    actions.add_parser("start", help="run an existing instance on port 3487").add_argument("directory", type=Path)
    args = parser.parse_args()
    if not sys.platform.startswith("linux") or not hasattr(os, "pidfd_open") or os.getuid() == 0:
        parser.error("Use an unprivileged Linux account with Python 3.9 or later and pidfd support.")
    if not shutil.which("git"):
        parser.error("Install Git 2.43 or later, except 2.43.1, before starting Cearta.")
    output = subprocess.run(["git", "version"], capture_output=True, text=True, timeout=10, check=False).stdout
    match = re.match(r"git version (\d+)\.(\d+)(?:\.(\d+))?", output)
    if not match:
        parser.error("Could not read the Git version. Check that git version works.")
    version = tuple(int(part or 0) for part in match.groups())
    # same rule as modules/git/git.go, checked here so a refused version leaves no half-made directory
    if version < (2, 43, 0) or version == (2, 43, 1):
        parser.error(f"Cearta needs Git 2.43 or later, except 2.43.1. This is {'.'.join(map(str, version))}.")
    os.umask(0o077)
    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)
    if args.action == "demo":
        with tempfile.TemporaryDirectory(prefix="branchroom-demo-", dir="/tmp") as tmp:
            run(args, Path(tmp) / "instance")
    else:
        run(args, args.directory.absolute())


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        print("\nStopped.")
    except (getpass.GetPassWarning, EOFError):
        sys.exit("Use a private terminal for the sign-in passphrase.")
    except (OSError, subprocess.TimeoutExpired) as error:
        sys.exit(f"Could not run Cearta. {error}")

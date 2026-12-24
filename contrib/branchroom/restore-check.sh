#!/usr/bin/env bash
# Proves that a backup restores. It unpacks the archive into a new scratch directory, starts a separate site from it
# on 127.0.0.1 and checks the data. The running site and its database are never touched, and the scratch site sends
# no mail, webhooks or mirror pushes. It needs a dump for SQLite, on PostgreSQL or MySQL make one with --database sqlite3.
# usage: GITEA=./gitea [STATUS_DIR=DIR] [SCRATCH_PARENT=/tmp] [KEY_FILE=FILE] [PORT=3399] restore-check.sh ARCHIVE
# KEY_FILE holds SECRET_KEY when app.ini in the archive does not. Needs curl, git, python3, sqlite3, and unzip for zip archives.
set -euo pipefail
umask 077
if [ $# != 1 ]; then sed -n '2,6s/^# //p' "$0" >&2; exit 2; fi
if [ "$(id -u)" = 0 ]; then echo "run this as an ordinary user, the server does not start as root" >&2; exit 2; fi
HERE=$(dirname "$(readlink -f "$0")")

# The part that runs the restored site. It gets its own network with only a loopback where the system allows that.
# The checks before and after it stay outside, since system folders look foreign-owned from in there
if [ -n "${RESTORE_CHECK_SITE:-}" ]; then
  S=$RESTORE_CHECK_SITE SITE=http://127.0.0.1:$PORT PID=""
  trap '[ -z "$PID" ] || { kill "$PID" 2>/dev/null || true; wait "$PID" 2>/dev/null || true; }' EXIT
  step() { echo "$1" > "$S/step"; }
  step "port $PORT is in use, set PORT to a free one"
  [ "$RESTORE_CHECK_NETWORK" != own ] || ip link set lo up
  if curl -s -o /dev/null --max-time 2 "$SITE"; then exit 1; fi

  step "the restored site does not start"
  "$GITEA" web --config "$INI" > "$S/log/stdout.log" 2>&1 &
  PID=$!
  UP=""
  for _ in $(seq "${START_SECONDS:-120}"); do
    if curl -fsS --max-time 5 "$SITE/api/healthz" >/dev/null 2>&1; then UP=1; break; fi
    kill -0 "$PID" 2>/dev/null || break
    sleep 1
  done
  [ -n "$UP" ] || { tail -n 5 "$S/log/stdout.log" >&2; grep -hF '[F]' "$S"/log/gitea.log >&2 || true; exit 1; }
  echo "PASS: the restored site starts and answers"

  step "a repository cannot be cloned from the restored site"
  CHECKER=restore-check-$RANDOM$RANDOM
  PASSWORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')-Aa1
  "$GITEA" admin user create --config "$INI" --username "$CHECKER" --password "$PASSWORD" --email "$CHECKER@example.invalid" --admin --must-change-password=false >> "$S/log/stdout.log" 2>&1
  printf 'machine 127.0.0.1 login %s password %s\n' "$CHECKER" "$PASSWORD" > "$S/.netrc"
  CLONED=0
  while IFS='|' read -r repo branch; do
    git clone -q --bare "$SITE/$repo.git" "$S/clone-$CLONED"
    [ "$(git -C "$S/clone-$CLONED" rev-parse "refs/heads/$branch")" = "$(git -C "$S/repos/$repo.git" -c safe.directory='*' rev-parse "refs/heads/$branch")" ]
    CLONED=$((CLONED + 1))
  done < "$S/clone-list"
  echo "PASS: $CLONED repositories clone from the restored site"
  exit 0
fi

# shellcheck source=contrib/branchroom/scratch.sh
. "$HERE/scratch.sh"
ARCHIVE=$1
GITEA=$(command -v "${GITEA:-./gitea}") && GITEA=$(readlink -f "$GITEA")
export PORT=${PORT:-3399}
S="" STEP="could not start" DONE=""

finish() {
  local rc=$?
  [ -z "$S" ] || remove_scratch "$S"
  if [ -n "${STATUS_DIR:-}" ]; then
    if [ "$rc" = 0 ]; then "$HERE/ops-status.sh" "$STATUS_DIR" restore ok "$DONE"; else "$HERE/ops-status.sh" "$STATUS_DIR" restore failed "$STEP"; fi
  fi
  [ "$rc" = 0 ] || echo "RESTORE CHECK FAILED: $STEP" >&2
}
trap finish EXIT
trap 'exit 130' INT TERM
step() { STEP=$1; }
pass() { echo "PASS: $1"; }
fail() { STEP=$1; exit 1; }

step "a needed program is missing"
[ -x "$GITEA" ]
for tool in curl git python3 sqlite3; do command -v "$tool" >/dev/null || fail "$tool is not installed"; done
S=$(make_scratch "${SCRATCH_PARENT:-/tmp}")
export HOME=$S GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
mkdir "$S/unpacked"

step "the archive cannot be unpacked"
[ -r "$ARCHIVE" ] || fail "the archive cannot be read"
case $ARCHIVE in
  *.zip)
    unzip -tqq "$ARCHIVE" >/dev/null || fail "the archive is damaged"
    unzip -q "$ARCHIVE" -d "$S/unpacked" </dev/null # a full disk would make it ask
    ;;
  *) tar -xpf "$ARCHIVE" -C "$S/unpacked" ;;
esac
U=$S/unpacked
for member in app.ini gitea-db.sql; do [ -s "$U/$member" ] || fail "$member is not in the archive"; done
pass "the archive is complete"

step "the database cannot be loaded"
mkdir -p "$S/data" "$S/repos" "$S/custom/conf" "$S/log"
[ ! -d "$U/data" ] || cp -a "$U/data/." "$S/data/"
[ ! -d "$U/repos" ] || cp -a "$U/repos/." "$S/repos/"
if [ -d "$U/branchroom" ]; then mv "$U/branchroom" "$S/restricted"; else mkdir -m 700 "$S/restricted"; fi
DB=$S/data/restored.db
rm -f -- "$DB" "$DB-wal" "$DB-shm"
python3 "$HERE/load-dump.py" "$U/gitea-db.sql" "$DB" 2> "$S/log/sqlite.log" ||
  { head -3 "$S/log/sqlite.log" | cut -c1-200 >&2; fail "the database cannot be loaded, the dump is damaged or not for SQLite"; }
[ "$(sqlite3 "$DB" 'PRAGMA integrity_check')" = ok ] || fail "the restored database is damaged"
query() { sqlite3 "$DB" "$1"; }
PEOPLE=$(query "SELECT count(*) FROM user WHERE type = 0")
REPOS=$(query "SELECT count(*) FROM repository WHERE status = 0")
ISSUES=$(query "SELECT count(*) FROM issue")
[ "$PEOPLE" -gt 0 ] || fail "the restored database has no people in it"
pass "the database loads with $PEOPLE people, $REPOS repositories, $ISSUES issues and pull requests"

step "files are missing"
MISSING=0
while IFS= read -r repo; do
  [ -f "$S/repos/$repo.git/HEAD" ] || { MISSING=$((MISSING + 1)); echo "missing: $repo" >&2; }
done < <(query "SELECT lower(owner_name) || '/' || lower_name FROM repository WHERE status = 0")
[ "$MISSING" = 0 ] || fail "$MISSING repositories are in the database but not in the archive"
while IFS= read -r uuid; do
  [ -f "$S/data/attachments/${uuid:0:1}/${uuid:1:1}/$uuid" ] || MISSING=$((MISSING + 1))
done < <(query "SELECT uuid FROM attachment")
[ "$MISSING" = 0 ] || fail "$MISSING attachments are in the database but not in the archive"
while IFS= read -r oid; do
  [ -f "$S/data/lfs/${oid:0:2}/${oid:2:2}/${oid:4}" ] || MISSING=$((MISSING + 1))
done < <(query "SELECT DISTINCT oid FROM lfs_meta_object")
[ "$MISSING" = 0 ] || fail "$MISSING LFS files are in the database but not in the archive"
while IFS= read -r hash; do
  [ -f "$S/data/packages/${hash:0:2}/${hash:2:2}/$hash" ] || MISSING=$((MISSING + 1))
done < <(query "SELECT hash_sha256 FROM package_blob")
[ "$MISSING" = 0 ] || fail "$MISSING package files are in the database but not in the archive"
pass "every repository, attachment, LFS and package file is there"

step "a repository is damaged"
CHECKED=0
while IFS= read -r repo; do
  git -C "$S/repos/$repo.git" -c safe.directory='*' fsck --connectivity-only --no-dangling >/dev/null 2>> "$S/log/fsck.log" || fail "$repo is damaged"
  CHECKED=$((CHECKED + 1))
done < <(query "SELECT lower(owner_name) || '/' || lower_name FROM repository WHERE status = 0 AND is_empty = 0 ORDER BY updated_unix DESC LIMIT 20")
pass "git finds no damage in the $CHECKED most recently used repositories"

step "the scratch site cannot be set up"
# queued deliveries would otherwise go out again where no separate network is possible
query "UPDATE webhook SET is_active = 0; UPDATE hook_task SET is_delivered = 1"
if [ -n "${KEY_FILE:-}" ]; then
  KEY_LINE="SECRET_KEY_URI = file:$(realpath -e -- "$KEY_FILE")"
else
  KEY_LINE=$(grep -m1 -E '^[[:space:]]*SECRET_KEY[[:space:]]*=' "$U/app.ini" || true)
fi
INI=$S/custom/conf/app.ini
cat > "$INI" <<CONF
RUN_MODE = prod
WORK_PATH = $S
[database]
DB_TYPE = sqlite3
PATH = $DB
[server]
PROTOCOL = http
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $PORT
ROOT_URL = http://127.0.0.1:$PORT/
APP_DATA_PATH = $S/data
DISABLE_SSH = true
START_SSH_SERVER = false
SSH_ROOT_PATH = $S/ssh
SSH_CREATE_AUTHORIZED_KEYS_FILE = false
SSH_CREATE_AUTHORIZED_PRINCIPALS_FILE = false
LFS_START_SERVER = true
OFFLINE_MODE = true
[repository]
ROOT = $S/repos
[indexer]
ISSUE_INDEXER_TYPE = db
REPO_INDEXER_ENABLED = false
[queue]
TYPE = channel
[mailer]
ENABLED = false
[mirror]
ENABLED = false
[actions]
ENABLED = false
[cron.sync_external_users]
ENABLED = false
[cron.update_checker]
ENABLED = false
[log]
MODE = file
LEVEL = Warn
ROOT_PATH = $S/log
[branchroom]
ENABLED = true
RESTRICTED_ROOT = $S/restricted
[security]
INSTALL_LOCK = true
$KEY_LINE
CONF
export GITEA_WORK_DIR=$S GITEA_CUSTOM=$S/custom
unset KEY_LINE
query "SELECT lower(owner_name) || '/' || lower_name, default_branch FROM repository WHERE status = 0 AND is_empty = 0 ORDER BY updated_unix DESC LIMIT 3" > "$S/clone-list"

ISOLATE=(unshare --map-current-user --keep-caps --net)
export RESTORE_CHECK_NETWORK=own
if ! "${ISOLATE[@]}" ip link set lo up 2>/dev/null; then
  echo "note: this system does not allow a separate network, so only the settings keep the scratch site quiet"
  ISOLATE=() RESTORE_CHECK_NETWORK=shared
fi
RESTORE_CHECK_SITE=$S INI=$INI GITEA=$GITEA "${ISOLATE[@]}" "$0" "$ARCHIVE" || fail "$(cat "$S/step")"

step "private workspaces do not pass their check"
doctor() { "$GITEA" doctor check --config "$INI" --log-file "$S/log/doctor.log" "$@" > "$S/log/doctor.out" 2>&1; grep -q '^OK' "$S/log/doctor.out"; }
doctor --run branchroom --fix || true # the hooks point at the old location
doctor --run branchroom || { grep -E '\[[WE]\]' "$S/log/doctor.out" | head -5 >&2; exit 1; }
pass "private workspaces and their audit chains are intact"

step "the stored secrets cannot be opened, SECRET_KEY is missing or not the right one"
doctor --run stored-secrets || exit 1
pass "SECRET_KEY opens the stored secrets"

DONE="$(basename "$ARCHIVE"): $REPOS repositories, $PEOPLE people"
echo "RESTORE OK: $DONE"

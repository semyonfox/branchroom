#!/usr/bin/env bash
# Cearta backup and restore drill on throwaway instances. It provisions a workspace and
# pushes on instance A, backs up with gitea dump --branchroom-stores, deletes A, restores to
# instance B at different paths, repairs hooks with gitea doctor and clones the work back.
# restore-check.sh then has to pass on the same backup, and fail on a damaged one and on a wrong key.
# DRILL_DIR is the directory the scratch directory is made in, /tmp unless set.
# Needs curl, git, python3, sqlite3 and unzip, and free ports 3301 and 3302.
# usage: GITEA=./gitea contrib/branchroom/restore-drill.sh
set -euo pipefail
umask 077
GITEA=$(readlink -f "${GITEA:-./gitea}")
HERE=$(dirname "$(readlink -f "$0")")
# shellcheck source=contrib/branchroom/scratch.sh
. "$HERE/scratch.sh"
D=$(make_scratch "${DRILL_DIR:-/tmp}")
cleanup() {
  local rc=$?
  for p in "$D"/*/pid; do [ -f "$p" ] && kill "$(cat "$p")" 2>/dev/null || true; done
  if [ "$rc" = 0 ]; then cd / && remove_scratch "$D"; else echo "DRILL FAILED, logs are in $D"; fi
}
trap cleanup EXIT
KEY=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
USER_NAME=drill
PASS='Dr1ll-pass-12345'
step() { echo "== $*"; }

write_ini() {
  mkdir -p "$1/custom/conf" "$1/log"
  [ -d "$1/restricted" ] || mkdir -m 0700 "$1/restricted"
  cat > "$1/custom/conf/app.ini" <<EOF
[database]
DB_TYPE = sqlite3
PATH = $1/data/gitea.db
SQLITE_JOURNAL_MODE = WAL
[server]
HTTP_PORT = $2
ROOT_URL = http://localhost:$2/
SSH_ROOT_PATH = $1/ssh
SSH_CREATE_AUTHORIZED_KEYS_FILE = false
SSH_CREATE_AUTHORIZED_PRINCIPALS_FILE = false
[repository]
ROOT = $1/repos
[security]
INSTALL_LOCK = true
SECRET_KEY = $KEY
[log]
MODE = file
LEVEL = Warn
ROOT_PATH = $1/log
[branchroom]
ENABLED = true
RESTRICTED_ROOT = $1/restricted
EOF
}

start() {
  GITEA_WORK_DIR=$1 "$GITEA" web --config "$1/custom/conf/app.ini" > "$1/log/stdout.log" 2>&1 &
  echo $! > "$1/pid"
  for _ in $(seq 60); do curl -fsS "http://localhost:$2/api/healthz" >/dev/null 2>&1 && return 0; sleep 1; done
  cat "$1/log/stdout.log"; return 1
}

stop() { kill "$(cat "$1/pid")"; wait "$(cat "$1/pid")" 2>/dev/null || true; }

form() {
  local port=$1 path=$2; shift 2
  curl -s -o /dev/null -w '%{http_code}' -b "$D/jar" -c "$D/jar" -X POST "http://localhost:$port$path" "$@"
}

login() { rm -f "$D/jar"; form "$1" /user/login -d user_name=$USER_NAME -d "password=$PASS" >/dev/null; }

clone_url() {
  curl -s -b "$D/jar" "http://localhost:$1/$USER_NAME/secret/-/branchroom" | grep -o 'id="branchroom-source-clone-0" value="[^"]*"' | sed 's/.*value="//;s/"$//;s/&amp;/\&/g'
}

with_creds() { echo "$1" | sed "s#http://#http://$USER_NAME:$PASS@#"; }

A=$D/a; B=$D/b
step "instance A"
write_ini "$A" 3301
start "$A" 3301
GITEA_WORK_DIR=$A "$GITEA" admin user create --config "$A/custom/conf/app.ini" --username $USER_NAME --password "$PASS" --email drill@example.invalid --admin --must-change-password=false >/dev/null
curl -fsS -u "$USER_NAME:$PASS" -H 'Content-Type: application/json' -d '{"name":"secret","auto_init":true}' http://localhost:3301/api/v1/user/repos >/dev/null
curl -fsS -u "$USER_NAME:$PASS" -H 'Content-Type: application/json' -X PUT -d '{"data":"drill-value"}' "http://localhost:3301/api/v1/repos/$USER_NAME/secret/actions/secrets/DRILL" >/dev/null
login 3301
S=/$USER_NAME/secret/settings/branchroom
[ "$(form 3301 "$S" -d name=embargo)" = 303 ]
SCOPE=$(curl -s -b "$D/jar" "http://localhost:3301$S" | grep -o 'name="scope_id" value="[0-9]*"' | head -1 | sed 's/.*value="\([0-9]*\)"/\1/')
[ -n "$SCOPE" ]
[ "$(form 3301 "$S/workspaces" -d scope_id="$SCOPE")" = 303 ]
[ "$(form 3301 "$S/source-grants" -d scope_id="$SCOPE" -d username=$USER_NAME)" = 303 ]
[ "$(form 3301 "$S/source-write-grants" -d scope_id="$SCOPE" -d username=$USER_NAME)" = 303 ]
URL_A=$(clone_url 3301)
echo "clone URL on A: ${URL_A%/*}/<route-key>.git"
git clone -q "$(with_creds "$URL_A")" "$D/work"
cd "$D/work"
git config user.name drill && git config user.email drill@example.invalid
echo "restricted marker $(date +%s)" > MARKER
head -c $((20 << 20)) /dev/urandom > big.bin
git add MARKER big.bin && git commit -qm 'restricted change with a 20 MiB file'
git push -q origin HEAD:refs/heads/branchroom/drill
echo "PASS: 20 MiB push through the gateway"
head -c $((40 << 20)) /dev/urandom > huge.bin
git add huge.bin && git commit -qm 'too large'
if git push origin HEAD:refs/heads/branchroom/too-large > "$D/oversize.log" 2>&1; then echo "FAIL: 40 MiB push was accepted"; exit 1; fi
grep -q 413 "$D/oversize.log" && echo "PASS: 40 MiB push refused with 413"
git reset -q --hard HEAD~1
MARKER=$(cat MARKER)
cd "$D"

step "backup: stop A, gitea dump --branchroom-stores, delete A"
stop "$A"
GITEA_WORK_DIR=$A "$GITEA" dump --config "$A/custom/conf/app.ini" --database sqlite3 --branchroom-stores --file "$D/dump.zip" >/dev/null 2>&1
STORES=$(unzip -l "$D/dump.zip" | grep -c 'branchroom/[0-9a-f-]*\.git/$')
[ "$STORES" -ge 1 ] && [ "$(stat -c %a "$D/dump.zip")" = 600 ]
echo "PASS: dump holds $STORES store(s) and is mode 600"
GITEA_WORK_DIR=$A "$GITEA" dump --config "$A/custom/conf/app.ini" --database sqlite3 --file "$D/plain.zip" >/dev/null 2>&1
if grep -qE ' (branchroom|restricted)/' <<< "$(unzip -l "$D/plain.zip")"; then echo "FAIL: dump without the flag contains restricted stores"; exit 1; fi
echo "PASS: dump without --branchroom-stores leaves them out"
if grep -qE 'gitea\.db-(wal|shm|journal)$' <<< "$(unzip -l "$D/dump.zip")"; then echo "FAIL: dump contains SQLite's working files"; exit 1; fi
echo "PASS: dump leaves SQLite's working files out"
CONFIG=$A/custom/conf/app.ini GITEA_WORK_DIR=$A GITEA=$GITEA STATUS_DIR=$A/data/ops-status "$HERE/backup.sh" "$D" --branchroom-stores >/dev/null
grep -q '"ok":true' "$A/data/ops-status/backup.json" && echo "PASS: backup.sh writes a checked archive and its result"
if CONFIG=$A/custom/conf/app.ini GITEA_WORK_DIR=$A GITEA=$GITEA STATUS_DIR=$A/data/ops-status "$HERE/backup.sh" "$D" 2>/dev/null; then echo "FAIL: backup.sh accepted a backup without the private workspaces"; exit 1; fi
grep -q '"ok":false' "$A/data/ops-status/backup.json" && echo "PASS: backup.sh refuses to leave private workspaces out"
rm -rf "$A"

step "restore into B at different paths"
mkdir -p "$B/unpacked" && unzip -q "$D/dump.zip" -d "$B/unpacked"
mkdir -p "$B/data" "$B/repos"
cp -a "$B/unpacked/data/." "$B/data/"
cp -a "$B/unpacked/repos/." "$B/repos/"
mv "$B/unpacked/branchroom" "$B/restricted"
rm -f "$B/data/gitea.db" && "$HERE/load-dump.py" "$B/unpacked/gitea-db.sql" "$B/data/gitea.db"
[ "$(stat -c %a "$B/restricted" "$B/restricted/.branchroom-hooks")" = "700
700" ]
echo "PASS: restored restricted root and hooks are mode 700"
write_ini "$B" 3302
start "$B" 3302

step "doctor on the restored instance"
doctor() { GITEA_WORK_DIR=$B "$GITEA" doctor check --config "$B/custom/conf/app.ini" --run branchroom "$@" > "$D/doctor1.log" 2>&1; grep -q '^OK' "$D/doctor1.log"; }
if doctor; then
  echo "FAIL: doctor passed although the hook still points at instance A"; exit 1
fi
grep -q 'receive hook fails verification' "$D/doctor1.log" && echo "PASS: doctor reports the moved hook"
doctor --fix
doctor
echo "PASS: doctor --fix repaired the hook and a second run is clean"

step "restored source and push"
login 3302
URL_B=$(clone_url 3302)
git clone -q -b branchroom/drill "$(with_creds "$URL_B")" "$D/restored"
[ "$(cat "$D/restored/MARKER")" = "$MARKER" ] && [ "$(stat -c %s "$D/restored/big.bin")" = $((20 << 20)) ]
echo "PASS: restored workspace serves the pushed commit and file"
cd "$D/restored" && git config user.name drill && git config user.email drill@example.invalid
git commit -q --allow-empty -m 'after restore' && git push -q origin HEAD:refs/heads/branchroom/drill
echo "PASS: push after restore"
REFS=$(git ls-remote "$(with_creds "http://localhost:3302/$USER_NAME/secret.git")")
if grep -q branchroom/drill <<< "$REFS"; then echo "FAIL: public repository advertises the restricted ref"; exit 1; fi
echo "PASS: public repository does not advertise the restricted ref"
stop "$B"

step "restore check"
check() { GITEA=$GITEA STATUS_DIR=$D/status SCRATCH_PARENT=$D "$HERE/restore-check.sh" "$@"; }
check "$D/dump.zip"
grep -q '"ok":true' "$D/status/restore.json"
head -c $(($(stat -c %s "$D/dump.zip") / 2)) "$D/dump.zip" > "$D/half.zip"
if check "$D/half.zip" > "$D/half.log" 2>&1; then echo "FAIL: a cut off archive passed"; exit 1; fi
grep -q '"ok":false' "$D/status/restore.json" && echo "PASS: a cut off archive fails the check"
echo wrong-key > "$D/wrong-key"
if KEY_FILE=$D/wrong-key check "$D/dump.zip" > "$D/wrong.log" 2>&1; then echo "FAIL: a wrong SECRET_KEY passed"; exit 1; fi
grep -q 'RESTORE CHECK FAILED: the stored secrets' "$D/wrong.log" && echo "PASS: a wrong SECRET_KEY fails the check"
unzip -qo "$D/dump.zip" -d "$D/partial" && rm -rf "$D/partial/repos/$USER_NAME/secret.git" && tar -cf "$D/partial.tar" -C "$D/partial" .
if check "$D/partial.tar" > "$D/partial.log" 2>&1; then echo "FAIL: a missing repository passed"; exit 1; fi
grep -q '1 repositories are in the database but not in the archive' "$D/partial.log" && echo "PASS: a missing repository fails the check"
if compgen -G "$D/cearta-scratch.*" >/dev/null; then echo "FAIL: restore-check.sh left its scratch directory behind"; exit 1; fi
if SCRATCH_ID=other remove_scratch "$D" 2>/dev/null; then echo "FAIL: removed a directory with another marker"; exit 1; fi
if remove_scratch /tmp 2>/dev/null; then echo "FAIL: removed a directory without a marker"; exit 1; fi
[ -d "$D" ] && echo "PASS: only a directory with this run's marker can be removed"
echo "DRILL OK"

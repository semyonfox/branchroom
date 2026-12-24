#!/usr/bin/env bash
# Writes one checked backup archive with gitea dump and records the result for the health page.
# Run it as the site's user. Options after OUT_DIR go to gitea dump, a site with private workspaces needs
# --branchroom-stores. The archive holds app.ini and every repository, so encrypt it before it leaves this machine.
# usage: GITEA=/usr/local/bin/gitea CONFIG=/etc/gitea/app.ini STATUS_DIR=/var/lib/gitea/data/ops-status backup.sh OUT_DIR [OPTION...]
set -euo pipefail
umask 077
if [ $# -lt 1 ] || [ -z "${CONFIG:-}" ]; then sed -n '2,5s/^# //p' "$0" >&2; exit 2; fi
HERE=$(dirname "$(readlink -f "$0")")
GITEA=${GITEA:-gitea}
FILE="" WORK="" STEP="could not start"

finish() {
  local rc=$?
  [ "$rc" = 0 ] || [ -z "$FILE" ] || rm -f -- "$FILE.part.zip"
  [ -z "$WORK" ] || rm -rf -- "$WORK"
  if [ -n "${STATUS_DIR:-}" ]; then
    if [ "$rc" = 0 ]; then "$HERE/ops-status.sh" "$STATUS_DIR" backup ok "$DONE"; else "$HERE/ops-status.sh" "$STATUS_DIR" backup failed "$STEP"; fi
  fi
}
trap finish EXIT
fail() { STEP=$1; echo "BACKUP FAILED: $1" >&2; exit 1; }

OUT=$(realpath -e -- "$1") || fail "the backup folder does not exist"
shift
FILE=$OUT/cearta-$(date -u +%Y%m%dT%H%M%SZ).zip
WORK=$(mktemp -d) || fail "no temporary folder can be made" # a failed dump leaves its copy of the database behind
LOG=$WORK/log
"$GITEA" dump --config "$CONFIG" --tempdir "$WORK" --file "$FILE.part.zip" --type zip "$@" > "$LOG" 2>&1 || { tail -5 "$LOG" >&2; fail "gitea dump failed"; }
if grep -q 'Skip dumping Cearta restricted stores' "$LOG"; then
  fail "private workspaces were left out, add --branchroom-stores"
fi
unzip -tqq "$FILE.part.zip" >/dev/null || fail "the archive is damaged"
for member in app.ini gitea-db.sql; do
  unzip -l "$FILE.part.zip" "$member" >/dev/null || fail "$member is not in the archive"
done
mv -n -- "$FILE.part.zip" "$FILE"
(cd "$OUT" && sha256sum "$(basename "$FILE")" > "$FILE.sha256")
DONE="$(basename "$FILE"), $(du -h "$FILE" | cut -f1)"
echo "BACKUP OK: $FILE"

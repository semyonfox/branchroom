#!/usr/bin/env bash
# Records the result of a backup, restore test or trial merge for the page Site administration, Health and limits.
# STATUS_DIR is ops-status inside the site's APP_DATA_PATH, for example /var/lib/gitea/data/ops-status.
# The file can also be written on another machine and copied there.
# usage: ops-status.sh STATUS_DIR backup|restore|upgrade ok|failed [MESSAGE]
set -euo pipefail
if [ $# -lt 3 ]; then sed -n '2,5s/^# //p' "$0" >&2; exit 2; fi
DIR=$1 KIND=$2 MESSAGE=${4:-}
case $KIND in backup | restore | upgrade) ;; *) echo "unknown kind '$KIND'" >&2; exit 2 ;; esac
case $3 in ok) OK=true ;; failed) OK=false ;; *) echo "the result is ok or failed, not '$3'" >&2; exit 2 ;; esac
MESSAGE=$(printf '%s' "$MESSAGE" | tr '\n\t' '  ' | tr -d '\000-\037\177' | cut -c1-500 | sed 's/\\/\\\\/g; s/"/\\"/g')
mkdir -p -- "$DIR"
TMP=$(mktemp "$DIR/.$KIND.XXXXXX")
trap 'rm -f -- "$TMP"' EXIT
printf '{"finished_at":"%s","ok":%s,"message":"%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$OK" "$MESSAGE" > "$TMP"
chmod 644 "$TMP" # the server may run as another user
mv -f -- "$TMP" "$DIR/$KIND.json"

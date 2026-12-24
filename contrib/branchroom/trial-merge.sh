#!/usr/bin/env bash
# Tries to merge Gitea's newest code into this checkout and reports which files clash. It changes nothing here:
# Gitea's commits go to a scratch repository and the merge only happens in memory.
# usage: [UPSTREAM=URL] [STATUS_DIR=DIR] [SCRATCH_PARENT=/tmp] trial-merge.sh [UPSTREAM_REF]
# exits with 0 when it merges cleanly, 1 when files clash and 2 when the trial could not run. Needs git 2.40.
set -euo pipefail
HERE=$(dirname "$(readlink -f "$0")")
# shellcheck source=contrib/branchroom/scratch.sh
. "$HERE/scratch.sh"
UPSTREAM=${UPSTREAM:-https://github.com/go-gitea/gitea.git}
REF=${1:-main}
S="" RESULT=2 MESSAGE="the trial merge could not run"
finish() {
  trap - EXIT
  [ -z "$S" ] || remove_scratch "$S"
  if [ -n "${STATUS_DIR:-}" ]; then
    if [ "$RESULT" = 0 ]; then "$HERE/ops-status.sh" "$STATUS_DIR" upgrade ok "$MESSAGE"; else "$HERE/ops-status.sh" "$STATUS_DIR" upgrade failed "$MESSAGE"; fi
  fi
  exit "$RESULT"
}
trap finish EXIT

HEAD=$(git -C "$HERE" rev-parse --verify 'HEAD^{commit}')
OBJECTS=$(git -C "$HERE" rev-parse --path-format=absolute --git-path objects)
if [ "$(git -C "$HERE" rev-parse --is-shallow-repository)" = true ]; then
  echo "this clone has no full history, run git fetch --unshallow first" >&2
  exit
fi
S=$(make_scratch "${SCRATCH_PARENT:-/tmp}")
R=$S/trial.git
git init -q --bare "$R"
echo "$OBJECTS" > "$R/objects/info/alternates"
git -C "$R" update-ref refs/heads/ours "$HEAD"
git -C "$R" -c gc.auto=0 fetch -q --no-tags "$UPSTREAM" "+$REF:refs/heads/theirs"
THEIRS=$(git -C "$R" rev-parse refs/heads/theirs)
BASE=$(git -C "$R" merge-base ours theirs)

echo "ours:   $(git -C "$R" log -1 --format='%h %cs %s' ours)"
echo "theirs: $(git -C "$R" log -1 --format='%h %cs %s' theirs)"
echo "base:   $(git -C "$R" log -1 --format='%h %cs %s' "$BASE")"
BEHIND=$(git -C "$R" rev-list --count "ours..theirs")
echo "$BEHIND commits from Gitea are not here yet"

MERGED=0
git -C "$R" merge-tree --write-tree --name-only --no-messages ours theirs > "$S/merge" 2> "$S/error" || MERGED=$?
if [ "$MERGED" -gt 1 ]; then cat "$S/error" >&2; exit; fi

MIGRATIONS=$(git -C "$R" diff --name-only --diff-filter=A "$BASE" theirs -- 'models/migrations/*.go' modelmigration)
if [ -n "$MIGRATIONS" ]; then printf '\nnew database migrations:\n%s\n' "$MIGRATIONS"; fi

RESULT=$MERGED
if [ "$MERGED" = 1 ]; then
  CLASHES=$(tail -n +2 "$S/merge")
  COUNT=$(wc -l <<< "$CLASHES")
  printf '\n%s files clash:\n%s\n' "$COUNT" "$CLASHES"
  MESSAGE="$COUNT files clash with Gitea ${THEIRS:0:10}, $BEHIND commits behind"
else
  MESSAGE="Merges cleanly with Gitea ${THEIRS:0:10}, $BEHIND commits behind"
  printf '\nmerges cleanly\n'
fi

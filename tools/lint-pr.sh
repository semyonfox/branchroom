#!/bin/bash
# checks the AGENTS.md rules a pull request's own commits can break: tools/lint-pr.sh <base-ref>
# set PR_TITLE and PR_BODY to check the pull request too
# commits that GitHub or the Gitea bot committed come from upstream syncs and are skipped
set -euo pipefail

base=$1
types='feat|fix|docs|chore|ci|test|refactor|perf|build|style|revert|enhance'
subject_re="^($types)(\([^)]+\))?!?: [^ ]"
bare_ref_re='(^|[[:space:](])#[0-9]+\b'
fail=0
report() { echo "$1"; fail=1; }

if [[ -n "${PR_TITLE:-}" ]] && ! grep -qE "$subject_re" <<<"$PR_TITLE"; then
  report "PR title: use a Conventional Commit type, one of $types"
fi
if [[ -n "${PR_BODY:-}" ]] && grep -qE "$bare_ref_re" <<<"$PR_BODY"; then
  report "PR body: reference issues and PRs by full URL, not by number"
fi

while IFS=$'\t' read -r sha committer subject; do
  [[ "$committer" == noreply@github.com || "$committer" == teabot@gitea.io ]] && continue
  short=${sha:0:10}
  grep -qE "$subject_re" <<<"$subject" || report "$short: use a Conventional Commit type, one of $types"
  if git log -1 --format=%B "$sha" | grep -qE "$bare_ref_re"; then
    report "$short: reference issues and PRs by full URL, not by number"
  fi
  if git log -1 --format='%(trailers:key=Co-authored-by,key=Signed-off-by)' "$sha" | grep -q .; then
    report "$short: no Co-authored-by or Signed-off-by trailers"
  fi
  while read -r path; do
    report "$short: $path is synced from Crowdin, edit only options/locale/locale_en-US.json"
  done < <(git diff-tree --no-commit-id --name-only -r "$sha" -- 'options/locale/locale_*' ':!options/locale/locale_en-US.json')

  year=$(git log -1 --format=%cd --date=format:%Y "$sha")
  while read -r path; do
    git show "$sha:$path" | head -n 1 | grep -q "Copyright $year " || report "$short: $path: new Go files start with a $year copyright header"
  done < <(git diff-tree --no-commit-id --name-only --diff-filter=A -r "$sha" -- '*.go' ':!vendor')

  # only added Go lines are checked, so upstream code is never flagged
  while read -r path; do
    added=$(git diff -U0 "$sha^" "$sha" -- "$path" | awk '/^@@/ { split($3, a, ","); n = a[2] == "" ? 1 : a[2]; for (i = 0; i < n; i++) print substr(a[1], 2) + i }')
    [[ -z "$added" ]] && continue
    found=$(git show "$sha:$path" | awk -v file="$path" -v added="$added" '
      BEGIN { split(added, lines, "\n"); for (i in lines) want[lines[i]] = 1 }
      /^func / { name = $0; sub(/^func (\([^)]*\) )?/, "", name); sub(/[^A-Za-z0-9_].*/, "", name) }
      !(NR in want) { next }
      /[0-9] *<< *(10|20|30|40)([^0-9]|$)/ { printf "%s:%d: write sizes as multiplications like 64 * 1024, not bit shifts\n", file, NR }
      match($0, /(fmt\.Errorf|errors\.New)\("[A-Za-z0-9_.]+: /) {
        prefix = substr($0, RSTART, RLENGTH); sub(/^[^"]*"/, "", prefix); sub(/: $/, "", prefix); sub(/^.*\./, "", prefix)
        if (name != "" && prefix != name) printf "%s:%d: error prefix %s should name the function it is in, %s\n", file, NR, prefix, name
      }')
    if [[ -n "$found" ]]; then report "$(sed "s/^/$short: /" <<<"$found")"; fi
  done < <(git diff-tree --no-commit-id --name-only --diff-filter=AM -r "$sha" -- '*.go')
done < <(git log --no-merges --format=$'%H\t%ce\t%s' "$base..HEAD")

exit "$fail"

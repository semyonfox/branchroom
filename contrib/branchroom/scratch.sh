# shellcheck shell=bash
# Sourced by the scripts here. A scratch directory carries a marker with a random id, and only a directory
# holding the marker this very run wrote is ever removed.
SCRATCH_MARKER=.cearta-scratch
SCRATCH_ID=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')

make_scratch() {
  local dir
  dir=$(mktemp -d "$(realpath -e -- "$1")/cearta-scratch.XXXXXXXXXX")
  echo "$SCRATCH_ID" > "$dir/$SCRATCH_MARKER"
  echo "$dir"
}

remove_scratch() {
  local dir=$1
  if [ -L "$dir" ] || [ ! -d "$dir" ] || [ -L "$dir/$SCRATCH_MARKER" ] || [ "$(cat "$dir/$SCRATCH_MARKER" 2>/dev/null)" != "$SCRATCH_ID" ]; then
    echo "refusing to remove '$dir', this run did not create it" >&2
    return 1
  fi
  rm -rf --one-file-system -- "$dir"
}

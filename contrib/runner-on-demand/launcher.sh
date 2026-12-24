#!/usr/bin/env bash
# Runs every Actions job in its own new container with one-job runners, see README.md
set -euo pipefail

: "${INSTANCE_URL:?set INSTANCE_URL to the instance URL}"
: "${TOKEN_FILE:?set TOKEN_FILE to a file holding a reusable registration token}"
SLOTS=${SLOTS:-2}
LABELS=${LABELS:-ubuntu-latest:host}
JOB_IMAGE=${JOB_IMAGE:-docker.gitea.com/runner-images:ubuntu-latest}
JOB_LIMITS=${JOB_LIMITS:---memory=4g --memory-swap=4g --cpus=2 --pids-limit=4096}
STATE_DIR=${STATE_DIR:-/var/lib/runner-on-demand}
# keep in step with RunnerRelease in modules/actions/runner_release.go
RUNNER_IMAGE=gitea/runner:6.2.1@sha256:cb9bf40fc1909f1443920a6970ebfa084a1285f2df0cbef884018a373ef0bbf0
BIN_VOLUME=runner-on-demand-bin
LABEL=runner-on-demand

# the job containers get the official runner binary read-only, the token never enters them
docker volume create "$BIN_VOLUME" >/dev/null
docker run --rm -v "$BIN_VOLUME:/out" --entrypoint cp "$RUNNER_IMAGE" /usr/local/bin/gitea-runner /out/gitea-runner

stop() {
  kill $(jobs -p) 2>/dev/null || true
  docker ps -q --filter "label=$LABEL" | xargs -r docker rm -f >/dev/null
  exit 0
}
trap stop INT TERM

slot() {
  local name
  while true; do
    name="job-$1-$(date +%s)"
    rm -rf "${STATE_DIR:?}/$1" && mkdir -p "$STATE_DIR/$1"
    if ! docker run --rm --label "$LABEL" -v "$STATE_DIR/$1:/data" -w /data -v "$TOKEN_FILE:/token:ro" --entrypoint gitea-runner "$RUNNER_IMAGE" \
      register --no-interactive --ephemeral --instance "$INSTANCE_URL" --token-file /token --labels "$LABELS" --name "$name"; then
      sleep 30
      continue
    fi
    # shellcheck disable=SC2086 # JOB_LIMITS holds several flags
    docker run --rm --label "$LABEL" --name "$name" $JOB_LIMITS --security-opt no-new-privileges \
      -v "$BIN_VOLUME:/opt/runner:ro" -v "$STATE_DIR/$1:/runner" -w /runner \
      --entrypoint /opt/runner/gitea-runner "$JOB_IMAGE" daemon || sleep 10
  done
}

for i in $(seq 1 "$SLOTS"); do
  slot "$i" &
done
wait

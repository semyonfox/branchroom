#!/usr/bin/env bash
set -euo pipefail

# Unified dev-only benchmark harness for Gitea.
# Outputs standard JSON:
# {commit, branch, dirty, variant, timestamp, host: {cores, load1_start, load1_end, kernel, runtime}, scenarios: {name: {metric: value}}}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

OUT_FILE=""
VARIANT=""
SAMPLES=20
WARMUP=3
GIT_SAMPLES=5
BUILD_BACKEND=0
BUILD_FRONTEND=0

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]

Options:
  --out <file>       Write JSON output to <file> (default: stdout)
  --tag <name>       Label/variant tag for this benchmark run (alias: --variant)
  --samples <n>      Number of measured requests per HTTP/API route (default: $SAMPLES)
  --warmup <n>       Number of warmup requests per route (default: $WARMUP)
  --git-samples <n>  Number of measured runs per git operation (default: $GIT_SAMPLES)
  --build            Force rebuild of the gitea backend binary
  --build-frontend   Force rebuild of frontend assets
  -h, --help         Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --out) OUT_FILE="$2"; shift 2 ;;
    --tag|--variant) VARIANT="$2"; shift 2 ;;
    --samples) SAMPLES="$2"; shift 2 ;;
    --warmup) WARMUP="$2"; shift 2 ;;
    --git-samples) GIT_SAMPLES="$2"; shift 2 ;;
    --build) BUILD_BACKEND=1; shift ;;
    --build-frontend) BUILD_FRONTEND=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 1 ;;
  esac
done

cd "$REPO_ROOT"

if [[ "$BUILD_BACKEND" -eq 1 || ! -x "./gitea" ]]; then
  echo "[bench] Building gitea backend (TAGS='sqlite sqlite_unlock_notify')..." >&2
  TAGS="sqlite sqlite_unlock_notify" make backend >&2
fi

if [[ "$BUILD_FRONTEND" -eq 1 || ! -d "./public/assets/js" ]]; then
  echo "[bench] Building frontend assets..." >&2
  make frontend >&2
fi

LOAD1_START="$(python3 -c 'import os; print(round(os.getloadavg()[0], 2))')"
GO_RUNTIME="$(go version 2>/dev/null | awk '{print $3}' || echo unknown)"

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gitea-bench.XXXXXX")"
SERVER_PID=""

cleanup() {
  if [[ -n "$SERVER_PID" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

FREE_PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"

mkdir -p "$WORK_DIR/custom/conf" "$WORK_DIR/data" "$WORK_DIR/log" "$WORK_DIR/ssh"
mkdir -m 0700 "$WORK_DIR/branchroom"

cat > "$WORK_DIR/custom/conf/app.ini" <<EOF
[database]
DB_TYPE = sqlite3
PATH = $WORK_DIR/data/gitea.db
LOG_SQL = true

[server]
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $FREE_PORT
ROOT_URL = http://127.0.0.1:$FREE_PORT
STATIC_ROOT_PATH = $REPO_ROOT
SSH_ROOT_PATH = $WORK_DIR/ssh
START_SSH_SERVER = false

[security]
INSTALL_LOCK = true

[service]
ENABLE_CAPTCHA = false
DISABLE_REGISTRATION = false

[log]
ROOT_PATH = $WORK_DIR/log
MODE = console
LEVEL = Warn
logger.xorm.MODE = xorm_file

[log.xorm_file]
MODE = file
LEVEL = Info
FILE_NAME = xorm.log

[branchroom]
ENABLED = true
RESTRICTED_ROOT = $WORK_DIR/branchroom
EOF

export GITEA_WORK_DIR="$WORK_DIR"
BASE_URL="http://127.0.0.1:$FREE_PORT"

echo "[bench] Starting Gitea server on $BASE_URL..." >&2
START_NS="$(date +%s%N)"
./gitea web > "$WORK_DIR/server.log" 2>&1 &
SERVER_PID=$!

MAX_WAIT_S=120
READY=0
for _ in $(seq 1 $((MAX_WAIT_S * 20))); do
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    echo "[bench] Error: Gitea server exited unexpectedly:" >&2
    cat "$WORK_DIR/server.log" >&2 || true
    exit 1
  fi
  if curl -sf --max-time 2 "$BASE_URL/api/v1/version" > /dev/null 2>&1; then
    READY=1
    break
  fi
  sleep 0.05
done

if [[ "$READY" -ne 1 ]]; then
  echo "[bench] Error: Gitea server did not become ready within ${MAX_WAIT_S}s" >&2
  cat "$WORK_DIR/server.log" >&2 || true
  exit 1
fi

END_NS="$(date +%s%N)"
STARTUP_MS="$(python3 -c "print(round(($END_NS - $START_NS) / 1e6, 2))")"
echo "[bench] Server ready in ${STARTUP_MS}ms (PID=$SERVER_PID)" >&2

read_rss_mb() {
  local pid="$1"
  if [[ -r "/proc/$pid/status" ]]; then
    awk '/^VmRSS:/ {printf "%.2f", $2/1024}' "/proc/$pid/status"
  else
    ps -o rss= -p "$pid" | awk '{printf "%.2f", $1/1024}'
  fi
}

RSS_STARTUP_MB="$(read_rss_mb "$SERVER_PID")"

# Seed benchmark user, token, repo, commits, and issues
BENCH_USER="bench-admin"
BENCH_PASS="bench-password-123"
BENCH_EMAIL="bench@example.com"
BENCH_REPO="bench-repo"

echo "[bench] Seeding benchmark data..." >&2
./gitea admin user create \
  --username "$BENCH_USER" \
  --password "$BENCH_PASS" \
  --email "$BENCH_EMAIL" \
  --must-change-password=false \
  --admin > /dev/null

TOKEN_JSON="$(curl -sf -u "$BENCH_USER:$BENCH_PASS" \
  -H "Content-Type: application/json" \
  -d '{"name":"bench-token","scopes":["all"]}' \
  "$BASE_URL/api/v1/users/$BENCH_USER/tokens")"
API_TOKEN="$(printf '%s' "$TOKEN_JSON" | jq -r '.sha1')"

curl -sf -H "Authorization: token $API_TOKEN" \
  -H "Content-Type: application/json" \
  -d "{\"name\":\"$BENCH_REPO\",\"auto_init\":false,\"default_branch\":\"main\"}" \
  "$BASE_URL/api/v1/user/repos" > /dev/null

# Push 10 commits
SEED_GIT_DIR="$WORK_DIR/seed-repo"
mkdir -p "$SEED_GIT_DIR"
(
  cd "$SEED_GIT_DIR"
  git init -q -b main
  git config user.name "$BENCH_USER"
  git config user.email "$BENCH_EMAIL"
  printf '# Bench Repo\n\nBenchmark repository for Gitea.\n' > README.md
  git add README.md
  git commit -q -m "initial commit"
  for i in $(seq 1 9); do
    printf 'package pkg%d\n\nfunc Func%d() int { return %d }\n' "$i" "$i" "$i" > "file_${i}.go"
    git add "file_${i}.go"
    git commit -q -m "add file_${i}.go"
  done
  git remote add origin "http://$BENCH_USER:$BENCH_PASS@127.0.0.1:$FREE_PORT/$BENCH_USER/$BENCH_REPO.git"
  git push -q -u origin main
)

# Create 10 issues
for i in $(seq 1 10); do
  curl -sf -H "Authorization: token $API_TOKEN" \
    -H "Content-Type: application/json" \
    -d "{\"title\":\"Benchmark issue #$i\",\"body\":\"Synthetic issue body for benchmarking #$i.\"}" \
    "$BASE_URL/api/v1/repos/$BENCH_USER/$BENCH_REPO/issues" > /dev/null
done

echo "[bench] Running HTTP, API, Git, DB query, memory, binary, and frontend asset benchmarks..." >&2

COMMIT_SHA="$(git rev-parse --short=12 HEAD)"
BRANCH_NAME="$(git rev-parse --abbrev-ref HEAD)"
if [[ -n "$(git status --porcelain --untracked-files=no)" ]]; then
  IS_DIRTY="true"
else
  IS_DIRTY="false"
fi
TIMESTAMP="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
XORM_LOG="$WORK_DIR/log/xorm.log"

JSON_OUT="$(python3 - \
  "$REPO_ROOT" "$BASE_URL" "$API_TOKEN" "$BENCH_USER" "$BENCH_REPO" \
  "$SAMPLES" "$WARMUP" "$GIT_SAMPLES" "$STARTUP_MS" "$RSS_STARTUP_MB" \
  "$SERVER_PID" "$XORM_LOG" "$WORK_DIR" "$COMMIT_SHA" "$BRANCH_NAME" \
  "$IS_DIRTY" "$VARIANT" "$TIMESTAMP" "$LOAD1_START" "$GO_RUNTIME" <<'PYEOF'
import gzip
import json
import math
import os
import platform
import shutil
import statistics
import subprocess
import sys
import time
import urllib.request

(
    repo_root,
    base_url,
    api_token,
    bench_user,
    bench_repo,
    samples_s,
    warmup_s,
    git_samples_s,
    startup_ms_s,
    rss_startup_mb_s,
    server_pid_s,
    xorm_log,
    work_dir,
    commit_sha,
    branch_name,
    is_dirty_s,
    variant,
    timestamp,
    load1_start_s,
    go_runtime,
) = sys.argv[1:]

samples = int(samples_s)
warmup = int(warmup_s)
git_samples = int(git_samples_s)
startup_ms = float(startup_ms_s)
rss_startup_mb = float(rss_startup_mb_s)
server_pid = int(server_pid_s)
is_dirty = is_dirty_s == "true"
load1_start = float(load1_start_s)


def percentile(sorted_vals, pct):
    if not sorted_vals:
        return 0.0
    k = (len(sorted_vals) - 1) * (pct / 100.0)
    f = math.floor(k)
    c = math.ceil(k)
    if f == c:
        return sorted_vals[int(k)]
    return sorted_vals[f] * (c - k) + sorted_vals[c] * (k - f)


def summarize_ms(vals):
    s = sorted(vals)
    return {
        "min_ms": round(s[0], 2),
        "p50_ms": round(percentile(s, 50), 2),
        "p95_ms": round(percentile(s, 95), 2),
        "max_ms": round(s[-1], 2),
        "mean_ms": round(statistics.mean(s), 2),
        "n": len(s),
    }


def count_sql_lines(path):
    if not os.path.exists(path):
        return 0
    cnt = 0
    with open(path, "rb") as f:
        for line in f:
            if b"[SQL]" in line:
                cnt += 1
    return cnt


def http_get(url, headers=None):
    req = urllib.request.Request(url, headers=headers or {})
    with urllib.request.urlopen(req, timeout=30) as resp:
        data = resp.read()
        return resp.status, len(data)


def bench_http(path, headers=None):
    url = base_url + path
    for _ in range(warmup):
        http_get(url, headers)

    sql_before = count_sql_lines(xorm_log)
    times = []
    transfer_bytes = 0
    for _ in range(samples):
        t0 = time.perf_counter()
        _, nbytes = http_get(url, headers)
        t1 = time.perf_counter()
        times.append((t1 - t0) * 1000.0)
        transfer_bytes = nbytes
    sql_after = count_sql_lines(xorm_log)

    res = summarize_ms(times)
    res["db_queries_per_req"] = round((sql_after - sql_before) / samples, 2)
    res["transfer_bytes"] = transfer_bytes
    return res


def bench_git_ls_remote():
    repo_url = f"{base_url}/{bench_user}/{bench_repo}.git"
    for _ in range(1):
        subprocess.run(["git", "ls-remote", repo_url], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    times = []
    for _ in range(git_samples):
        t0 = time.perf_counter()
        subprocess.run(["git", "ls-remote", repo_url], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        t1 = time.perf_counter()
        times.append((t1 - t0) * 1000.0)
    return summarize_ms(times)


def bench_git_clone():
    repo_url = f"{base_url}/{bench_user}/{bench_repo}.git"
    times = []
    for i in range(git_samples):
        dest = os.path.join(work_dir, f"clone-{i}")
        t0 = time.perf_counter()
        subprocess.run(["git", "clone", "-q", repo_url, dest], check=True)
        t1 = time.perf_counter()
        times.append((t1 - t0) * 1000.0)
        shutil.rmtree(dest, ignore_errors=True)
    return summarize_ms(times)


def measure_assets():
    # vite keeps old hashed builds in public/assets (emptyOutDir is off), so count only what the manifest serves
    assets_dir = os.path.join(repo_root, "public", "assets")
    with open(os.path.join(assets_dir, ".vite", "manifest.json")) as f:
        manifest = json.load(f)
    served = set()
    for entry in manifest.values():
        served.add(entry["file"])
        served.update(entry.get("css", []))
        served.update(entry.get("assets", []))

    js_raw = js_gz = js_cnt = 0
    css_raw = css_gz = css_cnt = 0
    total_raw = total_gz = 0

    for root, _, files in os.walk(assets_dir):
        for fname in files:
            fpath = os.path.join(root, fname)
            rel = os.path.relpath(fpath, assets_dir)
            top = rel.split(os.sep, 1)[0]
            if top == ".vite" or fname.endswith(".map"):
                continue
            if top in ("js", "css") and rel not in served:
                continue
            with open(fpath, "rb") as f:
                data = f.read()
            raw_len = len(data)
            gz_len = len(gzip.compress(data, compresslevel=6))
            total_raw += raw_len
            total_gz += gz_len
            if fname.endswith(".js"):
                js_raw += raw_len
                js_gz += gz_len
                js_cnt += 1
            elif fname.endswith(".css"):
                css_raw += raw_len
                css_gz += gz_len
                css_cnt += 1

    return {
        "js_raw_bytes": js_raw,
        "js_gzip_bytes": js_gz,
        "js_file_count": js_cnt,
        "css_raw_bytes": css_raw,
        "css_gzip_bytes": css_gz,
        "css_file_count": css_cnt,
        "total_raw_bytes": total_raw,
        "total_gzip_bytes": total_gz,
    }


def read_proc_mem(pid):
    rss_kb = hwm_kb = 0
    status_path = f"/proc/{pid}/status"
    if os.path.exists(status_path):
        with open(status_path) as f:
            for line in f:
                if line.startswith("VmRSS:"):
                    rss_kb = int(line.split()[1])
                elif line.startswith("VmHWM:"):
                    hwm_kb = int(line.split()[1])
    return round(rss_kb / 1024.0, 2), round(hwm_kb / 1024.0, 2)


gzip_headers = {"Accept-Encoding": "gzip"}
api_headers = {"Authorization": f"token {api_token}", "Accept-Encoding": "gzip"}

binary_path = os.path.join(repo_root, "gitea")
binary_size_bytes = os.path.getsize(binary_path) if os.path.exists(binary_path) else 0

scenarios = {
    "server_startup": {
        "startup_ms": startup_ms,
    },
    "binary": {
        "binary_size_bytes": binary_size_bytes,
    },
    "http_home": bench_http("/", gzip_headers),
    "http_explore_repos": bench_http("/explore/repos", gzip_headers),
    "http_repo_home": bench_http(f"/{bench_user}/{bench_repo}", gzip_headers),
    "http_repo_issues": bench_http(f"/{bench_user}/{bench_repo}/issues", gzip_headers),
    "http_repo_commits": bench_http(f"/{bench_user}/{bench_repo}/commits/branch/main", gzip_headers),
    "api_version": bench_http("/api/v1/version", api_headers),
    "api_repo_get": bench_http(f"/api/v1/repos/{bench_user}/{bench_repo}", api_headers),
    "api_issues_list": bench_http(f"/api/v1/repos/{bench_user}/{bench_repo}/issues", api_headers),
    "git_ls_remote_http": bench_git_ls_remote(),
    "git_clone_http": bench_git_clone(),
    "frontend_assets": measure_assets(),
}

rss_post_mb, rss_peak_mb = read_proc_mem(server_pid)
scenarios["memory"] = {
    "rss_startup_mb": rss_startup_mb,
    "rss_post_load_mb": rss_post_mb,
    "rss_peak_mb": max(rss_peak_mb, rss_startup_mb, rss_post_mb),
}

load1_end = round(os.getloadavg()[0], 2)

result = {
    "commit": commit_sha,
    "branch": branch_name,
    "dirty": is_dirty,
    "variant": variant,
    "timestamp": timestamp,
    "host": {
        "cores": os.cpu_count() or 1,
        "load1_start": load1_start,
        "load1_end": load1_end,
        "kernel": f"{platform.system()} {platform.release()} {platform.machine()}",
        "runtime": go_runtime,
    },
    "scenarios": scenarios,
}

print(json.dumps(result, indent=2))
PYEOF
)"

if [[ -n "$OUT_FILE" ]]; then
  mkdir -p "$(dirname "$OUT_FILE")"
  printf '%s\n' "$JSON_OUT" > "$OUT_FILE"
  echo "[bench] Wrote benchmark results to $OUT_FILE" >&2
else
  printf '%s\n' "$JSON_OUT"
fi

#!/usr/bin/env bash
set -euo pipefail

# Compare two Gitea benchmark JSON files produced by tools/bench/run.sh.

THRESHOLD_PCT=5
FAIL_ON_REGRESSION=0

usage() {
  cat <<EOF
Usage: $(basename "$0") [options] <baseline.json> <candidate.json>

Options:
  --threshold <pct>       Percentage change threshold to flag regressions/improvements (default: $THRESHOLD_PCT)
  --fail-on-regression    Exit with code 1 if any metric regresses beyond threshold
  -h, --help              Show this help
EOF
}

ARGS=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --threshold) THRESHOLD_PCT="$2"; shift 2 ;;
    --fail-on-regression) FAIL_ON_REGRESSION=1; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "Unknown option: $1" >&2; usage >&2; exit 1 ;;
    *) ARGS+=("$1"); shift ;;
  esac
done

if [[ "${#ARGS[@]}" -ne 2 ]]; then
  usage >&2
  exit 1
fi

BASELINE="${ARGS[0]}"
CANDIDATE="${ARGS[1]}"

python3 - "$BASELINE" "$CANDIDATE" "$THRESHOLD_PCT" "$FAIL_ON_REGRESSION" <<'PYEOF'
import json
import sys

base_path, cand_path, threshold_s, fail_s = sys.argv[1:]
threshold = float(threshold_s)
fail_on_regression = int(fail_s) == 1

with open(base_path) as f:
    base = json.load(f)
with open(cand_path) as f:
    cand = json.load(f)


def fmt_meta(label, data, path):
    parts = [f"{data.get('commit', '?')}"]
    if data.get("branch"):
        parts.append(f"branch={data['branch']}")
    if data.get("dirty"):
        parts.append("dirty")
    if data.get("variant"):
        parts.append(f"variant={data['variant']}")
    host = data.get("host") or {}
    if host:
        parts.append(
            f"cores={host.get('cores', '?')} load1={host.get('load1_start', '?')}->{host.get('load1_end', '?')}"
        )
    return f"{label:9s} {' '.join(parts)} ({data.get('timestamp', '?')}) [{path}]"


def check_loaded(label, data):
    host = data.get("host") or {}
    cores = host.get("cores")
    if not cores:
        return None
    l_start = host.get("load1_start", 0) or 0
    l_end = host.get("load1_end", 0) or 0
    peak = max(l_start, l_end)
    if peak > cores:
        return f"{label} had host load1={peak:.2f} > {cores} cores ({l_start}->{l_end})"
    return None


def is_higher_better(metric):
    return metric.endswith(("_rps", "_ops_per_sec", "_qps", "_throughput", "_hit_rate", "_mb_per_sec", "ops_s", "req_s"))


INFO_METRICS = {"n"}
LOAD_SENSITIVE_METRICS = {"p50_ms", "p95_ms", "max_ms", "mean_ms", "startup_ms"}

print(fmt_meta("Baseline:", base, base_path))
print(fmt_meta("Candidate:", cand, cand_path))
print(f"Threshold: ±{threshold:.1f}%")

load_warnings = [w for w in (check_loaded("Baseline", base), check_loaded("Candidate", cand)) if w]
loaded = len(load_warnings) > 0
if loaded:
    print()
    for w in load_warnings:
        print(f"WARNING: {w}")
    print("WARNING: Host was overloaded; auto-comparing latency on min_ms (marking p50/p95/max/mean/startup_ms as NOISY).")
print()

base_scenarios = base.get("scenarios", {})
cand_scenarios = cand.get("scenarios", {})
all_scenarios = sorted(set(base_scenarios.keys()) | set(cand_scenarios.keys()))

rows = []
regressions = 0
improvements = 0
noisy = 0

for sc in all_scenarios:
    bm = base_scenarios.get(sc, {})
    cm = cand_scenarios.get(sc, {})
    for metric in sorted(set(bm.keys()) | set(cm.keys())):
        bv = bm.get(metric)
        cv = cm.get(metric)
        if bv is None or cv is None:
            rows.append((sc, metric, str(bv), str(cv), "n/a", "n/a", "DIFF"))
            continue
        delta = cv - bv
        if bv == 0:
            pct_str = "n/a" if delta == 0 else "+inf%"
            pct = 0.0 if delta == 0 else 100.0
        else:
            pct = (delta / bv) * 100.0
            pct_str = f"{pct:+.1f}%"

        if metric in INFO_METRICS:
            status = "INFO"
        else:
            higher_better = is_higher_better(metric)
            signed_pct = -pct if higher_better else pct
            is_noisy_metric = loaded and metric in LOAD_SENSITIVE_METRICS
            if signed_pct >= threshold:
                if is_noisy_metric:
                    status = "NOISY"
                    noisy += 1
                else:
                    status = "REGRESS"
                    regressions += 1
            elif signed_pct <= -threshold:
                status = "NOISY" if is_noisy_metric else "IMPROVE"
                if is_noisy_metric:
                    noisy += 1
                else:
                    improvements += 1
            else:
                status = "OK"

        rows.append((sc, metric, f"{bv:g}", f"{cv:g}", f"{delta:+g}", pct_str, status))

headers = ("Scenario", "Metric", "Baseline", "Candidate", "Delta", "Change", "Status")
widths = [len(h) for h in headers]
for r in rows:
    for i, col in enumerate(r):
        widths[i] = max(widths[i], len(col))

fmt = "  ".join(f"{{:<{widths[i]}}}" if i < 2 or i == 6 else f"{{:>{widths[i]}}}" for i in range(len(headers)))
print(fmt.format(*headers))
print("  ".join("-" * w for w in widths))
for r in rows:
    print(fmt.format(*r))

summary = f"\nSummary: {regressions} regression(s), {improvements} improvement(s)"
if noisy:
    summary += f", {noisy} load-noisy latency metric(s)"
summary += f" (threshold ±{threshold:.1f}%)"
print(summary)

if fail_on_regression and regressions > 0:
    sys.exit(1)
PYEOF

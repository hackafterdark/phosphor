#!/usr/bin/env bash
# Aggregate SWE-bench Pro V2 trial results into a pass rate.
#
# Usage: benchmarks/swebench-pro/score.sh [jobs-dir]   (default: ./jobs)
#
# Reads every trial's verifier output (V2 writes reward.txt; reward.json is
# accepted for tooling compatibility) and reports resolved / submitted.
# Infra failures (missing verifier output, non-zero verifier error) are
# listed separately — a score is only meaningful when the infra-failure
# count is 0.
set -euo pipefail

BENCH_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
JOBS_DIR="${1:-$BENCH_DIR/jobs}"

python3 - "$JOBS_DIR" <<'PYEOF'
import json
import sys
from pathlib import Path

jobs_dir = Path(sys.argv[1])
trials = sorted({p.parents[1] for p in jobs_dir.glob("**/verifier/reward.*")})

resolved = submitted = 0
failed = []
missing = []
for trial in trials:
    reward_file = trial / "verifier" / "reward.json"
    value = None
    if reward_file.exists():
        try:
            payload = json.loads(reward_file.read_text())
            value = payload.get("reward") if isinstance(payload, dict) else payload
        except (json.JSONDecodeError, OSError):
            missing.append(str(trial))
            continue
    else:
        try:
            value = float((trial / "verifier" / "reward.txt").read_text().strip())
        except (ValueError, OSError):
            missing.append(str(trial))
            continue
    submitted += 1
    if isinstance(value, (int, float)) and value >= 1:
        resolved += 1
    else:
        failed.append(trial.name)

unscored = [
    str(t.parent) for t in jobs_dir.glob("**/verifier")
    if not (t / "reward.json").exists() and not (t / "reward.txt").exists()
]

print(f"submitted: {submitted}")
print(f"resolved:  {resolved}")
if submitted:
    print(f"pass rate: {resolved / submitted:.1%}")
if failed:
    print(f"unresolved: {', '.join(failed)}")
if missing:
    print(f"!! {len(missing)} unreadable reward file(s): {', '.join(missing)}")
if unscored:
    print(f"!! {len(unscored)} trial(s) without verifier output (infra failures):")
    for t in unscored[:10]:
        print(f"   {t}")
PYEOF

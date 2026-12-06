#!/usr/bin/env bash
# Materialize a run-ready copy of the SWE-bench Pro V2 tasks.
#
# V2 declares `[agent] network_mode = "no-network"`, which blocks the
# agent's calls to hosted model APIs (Ollama Cloud, OpenRouter, ...). The
# locked upstream protocol runs the agent on Modal with an
# `--allow-agent-host` model-endpoint allowlist; for local Docker runs we
# patch the agent-scope network mode to "public". The verifier environment
# is untouched — it keeps its own isolated grading run either way.
#
# The copy holds all 642 V2 tasks; HARD-51 selection happens at run time
# (run.sh --subset hard filters via Pier task names).
#
# Usage: benchmarks/swebench-pro/prepare_tasks.sh [src_tasks_dir] [dst_tasks_dir]
set -euo pipefail

SRC="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/.tmp/SWE-bench_Pro-os/v2/tasks}"
DST="${2:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/tasks-open}"

[ -d "$SRC" ] || { echo "source tasks dir $SRC missing; run setup.sh first" >&2; exit 1; }

rm -rf "$DST"
cp -r "$SRC" "$DST"
patched=0
while IFS= read -r -d '' f; do
    # Rewrite via Python: sed -i semantics differ between GNU and BSD sed,
    # and this keeps the patch portable to macOS hosts.
    if PY="$(command -v python3 || true)" && [ -n "$PY" ]; then
        if "$PY" - "$f" <<'PYEOF'
import re
import sys

path = sys.argv[1]
text = open(path, encoding="utf-8").read()
agent = re.search(r"^\[agent\].*?(?=^\[|\Z)", text, re.M | re.S)
if agent and 'network_mode = "no-network"' in agent.group(0):
    patched = agent.group(0).replace(
        'network_mode = "no-network"', 'network_mode = "public"'
    )
    open(path, "w", encoding="utf-8").write(text[: agent.start()] + patched + text[agent.end() :])
    sys.exit(0)
sys.exit(1)
PYEOF
        then
            patched=$((patched + 1))
        fi
    else
        echo "python3 is required to patch task.toml files" >&2
        exit 1
    fi
done < <(find "$DST" -name task.toml -print0)

total=$(find "$DST" -name task.toml | wc -l)
echo "processed $total task.toml files in $DST (patched agent network_mode -> public in $patched)"

#!/usr/bin/env bash
# One-time setup for the SWE-bench Pro V2 benchmark kit.
#
# Verifies the shared Pier venv, clones/updates the upstream dataset repo,
# and (on request) builds the container-safe Phosphor binary. V2
# environments are public GHCR images (ghcr.io/scaleapi/swe-bench_pro-v2),
# so no local image builds are needed here.
set -euo pipefail

BENCH_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$BENCH_DIR/../.." && pwd)"
VENV="${PIER_VENV:-$REPO_ROOT/.tmp/pier}"
TASKS_REPO="${SWEBENCH_PRO_TASKS_DIR:-$REPO_ROOT/.tmp/SWE-bench_Pro-os}"
DATASET_URL="https://github.com/scaleapi/SWE-bench_Pro-os"

# 1. Pier (Harbor fork). Shared with the DeepSWE kit by default so the
# ~400 MB venv never sits in the repo tree twice.
if [ ! -x "$VENV/bin/pier" ]; then
    echo "==> Installing datacurve-pier into $VENV"
    if command -v uv >/dev/null 2>&1; then
        UV_CACHE_DIR="$BENCH_DIR/.uvcache" uv venv "$VENV" --python python3
        UV_CACHE_DIR="$BENCH_DIR/.uvcache" uv pip install -p "$VENV/bin/python" "datacurve-pier>0.3.0"
    else
        python3 -m venv "$VENV"
        "$VENV/bin/pip" install "datacurve-pier>0.3.0"
    fi
fi
echo "==> pier $($VENV/bin/pier --version) ready"

# 2. Dataset repo (642 V2 Harbor tasks + HARD-51 subset).
if [ ! -d "$TASKS_REPO/v2/tasks" ]; then
    echo "==> Cloning SWE-bench Pro-os into $TASKS_REPO"
    git clone --depth 1 "$DATASET_URL" "$TASKS_REPO"
elif [ "${1:-}" = "--update-dataset" ]; then
    echo "==> Updating $TASKS_REPO"
    git -C "$TASKS_REPO" pull --ff-only
fi
echo "==> tasks: $(ls "$TASKS_REPO/v2/tasks" | wc -l) V2 tasks, $(grep -c . "$TASKS_REPO/v2/hard51_ids.txt") in HARD-51"

# 3. Container-safe Phosphor binary (glibc 2.35 baseline via bullseye).
if [ "${1:-}" = "--build-binary" ]; then
    echo "==> Building .tmp/phosphor-cgo-231 inside golang:1.23-bullseye"
    docker run --rm -v "$REPO_ROOT:/src" \
        -e GOTOOLCHAIN=auto -e CGO_ENABLED=1 \
        -e GOMODCACHE=/src/.tmp/gomodcache -e GOPATH=/src/.tmp/gopath \
        golang:1.23-bullseye \
        bash -c 'cd /src && go build -buildvcs=false -o .tmp/phosphor-cgo-231 .'
else
    if [ ! -f "$REPO_ROOT/.tmp/phosphor-cgo-231" ]; then
        echo "!! no container binary found; run: $0 --build-binary" >&2
    fi
fi

echo "==> Setup complete. Smoke test:"
echo "    $BENCH_DIR/run.sh --task <instance-id> --dry-run"

# 4. Network-open task copy for local Docker runs (see prepare_tasks.sh).
"$BENCH_DIR/prepare_tasks.sh"

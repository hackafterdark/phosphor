#!/usr/bin/env bash
# Run SWE-bench Pro V2 tasks with Phosphor via Pier.
#
# Usage:
#   benchmarks/swebench-pro/run.sh                          # HARD-51 (default)
#   benchmarks/swebench-pro/run.sh --subset full            # all 642 V2 tasks
#   benchmarks/swebench-pro/run.sh --task <instance-id>     # single task
#   benchmarks/swebench-pro/run.sh --dry-run                # validate, launch nothing
#
# Environment overrides:
#   SWEBENCH_PRO_TASKS_DIR  prepared tasks dir  (default: ./tasks-open)
#   SWEBENCH_PRO_BINARY     container binary    (default: .tmp/phosphor-cgo-231)
#   SWEBENCH_PRO_CONFIG     arm config          (default: arms/deepseek-v41-flash.json)
#   SWEBENCH_PRO_CONCURRENT parallel trials     (default: 2)
#   SWEBENCH_PRO_API_KEY_ENV env var holding the provider key (default: OLLAMA_API_KEY)
#   SWEBENCH_PRO_API_KEY    literal key value (overrides the env-var lookup)
#
# Any extra arguments are forwarded verbatim to `pier run`.
#
# Bash 3.2 compatibility: no mapfile/associative arrays, and empty-array
# expansion is guarded (`${ARR[@]+"${ARR[@]}"}`) so `set -u` hosts do not
# abort on unset optional arguments.
set -euo pipefail

BENCH_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$BENCH_DIR/../.." && pwd)"
VENV="${PIER_VENV:-$REPO_ROOT/.tmp/pier}"
TASKS_DIR="${SWEBENCH_PRO_TASKS_DIR:-$BENCH_DIR/tasks-open}"
BINARY="${SWEBENCH_PRO_BINARY:-$REPO_ROOT/.tmp/phosphor-cgo-231}"
CONFIG="${SWEBENCH_PRO_CONFIG:-$BENCH_DIR/arms/deepseek-v41-flash.json}"
# Normalize a relative override against the invocation directory (before
# the later `cd "$BENCH_DIR"`): the agent resolves this path against
# pier's CWD, so it must be absolute.
case "$CONFIG" in
    /*) ;;
    *) CONFIG="$(pwd)/$CONFIG" ;;
esac
# Default concurrency is 2: each trial holds its own multi-GB environment
# image on disk, and higher counts were disk-limited on past sweeps.
CONCURRENT="${SWEBENCH_PRO_CONCURRENT:-2}"
# Resolved absolute: the later `cd "$BENCH_DIR"` must not invalidate the
# id-list path (a relative .tmp/... would resolve against the kit dir).
DATASET_REPO="${SWEBENCH_PRO_TASKS_DIR_SRC:-$REPO_ROOT/.tmp/SWE-bench_Pro-os}"
HARD51_IDS="$DATASET_REPO/v2/hard51_ids.txt"

SUBSET="hard"
DRY_RUN=0
ARGS=()
while [ $# -gt 0 ]; do
    case "$1" in
        --subset) SUBSET="$2"; shift 2 ;;
        --task) ARGS+=(-i "$2"); shift 2 ;;
        --dry-run) DRY_RUN=1; shift ;;
        *) ARGS+=("$1"); shift ;;
    esac
done
case "$SUBSET" in
    hard|full) ;;
    *) echo "unknown --subset '$SUBSET' (expected hard or full)" >&2; exit 1 ;;
esac

[ -x "$VENV/bin/pier" ] || { echo "pier venv missing; run $BENCH_DIR/setup.sh first" >&2; exit 1; }
[ -d "$TASKS_DIR" ] || { echo "tasks dir $TASKS_DIR missing; run: $BENCH_DIR/prepare_tasks.sh" >&2; exit 1; }
# tasks-open holds the task dirs directly; a raw dataset copy nests them under tasks/.
case "$TASKS_DIR" in
    */tasks-open) TASK_PATH="$TASKS_DIR" ;;
    *) TASK_PATH="$TASKS_DIR/v2/tasks" ;;
esac
[ -f "$BINARY" ] || { echo "binary $BINARY missing; run: $BENCH_DIR/setup.sh --build-binary" >&2; exit 1; }
[ -f "$CONFIG" ] || { echo "arm config $CONFIG missing (copy arms/deepseek-v41-flash.example.json)" >&2; exit 1; }

# HARD-51 is defined by id list, not by directory; forward the ids as Pier
# task-name filters so the full prepared tree stays the single source.
if [ "$SUBSET" = "hard" ] && [ ${#ARGS[@]} -eq 0 ]; then
    [ -f "$HARD51_IDS" ] || {
        echo "HARD-51 id list $HARD51_IDS missing; run $BENCH_DIR/setup.sh first" >&2
        exit 1
    }
    while IFS= read -r id; do
        [ -n "$id" ] && ARGS+=(-i "$id")
    done < "$HARD51_IDS"
fi

# Resolve the provider credential on the host and forward it into the agent.
# Required only when the arm config references the key env var; vLLM-style
# arms use a literal placeholder and need nothing.
API_KEY_ENV="${SWEBENCH_PRO_API_KEY_ENV:-OLLAMA_API_KEY}"
API_KEY="${SWEBENCH_PRO_API_KEY:-${!API_KEY_ENV:-}}"
if [ -z "$API_KEY" ] && [ -f "$REPO_ROOT/.tmp/ollama-key.txt" ]; then
    API_KEY="$(cat "$REPO_ROOT/.tmp/ollama-key.txt")"
fi
if [ "$DRY_RUN" -eq 0 ] && [ -z "$API_KEY" ] && grep -qF "\${$API_KEY_ENV}" "$CONFIG"; then
    echo "no provider credential: set $API_KEY_ENV or SWEBENCH_PRO_API_KEY (arm $CONFIG references \${$API_KEY_ENV})" >&2
    exit 1
fi

if [ "$DRY_RUN" -eq 1 ]; then
    available=$(find "$TASK_PATH" -mindepth 1 -maxdepth 1 -type d | wc -l | tr -d ' ')
    if [ ${#ARGS[@]} -gt 0 ]; then
        # Number of task-name filters; pier matches with fnmatch OR
        # semantics, so the trial count is the number of distinct ids.
        # One id per line so `grep -c .` counts them (space-separated they
        # would count as a single line).
        taskids=""
        want_id=0
        for arg in "${ARGS[@]+"${ARGS[@]}"}"; do
            if [ "$want_id" -eq 1 ]; then
                case "$taskids" in
                    *"
$arg"*) ;;  # duplicate from arg bookkeeping; skip
                    *) taskids="${taskids}${arg}
" ;;
                esac
                want_id=0
            else
                case "$arg" in -i) want_id=1 ;; esac
            fi
        done
        selected=$(printf '%s' "$taskids" | grep -c . || true)
    elif [ "$SUBSET" = "hard" ]; then
        # Count the id list, not the args array: the HARD-51 branch above
        # already materialized the filters, and array bookkeeping must
        # match what pier actually receives.
        selected=$(grep -c . "$HARD51_IDS")
    else
        selected="$available"
    fi
    echo "dry run: tasks=$TASK_PATH total=$available subset=$SUBSET selected=$selected"
    echo "dry run: binary=$BINARY config=$CONFIG concurrent=$CONCURRENT"
    exit 0
fi

cd "$BENCH_DIR"
# Pier's docker-composer calls `docker compose` under the invoking user; if
# $HOME/.docker cannot be created the verifier build dies with
# "mkdir /home/<user>/.docker: permission denied". Redirect docker's config
# dir into the workspace.
export DOCKER_CONFIG="${DOCKER_CONFIG:-$REPO_ROOT/.tmp/dockerconfig}"

# Anti-cheat egress proxy: when the host exports HTTPS_PROXY / HTTP_PROXY
# (e.g. a mitmproxy enforcing a reward-seeking blocklist), forward it into
# the agent container. A host-side loopback address is unreachable from the
# container, so retarget it at the Docker host gateway; keep every other
# host:port as given. NO_PROXY is forwarded unchanged (it excludes model
# endpoints from blocking).
EXTRA_ARGS=()
for var in HTTPS_PROXY HTTP_PROXY; do
    value="${!var:-}"
    [ -n "$value" ] || continue
    case "$value" in
        *://localhost*|*://127.0.0.1*)
            value="$(printf '%s' "$value" | sed -E 's#(://)(localhost|127\.0\.0\.1)#\1host.docker.internal#')"
            ;;
    esac
    EXTRA_ARGS+=(--ae "$var=$value")
done
if [ -n "${NO_PROXY:-}" ]; then
    EXTRA_ARGS+=(--ae "NO_PROXY=${NO_PROXY}")
fi

# Pier passes no extra_hosts of its own for Docker environments, so on
# native Linux Docker Engine host.docker.internal may not resolve inside
# the agent container. Fail before the first trial instead of mid-run.
for arg in "${EXTRA_ARGS[@]+"${EXTRA_ARGS[@]}"}"; do
    case "$arg" in
        *host.docker.internal*)
            if ! docker run --rm alpine getent hosts host.docker.internal >/dev/null 2>&1; then
                echo "proxy uses host.docker.internal, but it does not resolve inside containers." >&2
                echo "On native Linux Docker (>= 20.10) pier does not add a host-gateway mapping;" >&2
                echo "run the proxy on the host's LAN IP instead, or add host-gateway to the" >&2
                echo "compose services pier generates (see README, Anti-cheat egress proxy)." >&2
                exit 1
            fi
            break
            ;;
    esac
done

exec env PYTHONPATH="$BENCH_DIR${PYTHONPATH:+:$PYTHONPATH}" \
    "$VENV/bin/pier" run \
    -p "$TASK_PATH" \
    --agent-import-path agents.phosphor:PhosphorAgent \
    --ak "binary=$BINARY" \
    --ak "config=$CONFIG" \
    --ak "skip_model_parsing=true" \
    --ae "$API_KEY_ENV=$API_KEY" \
    "${EXTRA_ARGS[@]+"${EXTRA_ARGS[@]}"}" \
    --n-concurrent "$CONCURRENT" \
    --jobs-dir "$BENCH_DIR/jobs" \
    "${ARGS[@]+"${ARGS[@]}"}"

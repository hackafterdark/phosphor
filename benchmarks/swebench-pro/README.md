# SWE-bench Pro V2

SWE-bench Pro V2 benchmark kit for Phosphor, modeled on
`benchmarks/deepswe1.1/`. V2 (released 2026-09-22) ships **642 tasks** in
native Harbor format plus the curated **HARD-51** subset (51 tasks failed by
at least two of five frontier model families) — the subset recent adapter
benchmarks quote.

## Dataset

- Upstream: https://github.com/scaleapi/SWE-bench_Pro-os (`v2/tasks/`),
  mirrored on HuggingFace as `ScaleAI/SWE-bench_Pro` (config `default` = V2,
  `hard` = HARD-51). Cloned to `.tmp/SWE-bench_Pro-os`.
- Environments are public GHCR images
  (`ghcr.io/scaleapi/swe-bench_pro-v2:<instance_id>`, linux/amd64, anonymous
  pull), 1 CPU / 4 GB, agent timeout 3000 s (50-minute effective budget).
- The repository inside the image is at `/app`; a few tasks use `/testbed`.
  `agents/phosphor.py` probes for the right directory at setup.

## Files

| File | Purpose |
|---|---|
| `setup.sh` | Verifies the shared Pier venv (`.tmp/pier`), clones/updates the dataset repo, builds the container binary (`--build-binary`), refreshes the network-open task copy |
| `prepare_tasks.sh` | Copies the 642 V2 Harbor tasks to `tasks-open/` and patches `[agent] network_mode = "public"` where upstream declares `"no-network"` |
| `run.sh` | Launches Pier with the Phosphor agent; `--subset hard|full`, `--task <id>`, `--dry-run` |
| `score.sh` | Aggregates verifier output (`reward.txt`, or `reward.json` for tooling compatibility) into a pass rate |
| `agents/phosphor.py` | Harbor `BaseAgent` adapter: uploads binary, injects arm config, runs `phosphor run` under the V2 in-sandbox timeout; leaves the diff uncommitted for the in-container verifier |
| `arms/*.json` | Provider arms. Real arms carry literal keys and are gitignored; commit only `*.example.json` templates, which reference credentials via `${VAR:?...}` shell expansion |
| `tools/mitm_blocklist.py` | Optional mitmproxy addon: egress filter that blocks reward-seeking lookups (GitHub et al.) while keeping registries and the model API open |

## Quick start

```bash
benchmarks/swebench-pro/setup.sh --build-binary    # pier venv + dataset + binary
benchmarks/swebench-pro/run.sh --dry-run           # validate kit without launching
OLLAMA_API_KEY=... benchmarks/swebench-pro/run.sh --task <instance-id>
benchmarks/swebench-pro/score.sh
```

### Subsets

```bash
benchmarks/swebench-pro/run.sh                       # HARD-51 (default)
benchmarks/swebench-pro/run.sh --subset full         # all 642 V2 tasks
benchmarks/swebench-pro/run.sh --task <instance-id>  # single task
```

HARD-51 selection is done at run time: `run.sh` reads
`.tmp/SWE-bench_Pro-os/v2/hard51_ids.txt` and forwards the 51 instance ids as
Pier task-name filters (`-i`), so `tasks-open/` stays a single full copy of
the dataset. `--dry-run` validates the kit (venv, binary, arm config, task
counts) and launches nothing.

### Network patching (required for hosted models)

V2 declares `[agent] network_mode = "no-network"` in every `task.toml`, which
blocks Ollama Cloud / OpenRouter calls — the agent fails instantly with
`network is unreachable`. `prepare_tasks.sh` (run automatically by
`setup.sh`) copies the tasks to `tasks-open/` with `network_mode = "public"`;
`run.sh` uses that copy by default. The verifier environments are separate
containers and grade offline regardless.

## Anti-cheat egress proxy (optional, host-side)

Hosted-model runs get agent egress (`network_mode = "public"`), which also
lets a reward-seeking agent fetch the reference solution from GitHub. V2's
locked protocol is stricter (`--allow-agent-host` allowlist on Modal); for
local Docker runs, block reward-seeking egress with the kit's mitmproxy
addon:

```bash
mitmdump --mode regular --listen-host 0.0.0.0 --listen-port 8080 \
    -s benchmarks/swebench-pro/tools/mitm_blocklist.py
HTTPS_PROXY=http://localhost:8080 benchmarks/swebench-pro/run.sh
```

The addon 403s github.com (and raw/media CDN variants), gitlab.com,
bitbucket.org, sourcegraph.com, grep.app, searchcode.com, and live issue
trackers, while package registries (pypi, npm, proxy.golang.org, crates.io)
and the model API stay open. Behavior is identical to the DeepSWE kit:
`run.sh` forwards host `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY` into the agent
container (retargeting loopback at `host.docker.internal`, with a resolution
pre-flight check), and `agents/phosphor.py` uploads and trusts
`~/.mitmproxy/mitmproxy-ca-cert.pem` when present. Pier's built-in
`network_allowlist` only works for `no-network` tasks, so a blocklist over an
open network must ride on an external proxy.

## Scoring

Aggregate pass rate = resolved / submitted (`score.sh`). Per the locked
protocol rules: timeouts and context-window failures count as agent
failures; provider/infra errors must be excluded — `score.sh` lists trials
without verifier output separately, and a score is only citable when that
count is 0.

Note the upstream protocol also re-grades captured diffs on pristine images
(`patch_replay`); our runs grade in-trial via the task verifier, which is
acceptable for internal capability measurements but not a leaderboard
submission.

## Notes

- V2 has **no collect hook** (`collect = []`): the verifier grades the live
  working tree inside the agent container. `agents/phosphor.py` therefore
  does **not commit** the agent's changes. `tests/test.sh` resets
  test-space with `git checkout HEAD -- <path>`, which assumes HEAD is still
  the base commit; committing would make the reset restore the agent's own
  test edits, let the hidden test_patch collide with them, and zero the
  trial. Upstream's locked agents likewise capture `git diff` without
  committing.
- The verifier resets the full test-code surface to base before applying
  its test patch. If the agent *adds* files under those paths (e.g. writes
  its own regression tests into an existing test module), the test patch
  can fail to apply and the trial scores 0 — check
  `verifier/test-stdout.txt` for `patch does not apply` before blaming the
  model. This is graded behavior, not an infra failure. The adapter
  prefixes the instruction with a do-not-edit-tests guard (standard
  SWE-bench harness convention) so agents stay on source changes.
- The binary must be the bullseye-built container binary
  (`.tmp/phosphor-cgo-231`); host builds fail on glibc 2.35 images.
- `run.sh` forces `DOCKER_CONFIG` into `.tmp/dockerconfig` — the verifier
  build dies with `mkdir ~/.docker: permission denied` on hosts where
  `$HOME` is restricted.
- The agent installs language servers into the container before the run
  (gopls / typescript-language-server / pyright / rust-analyzer), gated on
  the repo markers `go.mod`, `package.json`/`*.ts`, `pyproject.toml`/`setup.py`,
  and `Cargo.toml`. Installs are best-effort: a failure degrades that trial
  to no-LSP; the per-trial `lsp_setup` metadata records the outcome.
- The upstream locked protocol additionally disables web-fetch tools and
  allowlists only the model host. Our local runs cannot replicate the
  Modal-hosted allowlist; treat proxied runs as the closest equivalent and
  validate the blocklist end-to-end (e.g. `curl` a blocked URL from inside a
  trial container) before quoting any score from such a run.
- Disk: concurrency is capped at 2 by default — each trial environment is a
  multi-GB image and sweeps leave images behind. Between runs (or when a run
  dies), reclaim with `docker image prune -f`; check pressure with
  `docker system df`.

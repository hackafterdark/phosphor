"""Phosphor agent adapter for Pier (SWE-bench Pro V2).

Register with:

    pier run --agent-import-path agents.phosphor:PhosphorAgent ...

The agent uploads the host-built Phosphor binary into the environment,
injects the arm config, and runs `phosphor run` headlessly under the V2
3000-second agent budget. The working tree is left uncommitted: V2's
verifier grades it in-container (no collect hook), and its test-space
reset assumes HEAD is still the base commit. Token usage is pulled from
the Phosphor session database and reported through the Pier AgentContext.

V2 images check the repository out at /app (a few use /testbed), so the
repo root is probed once during setup rather than hardcoded.
"""

import asyncio
import os
import re
import shlex
import sqlite3
import tempfile
from pathlib import Path
from typing import Any

from pier.agents.base import BaseAgent
from pier.environments.base import BaseEnvironment
from pier.models.agent.context import AgentContext

_REMOTE_BINARY = "/usr/local/bin/phosphor"
_REMOTE_CONFIG = "/tmp/phosphor-arm"
_REMOTE_PROMPT = "/tmp/phosphor-prompt.txt"
# V2 README: repository is at /app, a few tasks use /testbed.
_REPO_CANDIDATES = ("/app", "/testbed")
# V2 protocol budget, matched to the locked upstream agents: the run is
# capped in-sandbox (budget - 60 s) so a partial patch is still captured
# and graded instead of losing the trial to a client-side timeout.
_TIMEOUT_SEC = 3000


class PhosphorAgent(BaseAgent):
    """Runs the Phosphor CLI headlessly inside a Pier environment."""

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        # binary: host path to the Phosphor executable (required).
        # config: host path to a phosphor.json arm config (optional; when
        #         omitted the image/env must already resolve a provider).
        self.binary_path = Path(kwargs.pop("binary", "")).resolve()
        if not self.binary_path.is_file():
            raise ValueError(f"binary kwarg must point at a built phosphor binary: {self.binary_path}")
        config = kwargs.pop("config", None)
        self.config_path = Path(config).resolve() if config else None
        if self.config_path is not None and not self.config_path.is_file():
            raise ValueError(f"config kwarg must point at a phosphor.json file: {self.config_path}")
        self._lsp_status: tuple[int, str] | None = None
        self._repo_dir = _REPO_CANDIDATES[0]
        # Whether the host mitmproxy CA made it into the container. When
        # the upload fails (host file unreadable by the docker daemon, no
        # proxy running, ...) the run degrades to direct egress rather
        # than routing through a proxy whose CA the container cannot
        # validate.
        self._proxy_ca_ready = False
        self._mitm_present = (
            Path.home() / ".mitmproxy" / "mitmproxy-ca-cert.pem"
        ).is_file()
        # Pier forwards --ae values as an extra_env keyword. Record it here
        # rather than relying on the base class to expose it, so provider
        # credentials reach the container regardless of how the base agent
        # stores constructor arguments. It is still forwarded untouched.
        self.extra_env = dict(kwargs.get("extra_env") or {})
        super().__init__(*args, **kwargs)

    @staticmethod
    def name() -> str:
        return "phosphor"

    def version(self) -> str | None:
        return None

    async def setup(self, environment: BaseEnvironment) -> None:
        # V2 images are inconsistent about the repo dir; probe once.
        probe = await environment.exec(
            "test -d /app && echo /app || { test -d /testbed && echo /testbed; }",
            timeout_sec=60,
        )
        detected = (probe.stdout or "").strip()
        self._repo_dir = detected if detected in _REPO_CANDIDATES else _REPO_CANDIDATES[0]

        await environment.upload_file(self.binary_path, _REMOTE_BINARY)
        await environment.exec(f"chmod +x {_REMOTE_BINARY}", timeout_sec=60)

        if self.config_path is not None:
            await environment.upload_dir(self.config_path.parent, _REMOTE_CONFIG)
            await environment.exec(
                f"mv {_REMOTE_CONFIG}/{self.config_path.name} {_REMOTE_CONFIG}/phosphor.json",
                timeout_sec=60,
            )

        # The agent's diff lives in the working tree, but the verifier
        # scripts still shell out to git on it; register the directory as
        # safe and pin an identity so tooling never dies on attribution.
        await environment.exec(
            "git config --global --add safe.directory " + self._repo_dir
            + " && git config --global user.email phosphor@bench.local"
            " && git config --global user.name phosphor",
            timeout_sec=60,
        )

        # Phosphor auto-starts LSP servers whose binaries are on PATH and
        # whose root markers (go.mod, Cargo.toml, package.json) are in the
        # workspace. GHCR task images ship the toolchain but not the
        # language servers, so install them here — gated on the repo
        # markers so each trial only pays for what it needs.
        mitm_ca = Path.home() / ".mitmproxy" / "mitmproxy-ca-cert.pem"
        if mitm_ca.is_file():
            try:
                await environment.upload_file(mitm_ca, "/tmp/mitmproxy-ca-cert.pem")
                await environment.exec(
                    "mkdir -p /usr/local/share/ca-certificates /etc/ssl/certs"
                    " && cp /tmp/mitmproxy-ca-cert.pem /usr/local/share/ca-certificates/mitmproxy.crt"
                    " && cat /tmp/mitmproxy-ca-cert.pem >> /etc/ssl/certs/ca-certificates.crt"
                    " && (update-ca-certificates 2>/dev/null || update-ca-trust 2>/dev/null || true)",
                    timeout_sec=60,
                )
                self._proxy_ca_ready = True
            except Exception:  # noqa: BLE001 - proxy CA is optional; degrade to direct egress
                pass

        await self._install_language_servers(environment)

    async def _install_language_servers(
        self, environment: BaseEnvironment
    ) -> None:
        """Best-effort LSP setup; a failure degrades to no-LSP, never a failed trial."""
        script = (
            f"cd {self._repo_dir} || exit 0; "
            # Go: gopls (skip when the Go toolchain is too old to build it).
            "if test -f go.mod && ! command -v gopls >/dev/null; then "
            "go install golang.org/x/tools/gopls@latest >/dev/null 2>&1; "
            "mv -n \"$(go env GOPATH)\"/bin/gopls /usr/local/bin/ 2>/dev/null || true; fi; "
            # Node/TypeScript: typescript + typescript-language-server.
            "if { test -f package.json || ls *.ts >/dev/null 2>&1 "
            "|| find . -maxdepth 3 -name '*.ts' -print -quit | grep -q .; } "
            "&& ! command -v typescript-language-server >/dev/null; then "
            "npm install -g typescript typescript-language-server >/dev/null 2>&1; fi; "
            # Python: pyright pulls its own node runtime via npm if present,
            # else the pip wheel ships it.
            "if { test -f pyproject.toml || test -f setup.py || test -f setup.cfg "
            "|| find . -maxdepth 2 -name '*.py' -print -quit | grep -q .; } "
            "&& ! command -v pyright-langserver >/dev/null; then "
            "pip install --quiet --disable-pip-version-check pyright 2>&1 "
            "| tail -1 || true; fi; "
            # Rust: rust-analyzer prebuilt binary, cargo build as fallback.
            # rustup images ship a rust-analyzer shim whose component may be
            # uninstalled, so probe with --version instead of command -v.
            "if test -f Cargo.toml && ! rust-analyzer --version >/dev/null 2>&1; then "
            "if command -v wget >/dev/null || command -v curl >/dev/null; then "
            "wget -qO /tmp/ra.gz "
            "https://github.com/rust-lang/rust-analyzer/releases/latest/download/rust-analyzer-x86_64-unknown-linux-gnu.gz "
            "|| curl -fsSL -o /tmp/ra.gz "
            "https://github.com/rust-lang/rust-analyzer/releases/latest/download/rust-analyzer-x86_64-unknown-linux-gnu.gz; "
            "gunzip -c /tmp/ra.gz > /usr/local/bin/rust-analyzer "
            "&& chmod +x /usr/local/bin/rust-analyzer "
            # Remove the dead rustup shim so PATH lookup finds the binary.
            "&& { rm -f \"$(command -v rust-analyzer)\" 2>/dev/null || true; }; "
            "else cargo install rust-analyzer --locked >/dev/null 2>&1; fi; fi; "
            "true"
        )
        lsp_env = self._proxy_ca_env()
        bounded_script = (
            "if command -v timeout >/dev/null 2>&1; then "
            f"timeout 60 sh -c {shlex.quote(script)}; "
            "else "
            f"sh -c {shlex.quote(script)}; "
            "fi"
        )
        try:
            result = await environment.exec(
                f"sh -c {shlex.quote(bounded_script)}", env=lsp_env, timeout_sec=90
            )
            self._lsp_status = (result.return_code, (result.stderr or "")[-500:])
        except Exception as exc:
            self._lsp_status = (-1, f"lsp setup skipped: {exc}")

    def _proxy_ca_env(self) -> dict[str, str]:
        """CA-trust and proxy variables for in-container egress.

        The CA half activates only when the host mitmproxy CA exists
        (anti-cheat proxy in use) and was successfully installed into the
        container during setup. The proxy half mirrors the host's
        HTTPS_PROXY / HTTP_PROXY / NO_PROXY into the container; a
        host-side loopback address is retargeted at the Docker host
        gateway because container loopback is not the host loopback.
        """
        env: dict[str, str] = {}
        if self._proxy_ca_ready:
            env.update(
                {
                    "SSL_CERT_FILE": "/etc/ssl/certs/ca-certificates.crt",
                    "REQUESTS_CA_BUNDLE": "/tmp/mitmproxy-ca-cert.pem",
                    "PIP_CERT": "/tmp/mitmproxy-ca-cert.pem",
                    "NODE_EXTRA_CA_CERTS": "/tmp/mitmproxy-ca-cert.pem",
                    "NPM_CONFIG_CAFILE": "/tmp/mitmproxy-ca-cert.pem",
                    # Deno ignores SSL_CERT_FILE; it trusts the platform
                    # store, which holds the proxy CA once installed.
                    "DENO_TLS_CA_STORE": "system",
                }
            )
        for var in ("HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"):
            if not (self._proxy_ca_ready or self._mitm_present):
                # CA present but not installed: route direct rather than
                # proxying traffic the container cannot TLS-validate.
                break
            value = os.environ.get(var) or os.environ.get(var.lower())
            if value:
                value = re.sub(
                    r"(://)(localhost|127\.0\.0\.1)", r"\1host.docker.internal", value
                )
                env[var] = value
        return env

    async def run(
        self,
        instruction: str,
        environment: BaseEnvironment,
        context: AgentContext,
    ) -> None:
        env: dict[str, str] = {}
        if self.config_path is not None:
            # PHOSPHOR_GLOBAL_CONFIG points at the config *directory*; the
            # CLI appends phosphor.json itself.
            env["PHOSPHOR_GLOBAL_CONFIG"] = _REMOTE_CONFIG
            env["PHOSPHOR_GLOBAL_DATA"] = "/tmp/phosphor-data"
            env["PHOSPHOR_CACHE_DIR"] = "/tmp/phosphor-cache"
        env["PHOSPHOR_DISABLE_PROVIDER_AUTO_UPDATE"] = "1"
        env.update(self._proxy_ca_env())
        if self._proxy_ca_ready:
            env["GIT_SSL_CAINFO"] = "/tmp/mitmproxy-ca-cert.pem"
        # Pier forwards anything passed via --ae into extra_env; copy the
        # provider credentials the arm config expects (e.g. OLLAMA_API_KEY).
        env.update(self.extra_env)

        # Feed the instruction through a file + stdin, never argv: markdown
        # rules in the problem statement otherwise arrive as CLI flags.
        # V2 protocol hygiene: the verifier resets test-space to base and
        # applies the hidden test_patch itself. Agents that edit existing
        # test files or fixtures collide with that patch (and upstream's
        # verifier reverts such edits anyway), so steer the agent to source
        # changes only. This is the standard SWE-bench harness convention.
        guard = (
            "IMPORTANT: Only modify source code. Do not edit, add, or "
            "delete existing test files or test fixtures; the evaluation "
            "harness supplies its own tests.\n\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            prompt_file = Path(tmp) / "prompt.txt"
            prompt_file.write_text(guard + instruction, encoding="utf-8")
            await environment.upload_file(prompt_file, _REMOTE_PROMPT)

        model_arg = f" --model {self.model_name}" if self.model_name else ""
        # Stream combined stdout/stderr to /logs/agent/phosphor.log so
        # hung or timed-out trials leave evidence behind; pipefail keeps
        # phosphor's exit code (not tee's) as the command result.
        inner = (
            f"{_REMOTE_BINARY} --cwd {self._repo_dir} --yolo run --quiet{model_arg}"
            f" < {_REMOTE_PROMPT}"
        )
        # Locked-protocol parity: cap the run in-sandbox (budget - 60 s) so
        # a partial patch is still captured and graded. timeout returns 124
        # on expiry; the verifier grades the working tree regardless.
        budget = int(getattr(self, "_timeout_sec", None) or _TIMEOUT_SEC) - 60
        if budget > 0:
            capped = "timeout -k 30 " + str(budget) + " bash -c " + shlex.quote(inner)
        else:
            capped = inner
        # Watchdog: if the model endpoint dies or the agent stalls, the
        # in-sandbox timeout would still consume the full budget with an
        # empty diff. Kill the run when the session database shows no
        # progress (no token_usage rows for 20 min, or a flat row count
        # for 10 min).
        db_path = f"{self._repo_dir}/.phosphor/phosphor.db"
        count_probe = (
            "python3 -c 'import sqlite3,sys; c=sqlite3.connect(sys.argv[1]);"
            " q=open(sys.argv[2]).read().strip(); print(c.execute(q).fetchone()[0])'"
            " " + shlex.quote(db_path)
            + " /tmp/phosphor-watch/count.sql 2>/dev/null || echo 0"
        )
        watchdog_script = (
            "#!/bin/sh\n"
            "AP=${APID:-}; [ -n \"$AP\" ] || exit 0\n"
            "while :; do\n"
            "  c=$( " + count_probe + " )\n"
            "  n=0\n"
            "  while [ \"$n\" -lt 1200 ]; do\n"
            "    sleep 10\n"
            "    c2=$( " + count_probe + " )\n"
            "    if [ \"$c2\" != \"$c\" ]; then c=$c2; n=0; else n=$((n + 10)); fi\n"
            "    [ \"$n\" -ge 1200 ] && break\n"
            "  done\n"
            "  kill -TERM -\"$AP\" 2>/dev/null\n"
            "done\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            watch_path = Path(tmp) / "phosphor-watchdog.sh"
            watch_path.write_text(watchdog_script, encoding="utf-8")
            sql_path = Path(tmp) / "count.sql"
            sql_path.write_text("select count(*) from token_usage\n", encoding="utf-8")
            await environment.exec("mkdir -p /tmp/phosphor-watch", timeout_sec=30)
            await environment.upload_file(watch_path, "/tmp/phosphor-watch/watchdog.sh")
            await environment.upload_file(sql_path, "/tmp/phosphor-watch/count.sql")
        command = (
            "set -o pipefail; mkdir -p /logs/agent; "
            "setsid sh -c " + shlex.quote(capped)
            + " >/logs/agent/phosphor.log 2>&1 & "
            "ap=$!; "
            "if command -v python3 >/dev/null 2>&1; then "
            "APID=$ap setsid sh /tmp/phosphor-watch/watchdog.sh & wp=$!; "
            "else wp=; fi; "
            "wait $ap; rc=$?; "
            "[ -n \"${wp:-}\" ] && kill $wp 2>/dev/null; "
            "set +m; exit $rc"
        )
        result = await environment.exec(
            command,
            cwd=self._repo_dir,
            env=env,
            timeout_sec=None,
        )
        context.metadata = {
            "agent_return_code": result.return_code,
            "agent_stdout_tail": (result.stdout or "")[-2000:],
            "agent_stderr_tail": (result.stderr or "")[-2000:],
            "lsp_setup": self._lsp_status,
            "repo_dir": self._repo_dir,
        }

        # V2 has no collect hook (task.toml "collect = []"): the verifier
        # grades the live working tree inside this container. Do NOT commit
        # the agent's changes. tests/test.sh resets test-space with
        # "git checkout HEAD -- <path>", which assumes HEAD is still the
        # base commit; a commit here would make the reset restore the
        # agent's own test edits, let the hidden test_patch collide with
        # them, and zero the trial (observed on the ansible smoke task).
        # Upstream's locked agents likewise capture "git diff" without
        # committing.
        context.metadata["agent_diff_stat"] = (
            await environment.exec(
                f"cd {self._repo_dir} && git diff --stat HEAD | tail -5",
                timeout_sec=60,
            )
        ).stdout

        await self._record_token_usage(environment, context, env)

    async def _record_token_usage(
        self,
        environment: BaseEnvironment,
        context: AgentContext,
        env: dict[str, str],
    ) -> None:
        # The session database lives in the workspace .phosphor dir;
        # PHOSPHOR_GLOBAL_DATA only relocates global data, not this file.
        with tempfile.TemporaryDirectory() as tmp:
            local_db = Path(tmp) / "phosphor.db"
            try:
                await environment.download_file(
                    f"{self._repo_dir}/.phosphor/phosphor.db", local_db
                )
            except Exception:  # noqa: BLE001 - usage accounting must never fail a trial
                return
            for _ in range(10):
                if local_db.exists():
                    break
                await asyncio.sleep(0.5)
            if not local_db.exists():
                return
            try:
                conn = sqlite3.connect(local_db)
                row = conn.execute(
                    "select coalesce(sum(prompt_tokens), 0),"
                    " coalesce(sum(completion_tokens), 0), count(*)"
                    " from token_usage"
                ).fetchone()
                conn.close()
            except sqlite3.Error:
                return
        context.n_input_tokens = int(row[0])
        context.n_output_tokens = int(row[1])
        if context.metadata is None:
            context.metadata = {}
        context.metadata["model_calls"] = int(row[2])

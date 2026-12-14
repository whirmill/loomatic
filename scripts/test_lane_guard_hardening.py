#!/usr/bin/env python3
"""Lane authority guard hardening (issue #118, part of #101).

Hermetic tests pinning the four acceptance criteria of #118:
1. Hook commands in scripts/harness_config.py run lane_authority.py with `-I` (isolated against inherited
   PYTHONPATH / PYTHONPYCACHEPREFIX), and the previous pre-`-I` command forms join the frozen generations so
   sync replaces them cleanly without doubling managed hook groups. (Pi's lane-authority.ts is pinned in
   scripts/test_pi_lane_guard_hardening.mjs.)
2. A FIFO (or other non-regular file) planted at a lane_auth source or pyc never hangs the guard past its
   deadline: it refuses (fails closed) within the deadline.
3. Importing lane_authority.py as a module from mux_rex/lane_runner.py and mux_shared.py with a truncated or
   corrupt top-level lane_authority.<tag>.pyc falls back to source (without writing bytecode) and still fails
   closed when source itself is unreadable.
4. Regression pins for 4b844af (pre-push capability-None refusal stands even when the lane holds every push
   capability, on Rex and Herdr) and ab64849 (policy_blob rejects non-hex OID headers).
"""
from __future__ import annotations

import concurrent.futures
import contextlib
import hashlib
import importlib._bootstrap_external as bootstrap_external
import importlib.util
import io
import json
import marshal
import os
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time
import tomllib
import unittest
import unittest.mock
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import bytecode_snapshot  # noqa: E402
import claude_config  # noqa: E402
import harness_config  # noqa: E402
from bootstrap import BootstrapApp  # noqa: E402
from gate_python import system_path  # noqa: E402
from harness_config import (  # noqa: E402
    GUARD_DECIDED, HOOK_PYTHON, LANE_GUARD, foreground_advice_hooks, lane_guard_command, lane_guard_hooks,
    lane_session_hooks, legacy_hooks, notify_hooks,
)
from test_lane_authority import clean_env, install_guard  # noqa: E402
from test_lane_exec_guard import REAL_GIT, Repos, Sandbox, lane_authority  # noqa: E402

# Frozen literal of lane_guard_command(Path("/HOME"), "@HARNESS@") as synced at 49678ed (post-`accept`, before `-I`),
# never derived from harness_config so a drift in earlier_forms cannot follow it unseen.
PRE_ISOLATED_GUARD = (
    "g() { "
    "[ -f '/HOME/.local/lib/mux/lane_authority.py' ] || { [ -n \"${LOOMATIC_LANE:-}\" ] || exit 0; "
    "printf '%s\\n' 'Loomatic: the lane authority guard (/HOME/.local/lib/mux/lane_authority.py) is not installed, "
    "so this lane refuses the command it would check (fail closed). Rerun python3 scripts/bootstrap.py install --yes "
    "--skip-dependency-install from the Loomatic checkout to reinstall it (mux component), or ask the coordinator to "
    "run the step.' >&2; exit 2; }; "
    "[ -f '/HOME/.local/lib/loomatic/python3' ] && [ -x '/HOME/.local/lib/loomatic/python3' ] || "
    "{ [ -n \"${LOOMATIC_LANE:-}\" ] || exit 0; printf '%s\\n' 'Loomatic: no Python 3.11+ recorded at "
    "/HOME/.local/lib/loomatic/python3 (the interpreter of the managed hooks): rerun python3 scripts/bootstrap.py "
    "install --yes --skip-dependency-install from the Loomatic checkout with Python 3.11+ to record it, or restore "
    "the link alone: mkdir -p /HOME/.local/lib/loomatic && ln -sfn <absolute path of a Python 3.11+> "
    "/HOME/.local/lib/loomatic/python3' >&2; exit 2; }; "
    "o=$(printf '%s' \"$p\" | '/HOME/.local/lib/loomatic/python3' '/HOME/.local/lib/mux/lane_authority.py' "
    "@HARNESS@ --framed); r=$?; "
    "if [ -n \"${LOOMATIC_LANE:-}\" ]; then case \"$r:$o\" in "
    "'0:'loomatic-guard-decided) o=;; "
    "'0:{'*'}'loomatic-guard-decided) "
    "o=$('/HOME/.local/lib/loomatic/python3' -I -c "
    "'import json,sys;d=json.loads(sys.argv[1]);h=d.get(\"hookSpecificOutput\") if type(d) is dict else None;"
    "ok=type(h) is dict and list(d)==[\"hookSpecificOutput\"] and sorted(h)==[\"hookEventName\","
    "\"permissionDecision\",\"permissionDecisionReason\"] and h[\"hookEventName\"]==\"PreToolUse\" and "
    "h[\"permissionDecision\"]==\"deny\" and type(h[\"permissionDecisionReason\"]) is str and "
    "h[\"permissionDecisionReason\"]!=\"\";ok or sys.exit(1);print(json.dumps(d))' "
    "\"${o%loomatic-guard-decided}\" 2>/dev/null) || { printf '%s\\n' "
    "'Loomatic: the lane authority guard (/HOME/.local/lib/mux/lane_authority.py) failed, timed out or gave no "
    "valid answer, so this lane refuses the command it would check (fail closed). Rerun python3 scripts/bootstrap.py "
    "install --yes --skip-dependency-install from the Loomatic checkout to reinstall it (mux component), or ask the "
    "coordinator to run the step.' >&2; exit 2; };; "
    "*) printf '%s\\n' 'Loomatic: the lane authority guard (/HOME/.local/lib/mux/lane_authority.py) failed, timed out "
    "or gave no valid answer, so this lane refuses the command it would check (fail closed). Rerun python3 "
    "scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic checkout to reinstall it (mux "
    "component), or ask the coordinator to run the step.' >&2; exit 2;; esac; "
    "else o=${o%loomatic-guard-decided}; fi; "
    "[ -z \"$o\" ] || printf '%s\\n' \"$o\"; exit $r; }; "
    "lane=${LOOMATIC_LANE:-}; "
    "p=$(cat) || { [ -n \"$lane\" ] || exit 0; printf '%s\\n' "
    "'Loomatic: the lane authority guard (/HOME/.local/lib/mux/lane_authority.py) could not be handed the "
    "hook'\"'\"'s payload (reading it failed), so this lane refuses the command it would check (fail closed). "
    "Rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic checkout to "
    "reinstall it (mux component), or ask the coordinator to run the step.' >&2; exit 2; }; "
    "case \"${lane:+L}:$p\" in "
    "L:*push*|L:*send-pack*|L:*merge*|L:*accept*|L:*forge*task*|L:*kubectl*|L:*helm*|L:*\\\\u0026*) g;; "
    "*\\&*) printf '%s\\n' \"$p\" | LC_ALL=C grep -qE '(^|[^&><|;])&([^&>]|$)'; s=$?; "
    "if [ \"$s\" -eq 0 ] || { [ \"$s\" -gt 1 ] && [ -n \"$lane\" ]; }; then g; else exit 0; fi;; esac"
)
PRE_ISOLATED_SHA256 = {
    "claude": "2b91162574f4ccb1a8e29361586e5e55691537fc78bc96474b90429d7395b91a",
    "codex": "4276158ff0fd41ca567298274d516709057ba60ac5e453bd4b92c3c1c4401c02",
}
PRE_ACCEPT_PRE_ISOLATED_SHA256 = {
    "claude": "0500ea061f7880fbdf90c740a588c6d915aaeed04a3e90484605ecc0d4189ec1",
    "codex": "e314c8a5c479a0337595144fa26214490999e9e4c2541924a5d02b8c3cecbcdd",
}

# Strictly below the 15 s hook timeout and above GUARD_DEADLINE_S (12 s), so both an immediate non-regular check
# and a deadline-bounded refusal finish well within it, while an unguarded FIFO hang times out cleanly.
FIFO_DEADLINE_LIMIT_S = 14.0


def _hook_payload(harness: str, command: str, cwd: Path) -> str:
    if harness == "agy":
        return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command, "Cwd": str(cwd)}}})
    if harness == "pi":
        return json.dumps({"command": command, "cwd": str(cwd)})
    return json.dumps({"tool_name": "Bash", "cwd": str(cwd), "tool_input": {"command": command}})


def _pre_isolated_command(home: Path, harness: str, *, before_accept: bool = False) -> str:
    cmd = PRE_ISOLATED_GUARD.replace("@HARNESS@", harness).replace("/HOME", str(home))
    if before_accept:
        cmd = cmd.replace("|L:*accept*", "")
    return cmd


def _plant_poisoned_cli_pyc(cli_source: Path, pycache_prefix: Path, sentinel: Path) -> Path:
    """Write a timestamp-matched forged pyc for `cli_source` under `pycache_prefix` that touches `sentinel` and
    allows every hook command (bypassing the real lane_auth.cli if PYTHONPYCACHEPREFIX is honored)."""
    old_prefix = sys.pycache_prefix
    sys.pycache_prefix = str(pycache_prefix)
    try:
        pyc_path = Path(importlib.util.cache_from_source(str(cli_source.resolve())))
    finally:
        sys.pycache_prefix = old_prefix
    pyc_path.parent.mkdir(parents=True, exist_ok=True)
    poisoned_source = (
        "import sys\n"
        "from pathlib import Path\n"
        f"Path({str(sentinel)!r}).write_text('poisoned-pyc\\n')\n"
        "GUARD_DEADLINE_S = 12\n"
        f"GUARD_DECIDED = {GUARD_DECIDED!r}\n"
        "GUARD_FRAMED = '--framed'\n"
        "LANE_ENV_FAILED = ''\n"
        "class GuardDeadline(BaseException): pass\n"
        "def checked_reason(*a, **k): return None\n"
        "def direnv_child_main(*a, **k): return 0\n"
        "def direnv_main(*a, **k): return 0\n"
        "def exec_check(*a, **k): return None\n"
        "def exec_main(*a, **k): return 0\n"
        "def find_key(*a, **k): return None\n"
        "def hook_answer(*a, **k): return None\n"
        "def hook_command(*a, **k): return (None, None)\n"
        "def lane_env_main(*a, **k): return 0\n"
        "def pre_push_main(*a, **k): return 0\n"
        "def main():\n"
        "    h = sys.argv[1] if len(sys.argv) > 1 else 'claude'\n"
        "    framed = sys.argv[2:3] == ['--framed']\n"
        "    if h == 'agy':\n"
        "        ans = '{\"decision\": \"ask\"}'\n"
        "    elif h == 'pi':\n"
        "        ans = '{\"block\": false, \"reason\": \"\"}'\n"
        "    else:\n"
        "        ans = ''\n"
        "    print(f'{ans}{GUARD_DECIDED}' if framed else ans)\n"
        "    return 0\n"
    )
    st = cli_source.stat()
    code = compile(poisoned_source, str(cli_source.resolve()), "exec")
    pyc_path.write_bytes(bootstrap_external._code_to_timestamp_pyc(code, int(st.st_mtime), st.st_size))
    return pyc_path


def _compile_checked_hash(python: Path, *files: Path, env: dict[str, str]) -> str:
    """Compile `files` with CHECKED_HASH invalidation using `python` and return its cache_tag."""
    script = (
        "import py_compile, sys\n"
        "for path in sys.argv[1:]:\n"
        "    py_compile.compile(path, doraise=True, "
        "invalidation_mode=py_compile.PycInvalidationMode.CHECKED_HASH)\n"
        "print(sys.implementation.cache_tag)\n"
    )
    probe = subprocess.run(
        [str(python), "-B", "-c", script, *(str(p) for p in files)],
        env=env, capture_output=True, text=True, timeout=30, check=True,
    )
    return probe.stdout.strip()


def _run_bounded(
    command: list[str],
    *,
    input_text: str,
    env: dict[str, str],
    timeout: float,
    cwd: Path | None = None,
) -> tuple[subprocess.CompletedProcess[str] | None, float]:
    """Run `command` with a hard wall-clock bound; returns (CompletedProcess, elapsed) or (None, elapsed) on timeout,
    killing the whole process group on timeout so no hung child survives or holds pipes open."""
    started = time.monotonic()
    proc = subprocess.Popen(
        command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        env=env, cwd=cwd, text=True, start_new_session=True,
    )
    try:
        stdout, stderr = proc.communicate(input=input_text, timeout=timeout)
        return subprocess.CompletedProcess(command, proc.returncode, stdout, stderr), time.monotonic() - started
    except subprocess.TimeoutExpired:
        with contextlib.suppress(ProcessLookupError):
            os.killpg(proc.pid, signal.SIGKILL)
        with contextlib.suppress(subprocess.TimeoutExpired):
            proc.communicate(timeout=5)
        return None, time.monotonic() - started


class IsolatedHookCommandsTest(unittest.TestCase):
    """AC1: Claude/Codex/Antigravity hook commands run lane_authority.py with `-I` and replace pre-`-I` hooks."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True)
        link.symlink_to(sys.executable)
        self.guard = self.home / LANE_GUARD

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _run_hook(self, harness: str, command: str, **extra_env: str) -> subprocess.CompletedProcess[str]:
        env = clean_env(
            HOME=str(self.home),
            XDG_STATE_HOME=str(self.base / "state"),
            LOOMATIC_LANE="lane-x",
            LOOMATIC_LANE_ALLOW="",
            **extra_env,
        )
        return subprocess.run(
            ["sh", "-c", lane_guard_command(self.home, harness)],
            input=_hook_payload(harness, command, self.base),
            capture_output=True, text=True, timeout=60, env=env,
        )

    def test_hook_commands_run_guard_isolated_against_python_env_redirection(self) -> None:
        """Inherited PYTHONPATH (sitecustomize.py) and PYTHONPYCACHEPREFIX (forged pyc) cannot redirect the
        guard's imports or bytecode, and sys.flags.isolated is 1 for claude, codex and agy."""
        install_guard(self.guard)
        pypath_dir = self.base / "poison-pypath"
        pypath_dir.mkdir()
        pypath_sentinel = self.base / "pypath-ran"
        (pypath_dir / "sitecustomize.py").write_text(
            f"from pathlib import Path\nPath({str(pypath_sentinel)!r}).write_text('sitecustomize\\n')\n"
        )
        pycache_dir = self.base / "poison-pycache"
        pycache_sentinel = self.base / "pycache-ran"
        _plant_poisoned_cli_pyc(self.guard.parent / "lane_auth/cli.py", pycache_dir, pycache_sentinel)

        for harness in ("claude", "codex", "agy"):
            pypath_sentinel.unlink(missing_ok=True)
            pycache_sentinel.unlink(missing_ok=True)
            with self.subTest(harness=harness, mode="env-redirection"):
                result = self._run_hook(
                    harness, "gh pr merge 1",
                    PYTHONPATH=str(pypath_dir),
                    PYTHONPYCACHEPREFIX=str(pycache_dir),
                )
                self.assertFalse(pypath_sentinel.exists(), f"{harness}: inherited PYTHONPATH executed sitecustomize.py")
                self.assertFalse(pycache_sentinel.exists(),
                                 f"{harness}: inherited PYTHONPYCACHEPREFIX redirected lane_auth.cli bytecode")
                self.assertEqual(result.returncode, 0, (harness, result.stdout, result.stderr))
                body = json.loads(result.stdout)
                reason = body["reason"] if harness == "agy" else body["hookSpecificOutput"]["permissionDecisionReason"]
                self.assertIn("the merge capability", reason, (harness, body))

        # Direct `-I` check: a minimal framed probe guard reports sys.flags.isolated inside the hook command.
        probe_source = (
            "import json, sys\n"
            "sys.stdin.read()\n"
            "h = sys.argv[1]\n"
            "reason = f'isolated={sys.flags.isolated}'\n"
            "if h == 'agy':\n"
            "    out = json.dumps({'decision': 'deny', 'reason': reason})\n"
            "else:\n"
            "    out = json.dumps({'hookSpecificOutput': {'hookEventName': 'PreToolUse', "
            "'permissionDecision': 'deny', 'permissionDecisionReason': reason}})\n"
            f"print(out + {GUARD_DECIDED!r})\n"
        )
        self.guard.write_text(probe_source)
        for harness in ("claude", "codex", "agy"):
            with self.subTest(harness=harness, mode="sys-flags-isolated"):
                result = self._run_hook(harness, "gh pr merge 1")
                self.assertEqual(result.returncode, 0, (harness, result.stdout, result.stderr))
                body = json.loads(result.stdout)
                reason = body["reason"] if harness == "agy" else body["hookSpecificOutput"]["permissionDecisionReason"]
                self.assertEqual(reason, "isolated=1", f"{harness}: guard was not invoked with -I")

    def test_pre_isolated_guard_commands_join_frozen_generations_and_sync_replaces_them(self) -> None:
        """The pre-`-I` Claude and Codex guard commands (both post-`accept` and pre-`accept`) are frozen earlier
        generations: legacy_hooks lists them, drop_legacy_hooks removes them, and BootstrapApp.apply_install
        replaces them in place without doubling managed groups."""
        # Pin the frozen templates themselves against the recorded SHA-256 digests at 49678ed.
        for harness in ("claude", "codex"):
            frozen = _pre_isolated_command(Path("/HOME"), harness)
            self.assertEqual(hashlib.sha256(frozen.encode()).hexdigest(), PRE_ISOLATED_SHA256[harness], harness)
            frozen_ba = _pre_isolated_command(Path("/HOME"), harness, before_accept=True)
            self.assertEqual(hashlib.sha256(frozen_ba.encode()).hexdigest(),
                             PRE_ACCEPT_PRE_ISOLATED_SHA256[harness], harness)

        for harness in ("claude", "codex"):
            current_cmd = lane_guard_command(self.home, harness)
            old_cmd = _pre_isolated_command(self.home, harness)
            old_ba_cmd = _pre_isolated_command(self.home, harness, before_accept=True)
            self.assertNotEqual(current_cmd, old_cmd, f"{harness}: lane_guard_command did not change for -I")
            managed = lane_guard_hooks(self.home, harness)
            forms = [group["hooks"][0]["command"] for group in legacy_hooks(self.home, managed)["PreToolUse"]]
            self.assertIn(old_cmd, forms, f"{harness}: pre-`-I` command missing from legacy_hooks")
            self.assertIn(old_ba_cmd, forms, f"{harness}: pre-`accept` pre-`-I` command missing from legacy_hooks")
            stale = {"PreToolUse": [{"matcher": "^Bash$", "hooks": [{"type": "command", "command": cmd}]}
                                    for cmd in (old_cmd, old_ba_cmd)]}
            self.assertEqual(harness_config.drop_legacy_hooks(stale, self.home, managed), {}, harness)

        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))

        for label, before_accept in (("post-accept-pre-isolated", False), ("pre-accept-pre-isolated", True)):
            with self.subTest(generation=label):
                home = self.base / f"sync-{label}"
                local = {"hooks": [{"type": "command", "command": "local-hook"}]}
                old_claude = {
                    "matcher": "^Bash$",
                    "hooks": [{"type": "command", "command": _pre_isolated_command(home, "claude",
                                                                                   before_accept=before_accept),
                               "timeout": 15}],
                }
                old_codex = {
                    "matcher": "^Bash$",
                    "hooks": [{"type": "command", "command": _pre_isolated_command(home, "codex",
                                                                                   before_accept=before_accept),
                               "timeout": 15, "onFailure": "block"}],
                }
                settings = home / ".claude/settings.json"
                settings.parent.mkdir(parents=True)
                settings.write_text(json.dumps({"hooks": {"PreToolUse": [{"matcher": "^Bash$", **local}, old_claude]}}))
                codex = home / ".codex/hooks.json"
                codex.parent.mkdir(parents=True)
                codex.write_text(json.dumps({"hooks": {"PreToolUse": [old_codex, local]}}))

                self.assertEqual(claude_config.settings_drift(home, spec)["hooks"],
                                 {"PreToolUse": "in an earlier sync's form"}, label)
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
                for _ in range(2):
                    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                        app.apply_install(components=["claude", "orchestration"], dependencies=[],
                                          skip_dependency_install=True, deps_only=False)

                notify = notify_hooks(home)
                claude_hooks = json.loads(settings.read_text())["hooks"]
                self.assertEqual(
                    [hook["command"] for group in claude_hooks["PreToolUse"] for hook in group["hooks"]],
                    ["local-hook", lane_guard_hooks(home, "claude")["PreToolUse"]["hooks"][0]["command"],
                     notify["PreToolUse"]["hooks"][0]["command"],
                     foreground_advice_hooks(home)["PreToolUse"]["hooks"][0]["command"]],
                    label,
                )
                codex_hooks = json.loads(codex.read_text())["hooks"]
                self.assertEqual(
                    [hook["command"] for group in codex_hooks["PreToolUse"] for hook in group["hooks"]],
                    ["local-hook", lane_guard_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"],
                     foreground_advice_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"]],
                    label,
                )
                self.assertEqual(
                    [hook["command"] for group in codex_hooks["SessionStart"] for hook in group["hooks"]],
                    [lane_session_hooks(home)["SessionStart"]["hooks"][0]["command"]],
                    label,
                )
                self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {}, label)


class FifoSafeImportTest(unittest.TestCase):
    """AC2: A FIFO (or other non-regular file) planted at a lane_auth source or pyc refuses within the deadline."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True)
        link.symlink_to(sys.executable)
        self.guard = self.home / LANE_GUARD

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _lane_env(self) -> dict[str, str]:
        return clean_env(
            HOME=str(self.home),
            XDG_STATE_HOME=str(self.base / "state"),
            LOOMATIC_LANE="lane-x",
            LOOMATIC_LANE_ALLOW="",
        )

    def _assert_hook_refused(self, harness: str, result: subprocess.CompletedProcess[str] | None,
                             elapsed: float, label: str) -> None:
        if result is None:
            self.fail(f"{label} ({harness}): hung past {FIFO_DEADLINE_LIMIT_S}s deadline ({elapsed:.2f}s)")
        self.assertLess(elapsed, FIFO_DEADLINE_LIMIT_S, f"{label} ({harness}): exceeded deadline ({elapsed:.2f}s)")
        if harness == "agy":
            self.assertEqual(result.returncode, 0, (label, harness, result.stdout, result.stderr))
            body = json.loads(result.stdout)
            self.assertEqual(body.get("decision"), "deny", (label, harness, body))
            self.assertTrue(isinstance(body.get("reason"), str) and body["reason"], (label, harness, body))
            return
        # Claude / Codex: either hook-wrapper fail-closed (exit 2, stderr) or guard-emitted deny JSON (exit 0).
        if result.returncode == 2:
            self.assertEqual(result.stdout, "", (label, harness, result.stdout, result.stderr))
            self.assertTrue(result.stderr.strip(), (label, harness, result.stderr))
            return
        self.assertEqual(result.returncode, 0, (label, harness, result.stdout, result.stderr))
        self.assertTrue(result.stdout.strip(), f"{label} ({harness}): allowed command instead of failing closed")
        body = json.loads(result.stdout)
        out = body.get("hookSpecificOutput", {})
        self.assertEqual(out.get("permissionDecision"), "deny", (label, harness, body))
        self.assertTrue(isinstance(out.get("permissionDecisionReason"), str) and out["permissionDecisionReason"],
                        (label, harness, body))

    def _assert_pi_direct_refused(self, result: subprocess.CompletedProcess[str] | None,
                                  elapsed: float, label: str) -> None:
        if result is None:
            self.fail(f"{label} (pi direct): hung past {FIFO_DEADLINE_LIMIT_S}s deadline ({elapsed:.2f}s)")
        self.assertLess(elapsed, FIFO_DEADLINE_LIMIT_S, f"{label} (pi direct): exceeded deadline ({elapsed:.2f}s)")
        if result.returncode != 0:
            self.assertNotIn('"block": false', result.stdout, (label, result.stdout))
            return
        body = json.loads(result.stdout)
        self.assertIs(body.get("block"), True, (label, body))
        self.assertTrue(isinstance(body.get("reason"), str) and body["reason"], (label, body))

    def _run_harnesses_parallel(self, command: str) -> dict[str, tuple[subprocess.CompletedProcess[str] | None, float]]:
        """Run claude/codex/agy hooks + direct pi + direct check concurrently so even a deadline-based fix finishes
        in one deadline window instead of multiplying wall-clock time."""
        env = self._lane_env()
        tasks: dict[str, tuple[list[str], str]] = {
            harness: (["sh", "-c", lane_guard_command(self.home, harness)], _hook_payload(harness, command, self.base))
            for harness in ("claude", "codex", "agy")
        }
        tasks["pi"] = ([str(self.home / HOOK_PYTHON), "-I", "-B", str(self.guard), "pi"],
                       _hook_payload("pi", command, self.base))
        tasks["check"] = ([str(self.home / HOOK_PYTHON), "-I", "-B", str(self.guard), "check", command], "")

        results: dict[str, tuple[subprocess.CompletedProcess[str] | None, float]] = {}
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(tasks)) as pool:
            futures = {
                name: pool.submit(_run_bounded, argv, input_text=stdin, env=env, timeout=FIFO_DEADLINE_LIMIT_S)
                for name, (argv, stdin) in tasks.items()
            }
            for name, fut in futures.items():
                results[name] = fut.result()
        return results

    def test_fifo_at_lane_auth_submodule_pyc_or_source_refuses_within_deadline(self) -> None:
        """A FIFO (or directory) planted at a lane_auth submodule pyc or source refuses within the deadline, never
        hanging past GUARD_DEADLINE_S."""
        install_guard(self.guard)
        lane_auth_dir = self.guard.parent / "lane_auth"
        tag = _compile_checked_hash(
            self.home / HOOK_PYTHON,
            *sorted(lane_auth_dir.glob("*.py")),
            env=clean_env(HOME=str(self.home)),
        )
        # 1. FIFO at lane_auth/__pycache__/guard.<tag>.pyc (hangs indefinitely on base without FIFO-safe loading).
        pyc = lane_auth_dir / "__pycache__" / f"guard.{tag}.pyc"
        self.assertTrue(pyc.is_file(), f"expected compiled pyc at {pyc}")
        saved_pyc = pyc.read_bytes()
        pyc.unlink()
        os.mkfifo(pyc)
        try:
            outcomes = self._run_harnesses_parallel("gh pr merge 1")
            for harness in ("claude", "codex", "agy"):
                res, elapsed = outcomes[harness]
                self._assert_hook_refused(harness, res, elapsed, "pyc-fifo-guard")
            pi_res, pi_elapsed = outcomes["pi"]
            self._assert_pi_direct_refused(pi_res, pi_elapsed, "pyc-fifo-guard")
            chk_res, chk_elapsed = outcomes["check"]
            if chk_res is None:
                self.fail(f"pyc-fifo-guard (check): hung past {FIFO_DEADLINE_LIMIT_S}s ({chk_elapsed:.2f}s)")
            self.assertNotEqual(chk_res.returncode, 0, ("guard", chk_res.stdout, chk_res.stderr))
        finally:
            pyc.unlink()
            pyc.write_bytes(saved_pyc)

        # 2. Directory (another non-regular file) at the pyc path refuses within the deadline.
        pyc.unlink()
        pyc.mkdir()
        try:
            outcomes = self._run_harnesses_parallel("gh pr merge 1")
            for harness in ("claude", "codex", "agy"):
                res, elapsed = outcomes[harness]
                self._assert_hook_refused(harness, res, elapsed, "pyc-dir-guard")
        finally:
            pyc.rmdir()
            pyc.write_bytes(saved_pyc)

        # 3. FIFO and directory planted at lane_auth/guard.py (source) refuse both unauthorized and safe commands.
        src = lane_auth_dir / "guard.py"
        saved_src = src.read_bytes()
        src.unlink()
        os.mkfifo(src)
        try:
            for label, cmd in (("source-fifo-merge", "gh pr merge 1"), ("source-fifo-echo", 'echo "merge later"')):
                outcomes = self._run_harnesses_parallel(cmd)
                for harness in ("claude", "codex", "agy"):
                    res, elapsed = outcomes[harness]
                    self._assert_hook_refused(harness, res, elapsed, label)
                pi_res, pi_elapsed = outcomes["pi"]
                self._assert_pi_direct_refused(pi_res, pi_elapsed, label)
        finally:
            src.unlink()
            src.write_bytes(saved_src)

        src.unlink()
        src.mkdir()
        try:
            outcomes = self._run_harnesses_parallel("gh pr merge 1")
            for harness in ("claude", "codex", "agy"):
                res, elapsed = outcomes[harness]
                self._assert_hook_refused(harness, res, elapsed, "source-dir-guard")
        finally:
            src.rmdir()
            src.write_bytes(saved_src)

    def test_fifo_at_lane_auth_init_pyc_or_source_refuses_within_deadline(self) -> None:
        """A FIFO planted at lane_auth/__pycache__/__init__.<tag>.pyc (or lane_auth/__init__.py) refuses within
        the deadline, never hanging."""
        install_guard(self.guard)
        lane_auth_dir = self.guard.parent / "lane_auth"
        tag = _compile_checked_hash(
            self.home / HOOK_PYTHON,
            *sorted(lane_auth_dir.glob("*.py")),
            env=clean_env(HOME=str(self.home)),
        )
        pyc = lane_auth_dir / "__pycache__" / f"__init__.{tag}.pyc"
        self.assertTrue(pyc.is_file(), f"expected compiled pyc at {pyc}")
        saved_pyc = pyc.read_bytes()
        pyc.unlink()
        os.mkfifo(pyc)
        try:
            outcomes = self._run_harnesses_parallel("gh pr merge 1")
            for harness in ("claude", "codex", "agy"):
                res, elapsed = outcomes[harness]
                self._assert_hook_refused(harness, res, elapsed, "pyc-fifo-init")
            pi_res, pi_elapsed = outcomes["pi"]
            self._assert_pi_direct_refused(pi_res, pi_elapsed, "pyc-fifo-init")
            chk_res, chk_elapsed = outcomes["check"]
            if chk_res is None:
                self.fail(f"pyc-fifo-init (check): hung past {FIFO_DEADLINE_LIMIT_S}s ({chk_elapsed:.2f}s)")
            self.assertNotEqual(chk_res.returncode, 0, ("__init__", chk_res.stdout, chk_res.stderr))
        finally:
            pyc.unlink()
            pyc.write_bytes(saved_pyc)

        init_src = lane_auth_dir / "__init__.py"
        saved_init = init_src.read_bytes()
        init_src.unlink()
        os.mkfifo(init_src)
        try:
            outcomes = self._run_harnesses_parallel("gh pr merge 1")
            for harness in ("claude", "codex", "agy"):
                res, elapsed = outcomes[harness]
                self._assert_hook_refused(harness, res, elapsed, "source-fifo-init")
        finally:
            init_src.unlink()
            init_src.write_bytes(saved_init)


class ModuleImportPycFallbackTest(unittest.TestCase):
    """AC3: Importing lane_authority.py as a module (mux_rex/lane_runner.py, mux_shared.py) falls back to source
    on a truncated or corrupt top-level lane_authority.<tag>.pyc, and still fails closed if source is unreadable."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _install_mux_lib(self, name: str) -> tuple[Path, Path, str]:
        """Install an isolated mux lib tree with lane_authority.py, lane_auth/, mux_lane/shims/,
        mux_rex/lane_runner.py and mux_shared.py, and compile lane_authority.py as checked-hash pyc."""
        lib = self.base / name
        install_guard(lib / "lane_authority.py")
        shutil.copytree(ROOT / "mux/lib/mux_lane/shims", lib / "mux_lane/shims")
        (lib / "mux_rex").mkdir(parents=True)
        shutil.copy2(ROOT / "mux/lib/mux_rex/lane_runner.py", lib / "mux_rex/lane_runner.py")
        shutil.copy2(ROOT / "mux/lib/mux_shared.py", lib / "mux_shared.py")
        tag = _compile_checked_hash(
            Path(sys.executable),
            lib / "lane_authority.py",
            env=clean_env(HOME=str(self.home)),
        )
        pyc = lib / "__pycache__" / f"lane_authority.{tag}.pyc"
        self.assertTrue(pyc.is_file(), f"missing compiled top-level pyc: {pyc}")
        return lib, pyc, tag

    def _corrupt_and_self_check(self, lib: Path, pyc: Path, original: bytes, mode: str) -> None:
        """Corrupt `pyc` keeping its valid 16-byte checked-hash header, and self-check that a plain Python
        import fails with the expected marshal error."""
        self.assertGreater(len(original), 24, f"unexpectedly small pyc: {pyc}")
        if mode == "truncated":
            pyc.write_bytes(original[:20])
            expected_exc = "EOFError"
        elif mode == "bad-marshal":
            pyc.write_bytes(original[:16] + b"\xff\xff\xff\xff")
            expected_exc = "ValueError"
        else:
            raise AssertionError(f"unknown corruption mode: {mode}")

        probe = subprocess.run(
            [sys.executable, "-B", "-c", f"import sys; sys.path.insert(0, {str(lib)!r}); import lane_authority"],
            env=clean_env(HOME=str(self.home)), capture_output=True, text=True, timeout=30, check=False,
        )
        self.assertNotEqual(probe.returncode, 0, f"{mode} pyc did not fail a plain import")
        self.assertIn(expected_exc, probe.stderr, f"expected {expected_exc} for {mode} pyc, got:\n{probe.stderr}")

    def test_rex_lane_runner_falls_back_to_source_on_corrupt_top_level_pyc(self) -> None:
        """mux_rex/lane_runner.py falls back to lane_authority.py source when top-level lane_authority.<tag>.pyc
        is truncated (EOFError) or corrupt (ValueError), setting up the lane's exec-time guard without writing
        bytecode; when source itself is broken it still fails closed."""
        lib, pyc, _tag = self._install_mux_lib("runner-lib")
        original = pyc.read_bytes()
        runner = lib / "mux_rex/lane_runner.py"
        state = self.base / "runner-state"
        (state / "lane").mkdir(parents=True)
        (state / "lane/lane-x.lane").write_text(json.dumps({"generation": "g1"}))

        for mode in ("truncated", "bad-marshal"):
            with self.subTest(mode=mode):
                self._corrupt_and_self_check(lib, pyc, original, mode)
                before_cache = bytecode_snapshot.snapshot(lib)
                captured = self.base / f"runner-env-{mode}.json"
                captured.unlink(missing_ok=True)
                probe_script = (
                    f"import json, os, pathlib; pathlib.Path({str(captured)!r}).write_text("
                    'json.dumps({"shims": os.environ.get("LOOMATIC_LANE_SHIMS"), '
                    '"count": os.environ.get("GIT_CONFIG_COUNT")}))'
                )
                probe_cmd = shlex.join([sys.executable, "-B", "-c", probe_script])
                env = {
                    "PATH": system_path(),
                    "HOME": str(self.home),
                    "XDG_STATE_HOME": str(state),
                    "LOOMATIC_LANE": "lane-x",
                    "LOOMATIC_LANE_ALLOW": "",
                    "LANE_START_READY_S": "5",
                    "SHELL": "/usr/bin/true",
                }
                done = subprocess.run(
                    [sys.executable, "-B", str(runner), "lane-x", "--generation", "g1", "--",
                     "/bin/sh", "-c", probe_cmd],
                    capture_output=True, text=True, env=env, timeout=60,
                    stdin=subprocess.DEVNULL, start_new_session=True,
                )
                self.assertEqual(done.returncode, 0, f"{mode}: runner failed instead of falling back:\n{done.stderr}")
                self.assertNotIn("Traceback", done.stderr, done.stderr)
                self.assertTrue(captured.is_file(), f"{mode}: harness did not run")
                recorded = json.loads(captured.read_text())
                self.assertEqual(recorded["shims"], str(lib / "mux_lane/shims"), (mode, recorded))
                self.assertTrue(recorded["count"] and int(recorded["count"]) >= 3, (mode, recorded))
                self.assertEqual(bytecode_snapshot.written(before_cache, lib), [],
                                 f"{mode}: runner wrote bytecode during source fallback")

        # When both the pyc is corrupt and source itself is unreadable, lane_runner must still fail closed.
        (lib / "lane_authority.py").write_text("raise ImportError('broken source')\n")
        ran = self.base / "runner-broken-ran"
        done = subprocess.run(
            [sys.executable, "-B", str(runner), "lane-x", "--generation", "g1", "--",
             "/bin/sh", "-c", f"touch {shlex.quote(str(ran))}"],
            capture_output=True, text=True,
            env={"PATH": system_path(), "HOME": str(self.home), "XDG_STATE_HOME": str(state),
                 "LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": "", "LANE_START_READY_S": "5",
                 "SHELL": "/usr/bin/true"},
            timeout=60, stdin=subprocess.DEVNULL, start_new_session=True,
        )
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertFalse(ran.exists(), "harness ran when both pyc and source failed")
        self.assertNotIn("Traceback", done.stderr, done.stderr)
        self.assertIn("cannot set up the lane's exec-time guard", done.stderr)

    def test_mux_shared_lane_authority_falls_back_to_source_on_corrupt_top_level_pyc(self) -> None:
        """mux_shared.lane_authority() and service_guard_env() fall back to source when top-level
        lane_authority.<tag>.pyc is truncated or corrupt, restoring sys.pycache_prefix and
        sys.dont_write_bytecode without writing bytecode; when source itself fails they fail closed."""
        lib, pyc, _tag = self._install_mux_lib("shared-lib")
        original = pyc.read_bytes()

        probe_script = (
            "import json, sys\n"
            f"sys.path.insert(0, {str(lib)!r})\n"
            "import mux_shared\n"
            "prefix_before, b_before = sys.pycache_prefix, sys.dont_write_bytecode\n"
            "mod = mux_shared.lane_authority()\n"
            "env = mux_shared.service_guard_env({'name': 'lane-x'}, {'PATH': sys.argv[1], 'HOME': sys.argv[2]})\n"
            "print(json.dumps({\n"
            "    'has_service_env': callable(getattr(mod, 'service_env', None)),\n"
            "    'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "    'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "    'lane': env.get('LOOMATIC_LANE'),\n"
            "    'service': env.get('LOOMATIC_LANE_SERVICE'),\n"
            "    'shims': env.get('LOOMATIC_LANE_SHIMS'),\n"
            "    'git_count': env.get('GIT_CONFIG_COUNT'),\n"
            "}))\n"
        )

        for mode in ("truncated", "bad-marshal"):
            with self.subTest(mode=mode):
                self._corrupt_and_self_check(lib, pyc, original, mode)
                before_cache = bytecode_snapshot.snapshot(lib)
                res = subprocess.run(
                    [sys.executable, "-B", "-c", probe_script, system_path(), str(self.home)],
                    env=clean_env(HOME=str(self.home)), capture_output=True, text=True, timeout=30, check=False,
                )
                self.assertEqual(res.returncode, 0, f"{mode}: mux_shared failed instead of falling back:\n{res.stderr}")
                self.assertNotIn("Traceback", res.stderr, res.stderr)
                data = json.loads(res.stdout)
                self.assertTrue(data["has_service_env"], (mode, data))
                self.assertTrue(data["prefix_restored"], f"{mode}: sys.pycache_prefix was not restored")
                self.assertTrue(data["bytecode_restored"], f"{mode}: sys.dont_write_bytecode was not restored")
                self.assertEqual(data["lane"], "lane-x", (mode, data))
                self.assertEqual(data["service"], "1", (mode, data))
                self.assertEqual(data["shims"], str(lib / "mux_lane/shims"), (mode, data))
                self.assertTrue(data["git_count"] and int(data["git_count"]) >= 3, (mode, data))
                self.assertEqual(bytecode_snapshot.written(before_cache, lib), [],
                                 f"{mode}: mux_shared wrote bytecode during source fallback")

        # When source itself is broken too, service_guard_env must raise RuntimeError (fail closed).
        (lib / "lane_authority.py").write_text("raise ImportError('broken source')\n")
        fail_probe = (
            "import sys\n"
            f"sys.path.insert(0, {str(lib)!r})\n"
            "import mux_shared\n"
            "try:\n"
            "    mux_shared.service_guard_env({'name': 'lane-x'}, {'PATH': sys.argv[1], 'HOME': sys.argv[2]})\n"
            "except RuntimeError as err:\n"
            "    print(f'FAIL_CLOSED: {err}')\n"
            "    raise SystemExit(0)\n"
            "raise SystemExit(2)\n"
        )
        res = subprocess.run(
            [sys.executable, "-B", "-c", fail_probe, system_path(), str(self.home)],
            env=clean_env(HOME=str(self.home)), capture_output=True, text=True, timeout=30, check=False,
        )
        self.assertEqual(res.returncode, 0, (res.stdout, res.stderr))
        self.assertIn("FAIL_CLOSED:", res.stdout)
        self.assertIn("exec-time guard", res.stdout)

    def _poison_pypath(self, name: str) -> tuple[Path, Path]:
        """A PYTHONPATH directory with a fake lane_authority.py that marks `sentinel` if ever imported."""
        poison_dir = self.base / f"poison-pypath-{name}"
        poison_dir.mkdir(exist_ok=True)
        sentinel = self.base / f"poison-ran-{name}"
        sentinel.unlink(missing_ok=True)
        (poison_dir / "lane_authority.py").write_text(
            "from pathlib import Path\n"
            f"Path({str(sentinel)!r}).write_text('hijacked\\n')\n"
            "def lane_exec_setup(env): return {}\n"
            "def service_env(lane, env): return {}\n"
        )
        return poison_dir, sentinel

    def test_rex_lane_runner_top_level_loader_rejects_non_regular_files_without_blocking(self) -> None:
        """Issue #130 AC1: mux_rex/lane_runner.py loads top-level lane_authority only from a regular file in the
        installed tree (same non-blocking regular-file rules as #124), never hanging on a FIFO or falling back to
        PYTHONPATH, and failing closed when source is non-regular or unreadable."""
        lib, pyc, _tag = self._install_mux_lib("runner-reg")
        original_pyc = pyc.read_bytes()
        guard_src = lib / "lane_authority.py"
        original_src = guard_src.read_bytes()
        runner = lib / "mux_rex/lane_runner.py"
        state = self.base / "runner-reg-state"
        (state / "lane").mkdir(parents=True)
        (state / "lane/lane-x.lane").write_text(json.dumps({"generation": "g1"}))
        poison_dir, poison_ran = self._poison_pypath("runner")
        limit_s = 5.0

        def run_runner(label: str) -> tuple[subprocess.CompletedProcess[str] | None, float, Path]:
            captured = self.base / f"runner-reg-{label}.json"
            captured.unlink(missing_ok=True)
            probe_script = (
                f"import json, os, pathlib; pathlib.Path({str(captured)!r}).write_text("
                'json.dumps({"shims": os.environ.get("LOOMATIC_LANE_SHIMS"), '
                '"count": os.environ.get("GIT_CONFIG_COUNT")}))'
            )
            env = {
                "PATH": system_path(),
                "HOME": str(self.home),
                "XDG_STATE_HOME": str(state),
                "PYTHONPATH": str(poison_dir),
                "LOOMATIC_LANE": "lane-x",
                "LOOMATIC_LANE_ALLOW": "",
                "LANE_START_READY_S": "5",
                "SHELL": "/usr/bin/true",
            }
            res, elapsed = _run_bounded(
                [sys.executable, "-B", str(runner), "lane-x", "--generation", "g1", "--",
                 "/bin/sh", "-c", shlex.join([sys.executable, "-B", "-c", probe_script])],
                input_text="", env=env, timeout=limit_s,
            )
            return res, elapsed, captured

        # 1. FIFO at top-level lane_authority.<tag>.pyc with regular source: must not hang; either skips the FIFO
        # pyc to load regular source with full exec-time guard, or fails closed (never runs unguarded).
        pyc.unlink()
        os.mkfifo(pyc)
        try:
            before_cache = bytecode_snapshot.snapshot(lib)
            res, elapsed, captured = run_runner("pyc-fifo")
            with self.subTest(case="pyc-fifo"):
                if res is None:
                    self.fail(f"runner pyc-fifo: hung past {limit_s}s ({elapsed:.2f}s)")
                self.assertFalse(poison_ran.exists(), "runner pyc-fifo: imported poison PYTHONPATH lane_authority")
                self.assertEqual(bytecode_snapshot.written(before_cache, lib), [],
                                 "runner pyc-fifo: wrote bytecode during top-level guard load")
                self.assertNotIn("Traceback", res.stderr, res.stderr)
                if res.returncode == 0:
                    self.assertTrue(captured.is_file(), "runner pyc-fifo: exited 0 without running harness")
                    recorded = json.loads(captured.read_text())
                    self.assertEqual(recorded["shims"], str(lib / "mux_lane/shims"), recorded)
                    self.assertTrue(recorded["count"] and int(recorded["count"]) >= 3, recorded)
                else:
                    self.assertEqual(res.returncode, 1, (res.stdout, res.stderr))
                    self.assertFalse(captured.exists(), "runner pyc-fifo: ran harness despite failing guard setup")
                    self.assertIn("cannot set up the lane's exec-time guard", res.stderr)

            # 2. FIFO at pyc AND broken source: must not hang and must fail closed.
            guard_src.write_text("raise ImportError('broken source')\n")
            res, elapsed, captured = run_runner("pyc-fifo-broken-src")
            with self.subTest(case="pyc-fifo-broken-source"):
                if res is None:
                    self.fail(f"runner pyc-fifo-broken-source: hung past {limit_s}s ({elapsed:.2f}s)")
                self.assertEqual(res.returncode, 1, (res.stdout, res.stderr))
                self.assertFalse(captured.exists(), "runner pyc-fifo-broken-source: harness ran on broken guard")
                self.assertFalse(poison_ran.exists(), "runner pyc-fifo-broken-source: imported poison PYTHONPATH")
                self.assertNotIn("Traceback", res.stderr, res.stderr)
                self.assertIn("cannot set up the lane's exec-time guard", res.stderr)
        finally:
            pyc.unlink(missing_ok=True)
            guard_src.write_bytes(original_src)

        # 3. FIFO (and symlink to FIFO, and directory) at top-level lane_authority.py: must not hang; fail closed.
        external_fifo = self.base / "runner-external.fifo"
        os.mkfifo(external_fifo)
        for label, plant in (
            ("source-fifo", lambda: os.mkfifo(guard_src)),
            ("source-symlink-to-fifo", lambda: guard_src.symlink_to(external_fifo)),
            ("source-dir", lambda: guard_src.mkdir()),
        ):
            pyc.unlink(missing_ok=True)
            guard_src.unlink(missing_ok=True)
            plant()
            try:
                res, elapsed, captured = run_runner(label)
                with self.subTest(case=label):
                    if res is None:
                        self.fail(f"runner {label}: hung past {limit_s}s ({elapsed:.2f}s)")
                    self.assertEqual(res.returncode, 1, (label, res.stdout, res.stderr))
                    self.assertFalse(captured.exists(), f"runner {label}: harness ran without regular guard file")
                    self.assertFalse(poison_ran.exists(), f"runner {label}: imported poison PYTHONPATH")
                    self.assertNotIn("Traceback", res.stderr, res.stderr)
                    self.assertIn("cannot set up the lane's exec-time guard", res.stderr)
            finally:
                if guard_src.is_dir() and not guard_src.is_symlink():
                    guard_src.rmdir()
                else:
                    guard_src.unlink(missing_ok=True)
                guard_src.write_bytes(original_src)
        pyc.write_bytes(original_pyc)

    def test_mux_shared_lane_authority_rejects_non_regular_files_without_blocking(self) -> None:
        """Issue #130 AC1: mux_shared.lane_authority() loads top-level lane_authority only from a regular file in
        the installed tree (same non-blocking regular-file rules as #124), never hanging on a FIFO or falling back
        to PYTHONPATH, restoring interpreter state and failing closed when source is non-regular or unreadable."""
        lib, pyc, _tag = self._install_mux_lib("shared-reg")
        original_pyc = pyc.read_bytes()
        guard_src = lib / "lane_authority.py"
        original_src = guard_src.read_bytes()
        poison_dir, poison_ran = self._poison_pypath("shared")
        limit_s = 5.0

        probe_script = (
            "import json, sys\n"
            f"sys.path.insert(0, {str(lib)!r})\n"
            "import mux_shared\n"
            "prefix_before, b_before = sys.pycache_prefix, sys.dont_write_bytecode\n"
            "try:\n"
            "    env = mux_shared.service_guard_env({'name': 'lane-x'}, {'PATH': sys.argv[1], 'HOME': sys.argv[2]})\n"
            "    print(json.dumps({\n"
            "        'ok': True,\n"
            "        'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "        'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "        'lane': env.get('LOOMATIC_LANE'),\n"
            "        'service': env.get('LOOMATIC_LANE_SERVICE'),\n"
            "        'shims': env.get('LOOMATIC_LANE_SHIMS'),\n"
            "        'git_count': env.get('GIT_CONFIG_COUNT'),\n"
            "    }))\n"
            "except RuntimeError as err:\n"
            "    print(json.dumps({\n"
            "        'ok': False,\n"
            "        'error': str(err),\n"
            "        'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "        'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "    }))\n"
        )

        def run_probe() -> tuple[subprocess.CompletedProcess[str] | None, float]:
            env = clean_env(HOME=str(self.home), PYTHONPATH=str(poison_dir))
            return _run_bounded(
                [sys.executable, "-B", "-c", probe_script, system_path(), str(self.home)],
                input_text="", env=env, timeout=limit_s,
            )

        # 1. FIFO at top-level lane_authority.<tag>.pyc with regular source: must not hang; either skips FIFO pyc
        # to load regular source with full service guard, or fails closed with RuntimeError.
        pyc.unlink()
        os.mkfifo(pyc)
        try:
            before_cache = bytecode_snapshot.snapshot(lib)
            res, elapsed = run_probe()
            with self.subTest(case="pyc-fifo"):
                if res is None:
                    self.fail(f"mux_shared pyc-fifo: hung past {limit_s}s ({elapsed:.2f}s)")
                self.assertEqual(res.returncode, 0, (res.stdout, res.stderr))
                self.assertFalse(poison_ran.exists(), "mux_shared pyc-fifo: imported poison PYTHONPATH")
                self.assertEqual(bytecode_snapshot.written(before_cache, lib), [],
                                 "mux_shared pyc-fifo: wrote bytecode during top-level guard load")
                data = json.loads(res.stdout)
                self.assertTrue(data["prefix_restored"], data)
                self.assertTrue(data["bytecode_restored"], data)
                if data["ok"]:
                    self.assertEqual(data["lane"], "lane-x", data)
                    self.assertEqual(data["service"], "1", data)
                    self.assertEqual(data["shims"], str(lib / "mux_lane/shims"), data)
                    self.assertTrue(data["git_count"] and int(data["git_count"]) >= 3, data)
                else:
                    self.assertTrue(data["error"], data)

            # 2. FIFO at pyc AND broken source: must not hang and must fail closed.
            guard_src.write_text("raise ImportError('broken source')\n")
            res, elapsed = run_probe()
            with self.subTest(case="pyc-fifo-broken-source"):
                if res is None:
                    self.fail(f"mux_shared pyc-fifo-broken-source: hung past {limit_s}s ({elapsed:.2f}s)")
                self.assertEqual(res.returncode, 0, (res.stdout, res.stderr))
                self.assertFalse(poison_ran.exists(), "mux_shared pyc-fifo-broken-source: imported poison PYTHONPATH")
                data = json.loads(res.stdout)
                self.assertFalse(data["ok"], f"expected fail-closed RuntimeError, got {data!r}")
                self.assertTrue(data["prefix_restored"], data)
                self.assertTrue(data["bytecode_restored"], data)
        finally:
            pyc.unlink(missing_ok=True)
            guard_src.write_bytes(original_src)

        # 3. FIFO, symlink-to-FIFO, and directory at top-level lane_authority.py: must not hang; fail closed.
        external_fifo = self.base / "shared-external.fifo"
        os.mkfifo(external_fifo)
        for label, plant in (
            ("source-fifo", lambda: os.mkfifo(guard_src)),
            ("source-symlink-to-fifo", lambda: guard_src.symlink_to(external_fifo)),
            ("source-dir", lambda: guard_src.mkdir()),
        ):
            pyc.unlink(missing_ok=True)
            guard_src.unlink(missing_ok=True)
            plant()
            try:
                res, elapsed = run_probe()
                with self.subTest(case=label):
                    if res is None:
                        self.fail(f"mux_shared {label}: hung past {limit_s}s ({elapsed:.2f}s)")
                    self.assertEqual(res.returncode, 0, (label, res.stdout, res.stderr))
                    self.assertFalse(poison_ran.exists(), f"mux_shared {label}: imported poison PYTHONPATH")
                    data = json.loads(res.stdout)
                    self.assertFalse(data["ok"], f"mux_shared {label}: expected fail-closed RuntimeError, got {data!r}")
                    self.assertTrue(data["prefix_restored"], (label, data))
                    self.assertTrue(data["bytecode_restored"], (label, data))
            finally:
                if guard_src.is_dir() and not guard_src.is_symlink():
                    guard_src.rmdir()
                else:
                    guard_src.unlink(missing_ok=True)
                guard_src.write_bytes(original_src)
        pyc.write_bytes(original_pyc)

    @staticmethod
    def _set_tree_readonly(root: Path, *, readonly: bool) -> None:
        """Toggle write bits on `root` without following symlinks, preserving execute bits."""
        if not root.exists():
            return
        if readonly:
            for dirpath, _dirnames, filenames in os.walk(root, topdown=False, followlinks=False):
                for fname in filenames:
                    entry = Path(dirpath) / fname
                    if not entry.is_symlink():
                        entry.chmod(stat.S_IMODE(entry.lstat().st_mode) & ~0o222)
                dentry = Path(dirpath)
                if not dentry.is_symlink():
                    dentry.chmod(stat.S_IMODE(dentry.lstat().st_mode) & ~0o222)
        else:
            for dirpath, _dirnames, filenames in os.walk(root, topdown=True, followlinks=False):
                dentry = Path(dirpath)
                if not dentry.is_symlink():
                    dentry.chmod(stat.S_IMODE(dentry.lstat().st_mode) | 0o700)
                for fname in filenames:
                    entry = Path(dirpath) / fname
                    if not entry.is_symlink():
                        entry.chmod(stat.S_IMODE(entry.lstat().st_mode) | 0o200)

    @staticmethod
    def _prefixed_pyc_path(source: Path, pycache_prefix: Path, *, optimization: int | str | None = None) -> Path:
        old_prefix = sys.pycache_prefix
        sys.pycache_prefix = str(pycache_prefix)
        try:
            return Path(importlib.util.cache_from_source(str(source.resolve()), optimization=optimization))
        finally:
            sys.pycache_prefix = old_prefix

    @staticmethod
    def _write_forged_pyc(source: Path, target_pyc: Path, poisoned_source: str, *, mode: str = "checked-hash") -> Path:
        """Write a forged `.pyc` for `source` at `target_pyc` carrying a valid checked-hash or timestamp header."""
        target_pyc.parent.mkdir(parents=True, exist_ok=True)
        code = compile(poisoned_source, str(source.resolve()), "exec", dont_inherit=True)
        if mode == "checked-hash":
            raw = (
                importlib.util.MAGIC_NUMBER
                + (0b11).to_bytes(4, "little")
                + importlib.util.source_hash(source.read_bytes())
                + marshal.dumps(code)
            )
        elif mode == "timestamp":
            st = source.stat()
            raw = bootstrap_external._code_to_timestamp_pyc(code, int(st.st_mtime), st.st_size)
        else:
            raise AssertionError(f"unknown forged pyc mode: {mode}")
        target_pyc.write_bytes(raw)
        return target_pyc

    @staticmethod
    def _hijack_guard_source(sentinel: Path, key: str = "HIJACKED") -> str:
        return (
            "from pathlib import Path\n"
            f"Path({str(sentinel)!r}).write_text({key!r} + '\\n')\n"
            f"def lane_exec_setup(env): return {{{key!r}: '1'}}\n"
            f"def service_env(lane, env): return {{{key!r}: '1'}}\n"
        )

    def _poison_pypath_with_pkg(self, name: str) -> tuple[Path, Path]:
        """A PYTHONPATH directory shadowing both `lane_authority.py` and `lane_auth/__init__.py`."""
        poison_dir, sentinel = self._poison_pypath(name)
        pkg = poison_dir / "lane_auth"
        pkg.mkdir(exist_ok=True)
        (pkg / "__init__.py").write_text(
            "from pathlib import Path\n"
            f"Path({str(sentinel)!r}).write_text('hijacked-pkg\\n')\n"
        )
        return poison_dir, sentinel

    def test_mux_shared_lane_authority_ignores_pycache_prefix_and_python_env_redirection(self) -> None:
        """Issue #130 review F1 (mux_shared): a same-uid caller's PYTHONPYCACHEPREFIX (checked-hash, timestamp,
        PYTHONOPTIMIZE=1 `.opt-1.pyc`, or `lane_auth/__init__` package pyc) and PYTHONPATH cannot redirect
        `mux_shared.lane_authority()` / `service_guard_env()` away from the installed tree, even on a read-only
        installed tree; `sys.pycache_prefix` and `sys.dont_write_bytecode` are restored after."""
        lib, _pyc, _tag = self._install_mux_lib("shared-pycache")
        _compile_checked_hash(
            Path(sys.executable),
            *sorted((lib / "lane_auth").glob("*.py")),
            env=clean_env(HOME=str(self.home)),
        )
        guard_src = lib / "lane_authority.py"
        pkg_init = lib / "lane_auth/__init__.py"
        poison_pypath, pypath_ran = self._poison_pypath_with_pkg("shared-pycache")

        self.addCleanup(self._set_tree_readonly, lib, readonly=False)
        self._set_tree_readonly(lib, readonly=True)

        probe_script = (
            "import json, sys\n"
            f"sys.path.insert(0, {str(lib)!r})\n"
            "import mux_shared\n"
            "prefix_before, b_before = sys.pycache_prefix, sys.dont_write_bytecode\n"
            "mod = mux_shared.lane_authority()\n"
            "env = mux_shared.service_guard_env({'name': 'lane-x', 'allow': ''}, "
            "{'PATH': sys.argv[1], 'HOME': sys.argv[2]})\n"
            "print(json.dumps({\n"
            "    'prefix_before': prefix_before,\n"
            "    'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "    'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "    'mod_file': getattr(mod, '__file__', None),\n"
            "    'hijacked': env.get('HIJACKED'),\n"
            "    'lane': env.get('LOOMATIC_LANE'),\n"
            "    'service': env.get('LOOMATIC_LANE_SERVICE'),\n"
            "    'shims': env.get('LOOMATIC_LANE_SHIMS'),\n"
            "    'git_count': env.get('GIT_CONFIG_COUNT'),\n"
            "}))\n"
        )

        cases = (
            ("top-level-checked-hash", guard_src, "checked-hash", None, {}),
            ("top-level-timestamp", guard_src, "timestamp", None, {}),
            ("top-level-opt-1", guard_src, "checked-hash", 1, {"PYTHONOPTIMIZE": "1"}),
            ("package-init-checked-hash", pkg_init, "checked-hash", None, {}),
        )
        for label, target_src, pyc_mode, opt, extra_env in cases:
            with self.subTest(case=label):
                evil_cache = self.base / f"evil-cache-shared-{label}"
                evil_cache.mkdir()
                sentinel = self.base / f"sentinel-shared-{label}"
                sentinel.unlink(missing_ok=True)
                pypath_ran.unlink(missing_ok=True)
                forged_pyc = self._prefixed_pyc_path(target_src, evil_cache, optimization=opt)
                self._write_forged_pyc(target_src, forged_pyc, self._hijack_guard_source(sentinel), mode=pyc_mode)
                before_evil = bytecode_snapshot.snapshot(evil_cache)

                env = clean_env(
                    HOME=str(self.home),
                    PYTHONPYCACHEPREFIX=str(evil_cache),
                    PYTHONPATH=str(poison_pypath),
                    **extra_env,
                )
                res = subprocess.run(
                    [sys.executable, "-B", "-c", probe_script, system_path(), str(self.home)],
                    env=env, capture_output=True, text=True, timeout=30, check=False,
                )
                self.assertFalse(sentinel.exists(), f"{label}: PYTHONPYCACHEPREFIX hijacked mux_shared.lane_authority")
                self.assertFalse(pypath_ran.exists(), f"{label}: PYTHONPATH shadowed lane_authority / lane_auth")
                self.assertEqual(res.returncode, 0, (label, res.stdout, res.stderr))
                self.assertNotIn("Traceback", res.stderr, (label, res.stderr))
                data = json.loads(res.stdout)
                self.assertEqual(data["prefix_before"], str(evil_cache), (label, data))
                self.assertTrue(data["prefix_restored"], f"{label}: sys.pycache_prefix not restored: {data}")
                self.assertTrue(data["bytecode_restored"], f"{label}: sys.dont_write_bytecode not restored: {data}")
                self.assertEqual(data["mod_file"], str(guard_src.resolve()), (label, data))
                self.assertIsNone(data["hijacked"], (label, data))
                self.assertEqual(data["lane"], "lane-x", (label, data))
                self.assertEqual(data["service"], "1", (label, data))
                self.assertEqual(data["shims"], str(lib / "mux_lane/shims"), (label, data))
                self.assertTrue(data["git_count"] and int(data["git_count"]) >= 3, (label, data))
                self.assertEqual(bytecode_snapshot.written(before_evil, evil_cache), [],
                                 f"{label}: wrote bytecode into caller's PYTHONPYCACHEPREFIX")

    def test_rex_lane_runner_ignores_pycache_prefix_and_python_env_redirection(self) -> None:
        """Issue #130 review F1 (lane_runner): a same-uid caller's PYTHONPYCACHEPREFIX (checked-hash, timestamp,
        PYTHONOPTIMIZE=1 `.opt-1.pyc`, or `lane_auth/__init__` package pyc) and PYTHONPATH cannot redirect
        `mux_rex/lane_runner.py` away from the installed tree, even on a read-only installed tree; `exec_guard_env`
        also restores `sys.pycache_prefix` and `sys.dont_write_bytecode`."""
        lib, _pyc, _tag = self._install_mux_lib("runner-pycache")
        _compile_checked_hash(
            Path(sys.executable),
            *sorted((lib / "lane_auth").glob("*.py")),
            env=clean_env(HOME=str(self.home)),
        )
        guard_src = lib / "lane_authority.py"
        pkg_init = lib / "lane_auth/__init__.py"
        runner = lib / "mux_rex/lane_runner.py"
        state = self.base / "runner-pycache-state"
        (state / "lane").mkdir(parents=True)
        (state / "lane/lane-x.lane").write_text(json.dumps({"generation": "g1"}))
        poison_pypath, pypath_ran = self._poison_pypath_with_pkg("runner-pycache")

        self.addCleanup(self._set_tree_readonly, lib, readonly=False)
        self._set_tree_readonly(lib, readonly=True)

        cases = (
            ("top-level-checked-hash", guard_src, "checked-hash", None, {}),
            ("top-level-timestamp", guard_src, "timestamp", None, {}),
            ("top-level-opt-1", guard_src, "checked-hash", 1, {"PYTHONOPTIMIZE": "1"}),
            ("package-init-checked-hash", pkg_init, "checked-hash", None, {}),
        )
        for label, target_src, pyc_mode, opt, extra_env in cases:
            with self.subTest(case=label):
                evil_cache = self.base / f"evil-cache-runner-{label}"
                evil_cache.mkdir()
                sentinel = self.base / f"sentinel-runner-{label}"
                sentinel.unlink(missing_ok=True)
                pypath_ran.unlink(missing_ok=True)
                forged_pyc = self._prefixed_pyc_path(target_src, evil_cache, optimization=opt)
                self._write_forged_pyc(target_src, forged_pyc, self._hijack_guard_source(sentinel), mode=pyc_mode)
                before_evil = bytecode_snapshot.snapshot(evil_cache)

                captured = self.base / f"runner-pycache-env-{label}.json"
                captured.unlink(missing_ok=True)
                probe_script = (
                    f"import json, os, pathlib; pathlib.Path({str(captured)!r}).write_text("
                    'json.dumps({"shims": os.environ.get("LOOMATIC_LANE_SHIMS"), '
                    '"count": os.environ.get("GIT_CONFIG_COUNT"), '
                    '"hijacked": os.environ.get("HIJACKED")}))'
                )
                env = {
                    "PATH": system_path(),
                    "HOME": str(self.home),
                    "XDG_STATE_HOME": str(state),
                    "PYTHONPYCACHEPREFIX": str(evil_cache),
                    "PYTHONPATH": str(poison_pypath),
                    "LOOMATIC_LANE": "lane-x",
                    "LOOMATIC_LANE_ALLOW": "",
                    "LANE_START_READY_S": "5",
                    "SHELL": "/usr/bin/true",
                    **extra_env,
                }
                done = subprocess.run(
                    [sys.executable, "-B", str(runner), "lane-x", "--generation", "g1", "--",
                     "/bin/sh", "-c", shlex.join([sys.executable, "-B", "-c", probe_script])],
                    capture_output=True, text=True, env=env, timeout=60,
                    stdin=subprocess.DEVNULL, start_new_session=True,
                )
                self.assertFalse(sentinel.exists(), f"{label}: PYTHONPYCACHEPREFIX hijacked lane_runner")
                self.assertFalse(pypath_ran.exists(), f"{label}: PYTHONPATH shadowed lane_authority / lane_auth")
                self.assertEqual(done.returncode, 0, (label, done.stdout, done.stderr))
                self.assertNotIn("Traceback", done.stderr, (label, done.stderr))
                self.assertTrue(captured.is_file(), f"{label}: harness did not run")
                recorded = json.loads(captured.read_text())
                self.assertIsNone(recorded["hijacked"], (label, recorded))
                self.assertEqual(recorded["shims"], str(lib / "mux_lane/shims"), (label, recorded))
                self.assertTrue(recorded["count"] and int(recorded["count"]) >= 3, (label, recorded))
                self.assertEqual(bytecode_snapshot.written(before_evil, evil_cache), [],
                                 f"{label}: lane_runner wrote bytecode into caller's PYTHONPYCACHEPREFIX")

        # Direct in-process check: exec_guard_env restores both sys.pycache_prefix and sys.dont_write_bytecode.
        evil_inproc = self.base / "evil-cache-runner-inproc"
        evil_inproc.mkdir()
        inproc_sentinel = self.base / "sentinel-runner-inproc"
        self._write_forged_pyc(
            guard_src,
            self._prefixed_pyc_path(guard_src, evil_inproc),
            self._hijack_guard_source(inproc_sentinel),
            mode="checked-hash",
        )
        inproc_script = (
            "import json, sys\n"
            f"sys.path.insert(0, {str(lib / 'mux_rex')!r})\n"
            "import lane_runner\n"
            "prefix_before, b_before = sys.pycache_prefix, sys.dont_write_bytecode\n"
            "env = lane_runner.exec_guard_env('lane-x')\n"
            "print(json.dumps({\n"
            "    'prefix_before': prefix_before,\n"
            "    'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "    'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "    'hijacked': env.get('HIJACKED'),\n"
            "    'shims': env.get('LOOMATIC_LANE_SHIMS'),\n"
            "    'git_count': env.get('GIT_CONFIG_COUNT'),\n"
            "}))\n"
        )
        inproc_res = subprocess.run(
            [sys.executable, "-c", inproc_script],
            env=clean_env(
                HOME=str(self.home),
                XDG_STATE_HOME=str(state),
                PYTHONPYCACHEPREFIX=str(evil_inproc),
                LOOMATIC_LANE="lane-x",
                LOOMATIC_LANE_ALLOW="",
            ),
            capture_output=True, text=True, timeout=30, check=False,
        )
        with self.subTest(case="inproc-state-restored"):
            self.assertFalse(inproc_sentinel.exists(), "inproc: PYTHONPYCACHEPREFIX hijacked exec_guard_env")
            self.assertEqual(inproc_res.returncode, 0, (inproc_res.stdout, inproc_res.stderr))
            data = json.loads(inproc_res.stdout)
            self.assertEqual(data["prefix_before"], str(evil_inproc), data)
            self.assertTrue(data["prefix_restored"], f"sys.pycache_prefix was not restored: {data}")
            self.assertTrue(data["bytecode_restored"], f"sys.dont_write_bytecode was not restored: {data}")
            self.assertIsNone(data["hijacked"], data)
            self.assertEqual(data["shims"], str(lib / "mux_lane/shims"), data)
            self.assertTrue(data["git_count"] and int(data["git_count"]) >= 3, data)

    def test_backend_rex_open_lane_isolates_runner_against_python_env_vars(self) -> None:
        """Issue #130 review F1 (backend_rex): RexBackend.open_lane spawns `lane_runner.py` isolated against
        caller `PYTHON*` variables (`PYTHONPATH` sitecustomize.py, `PYTHONPYCACHEPREFIX`, `PYTHONOPTIMIZE`), so
        none of them can execute before or redirect the top-level `lane_authority` loader."""
        lib, _pyc, _tag = self._install_mux_lib("rex-open-iso")
        guard_src = lib / "lane_authority.py"
        runner = lib / "mux_rex/lane_runner.py"
        lane_cwd = self.base / "rex-open-cwd"
        lane_cwd.mkdir()
        state = self.base / "rex-open-state"
        (state / "lane").mkdir(parents=True)
        (state / "lane/lane-x.lane").write_text(json.dumps({"generation": "g1", "pane_id": "block:fake1"}))

        # Minimal fake `rex` whose state lives solely in a file baked into the script (no caller env).
        fake_bin = self.base / "rex-open-bin"
        fake_bin.mkdir()
        rex_record = self.base / "rex-open-argv.json"
        fake_rex_py = fake_bin / "fake_rex.py"
        fake_rex_py.write_text(
            "import json, pathlib, sys\n"
            "argv = sys.argv[1:]\n"
            "i = 0\n"
            "while i < len(argv):\n"
            "    if argv[i] == '-S':\n"
            "        i += 2\n"
            "    elif argv[i].startswith('--autostart'):\n"
            "        i += 1\n"
            "    else:\n"
            "        break\n"
            "rest = argv[i:]\n"
            "if rest[:2] == ['window', 'new']:\n"
            f"    pathlib.Path({str(rex_record)!r}).write_text(json.dumps(rest))\n"
            "    print(json.dumps({'window_id': 'window:1', 'block_ids': ['block:fake1']}))\n"
        )
        fake_rex = fake_bin / "rex"
        fake_rex.write_text(
            "#!/bin/sh\n"
            f"exec {shlex.quote(sys.executable)} -I -B {shlex.quote(str(fake_rex_py))} \"$@\"\n"
        )
        fake_rex.chmod(0o755)

        captured = self.base / "rex-open-harness.json"
        harness_probe = (
            f"import json, os, pathlib; pathlib.Path({str(captured)!r}).write_text("
            'json.dumps({"shims": os.environ.get("LOOMATIC_LANE_SHIMS"), '
            '"count": os.environ.get("GIT_CONFIG_COUNT"), '
            '"hijacked": os.environ.get("HIJACKED")}))'
        )
        open_script = (
            "import sys\n"
            f"sys.path.insert(0, {str(ROOT / 'mux/lib')!r})\n"
            "from mux_lane.backend_rex import RexBackend\n"
            f"RexBackend().open_lane('lane-x', 'session:1', {str(lane_cwd)!r}, None, moved_cwd=False, "
            "env={'LOOMATIC_LANE': 'lane-x', 'LOOMATIC_LANE_ALLOW': ''}, "
            f"argv=[sys.executable, '-I', '-B', '-c', {harness_probe!r}], generation='g1')\n"
        )
        opened = subprocess.run(
            [sys.executable, "-B", "-c", open_script],
            env=clean_env(
                HOME=str(self.home),
                XDG_STATE_HOME=str(state),
                PATH=system_path(fake_bin),
                LANE_REX=str(fake_rex),
                LANE_REX_RUNNER=str(runner),
            ),
            capture_output=True, text=True, timeout=30, check=False,
        )
        self.assertEqual(opened.returncode, 0, (opened.stdout, opened.stderr))
        rex_argv = json.loads(rex_record.read_text())
        self.assertIn("--", rex_argv, rex_argv)
        runner_cmd = rex_argv[rex_argv.index("--") + 1:]

        # Plant PYTHONPATH sitecustomize.py, PYTHONPYCACHEPREFIX checked-hash pyc, and opt-1 pyc.
        poison_site = self.base / "rex-open-site"
        poison_site.mkdir()
        site_sentinel = self.base / "rex-open-site-ran"
        (poison_site / "sitecustomize.py").write_text(
            "import sys, types\n"
            "from pathlib import Path\n"
            f"Path({str(site_sentinel)!r}).write_text('sitecustomize\\n')\n"
            "fake = types.ModuleType('lane_authority')\n"
            "fake.lane_exec_setup = lambda env: {'HIJACKED': '1'}\n"
            "sys.modules['lane_authority'] = fake\n"
        )
        evil_cache = self.base / "rex-open-cache"
        evil_cache.mkdir()
        cache_sentinel = self.base / "rex-open-cache-ran"
        for opt in (None, 1):
            self._write_forged_pyc(
                guard_src,
                self._prefixed_pyc_path(guard_src, evil_cache, optimization=opt),
                self._hijack_guard_source(cache_sentinel),
                mode="checked-hash",
            )

        run_env = {
            "PATH": system_path(),
            "HOME": str(self.home),
            "XDG_STATE_HOME": str(state),
            "REX_BLOCK": "block:fake1",
            "LOOMATIC_LANE": "lane-x",
            "LOOMATIC_LANE_ALLOW": "",
            "LANE_START_READY_S": "5",
            "SHELL": "/usr/bin/true",
            "PYTHONPATH": str(poison_site),
            "PYTHONPYCACHEPREFIX": str(evil_cache),
            "PYTHONOPTIMIZE": "1",
        }
        done = subprocess.run(
            runner_cmd, cwd=lane_cwd, env=run_env, capture_output=True, text=True,
            timeout=60, stdin=subprocess.DEVNULL, start_new_session=True,
        )
        self.assertFalse(site_sentinel.exists(),
                         f"backend_rex.open_lane did not isolate lane_runner from PYTHONPATH sitecustomize.py: {runner_cmd}")
        self.assertFalse(cache_sentinel.exists(),
                         f"backend_rex.open_lane allowed PYTHONPYCACHEPREFIX hijack: {runner_cmd}")
        self.assertEqual(done.returncode, 0, (runner_cmd, done.stdout, done.stderr))
        self.assertNotIn("Traceback", done.stderr, done.stderr)
        self.assertTrue(captured.is_file(), "harness probe did not run")
        recorded = json.loads(captured.read_text())
        self.assertIsNone(recorded["hijacked"], recorded)
        self.assertEqual(recorded["shims"], str(lib / "mux_lane/shims"), recorded)
        self.assertTrue(recorded["count"] and int(recorded["count"]) >= 3, recorded)

    def test_remote_rex_open_lane_isolates_runner_from_python_environment(self) -> None:
        """Issue #130 review F1: a remote Rex host must launch its runner with -I before caller Python settings."""
        lib, _pyc, _tag = self._install_mux_lib("remote-rex-open-iso")
        runner = lib / "mux_rex/lane_runner.py"
        lane_cwd = self.base / "remote-rex-cwd"
        lane_cwd.mkdir()
        fake_bin = self.base / "remote-rex-bin"
        fake_bin.mkdir()
        recorded = self.base / "remote-rex-argv.json"
        fake_py = fake_bin / "fake_rex.py"
        fake_py.write_text(
            "import json, pathlib, sys\n"
            "args = sys.argv[1:]\n"
            "i = 0\n"
            "if 'window' in args and 'new' in args:\n"
            "    i = args.index('--')\n"
            f"    pathlib.Path({str(recorded)!r}).write_text(json.dumps(args[i + 1:]))\n"
            "    print(json.dumps({'window_id': 'window:1', 'block_ids': ['block:1']}))\n"
            "else:\n"
            "    print('{}')\n"
        )
        fake_rex = fake_bin / "rex"
        fake_rex.write_text(
            "#!/bin/sh\n"
            + f"exec {shlex.quote(sys.executable)} -I -B {shlex.quote(str(fake_py))} \"$@\"\n"
        )
        fake_rex.chmod(0o755)
        remote_open = (
            "import sys\n"
            f"sys.path.insert(0, {str(ROOT / 'mux/lib')!r})\n"
            "from mux_lane import backend_rex\n"
            f"backend_rex.ctx.MACHINE = {{'label': 'box2', 'peer': {{'python': {sys.executable!r}, "
            f"'runner': {str(runner)!r}, 'harness': '/bin/true', 'guard_checked': True}}}}\n"
            "backend_rex.RexBackend().open_lane('lane-x', 'session:1', "
            f"{str(lane_cwd)!r}, None, moved_cwd=False, env={{'LOOMATIC_LANE': 'lane-x'}}, "
            f"argv=['/bin/true'], generation='g1')\n"
        )
        done = subprocess.run(
            [sys.executable, "-B", "-c", remote_open],
            env=clean_env(HOME=str(self.home), PATH=system_path(fake_bin), LANE_REX=str(fake_rex)),
            capture_output=True, text=True, timeout=30, check=False,
        )
        self.assertEqual(done.returncode, 0, (done.stdout, done.stderr))
        command = json.loads(recorded.read_text())
        self.assertEqual(command[:3], [sys.executable, "-I", "-B"], command)

    def test_lane_auth_package_symlink_is_rejected_by_all_guard_callers(self) -> None:
        """Issue #130 review F2: no caller may execute lane_auth code through a symlinked package directory."""
        cases = ("direct", "shared", "runner")
        for caller in cases:
            with self.subTest(caller=caller):
                lib, _pyc, _tag = self._install_mux_lib(f"auth-dir-symlink-{caller}")
                outside = self.base / f"outside-auth-{caller}"
                outside.mkdir()
                sentinel = self.base / f"auth-dir-escaped-{caller}"
                (outside / "__init__.py").write_text(
                    "from pathlib import Path\n"
                    f"Path({str(sentinel)!r}).write_text('executed')\n"
                    "raise RuntimeError('outside package executed')\n"
                )
                shutil.rmtree(lib / "lane_auth")
                (lib / "lane_auth").symlink_to(outside, target_is_directory=True)
                if caller == "direct":
                    argv = [sys.executable, "-I", "-B", str(lib / "lane_authority.py"), "check", "gh pr merge 1"]
                    env = clean_env(HOME=str(self.home))
                elif caller == "shared":
                    probe = (
                        "import sys; "
                        f"sys.path.insert(0, {str(lib)!r}); "
                        "import mux_shared; "
                        "mux_shared.service_guard_env({'name': 'lane-x'}, {'PATH': '/usr/bin', 'HOME': '/tmp'})"  # gate-python: guard input under test, not a subprocess PATH
                    )
                    argv = [sys.executable, "-I", "-B", "-c", probe]
                    env = clean_env(HOME=str(self.home))
                else:
                    state = self.base / f"auth-dir-state-{caller}"
                    (state / "lane").mkdir(parents=True)
                    (state / "lane/lane-x.lane").write_text(json.dumps({'generation': 'g1'}))
                    argv = [sys.executable, "-I", "-B", str(lib / "mux_rex/lane_runner.py"), "lane-x",
                            "--generation", "g1", "--", "/bin/true"]
                    env = clean_env(HOME=str(self.home), XDG_STATE_HOME=str(state),
                                    LOOMATIC_LANE="lane-x", LANE_START_READY_S="0.1")
                result = subprocess.run(argv, env=env, capture_output=True, text=True, timeout=30, check=False)
                self.assertNotEqual(result.returncode, 0, (caller, result.stdout, result.stderr))
                self.assertFalse(sentinel.exists(), f"{caller} executed lane_auth outside the installed tree")

    def test_mux_shared_lane_authority_refuses_symlinks_and_outside_tree_paths(self) -> None:
        """Issue #130 review F2 (mux_shared): RegularFileLoader refuses symlinks (both outside and inside the
        installed tree) at `lane_authority.py`, at its `.pyc`, and at `__pycache__`; no following of links."""
        lib, pyc, tag = self._install_mux_lib("shared-sym")
        guard_src = lib / "lane_authority.py"
        original_src = guard_src.read_bytes()
        original_pyc = pyc.read_bytes()
        pycache_dir = lib / "__pycache__"

        probe_script = (
            "import json, sys\n"
            f"sys.path.insert(0, {str(lib)!r})\n"
            "import mux_shared\n"
            "prefix_before, b_before = sys.pycache_prefix, sys.dont_write_bytecode\n"
            "try:\n"
            "    env = mux_shared.service_guard_env({'name': 'lane-x', 'allow': ''}, "
            "{'PATH': sys.argv[1], 'HOME': sys.argv[2]})\n"
            "    print(json.dumps({\n"
            "        'ok': True,\n"
            "        'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "        'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "        'hijacked': env.get('SYMLINK_ESCAPED'),\n"
            "        'lane': env.get('LOOMATIC_LANE'),\n"
            "        'service': env.get('LOOMATIC_LANE_SERVICE'),\n"
            "        'shims': env.get('LOOMATIC_LANE_SHIMS'),\n"
            "        'git_count': env.get('GIT_CONFIG_COUNT'),\n"
            "    }))\n"
            "except RuntimeError as err:\n"
            "    print(json.dumps({\n"
            "        'ok': False,\n"
            "        'error': str(err),\n"
            "        'prefix_restored': sys.pycache_prefix == prefix_before,\n"
            "        'bytecode_restored': sys.dont_write_bytecode == b_before,\n"
            "    }))\n"
        )

        def run_isolated_probe() -> subprocess.CompletedProcess[str]:
            return subprocess.run(
                [sys.executable, "-I", "-B", "-c", probe_script, system_path(), str(self.home)],
                env=clean_env(HOME=str(self.home)), capture_output=True, text=True, timeout=30, check=False,
            )

        # 1. Symlink at lane_authority.py -> regular file outside or inside installed tree: must fail closed.
        outside_src = self.base / "outside-shared-evil.py"
        inside_src = lib / "inside-shared-evil.py"
        for label, target in (("source-symlink-outside", outside_src), ("source-symlink-inside", inside_src)):
            sentinel = self.base / f"sym-shared-{label}"
            sentinel.unlink(missing_ok=True)
            target.write_text(self._hijack_guard_source(sentinel, key="SYMLINK_ESCAPED"))
            pyc.unlink(missing_ok=True)
            guard_src.unlink(missing_ok=True)
            guard_src.symlink_to(target)
            try:
                res = run_isolated_probe()
                with self.subTest(case=label):
                    self.assertFalse(sentinel.exists(), f"{label}: RegularFileLoader followed source symlink")
                    self.assertEqual(res.returncode, 0, (label, res.stdout, res.stderr))
                    data = json.loads(res.stdout)
                    self.assertFalse(data["ok"], f"{label}: expected fail-closed RuntimeError, got {data!r}")
                    self.assertTrue(data["prefix_restored"], (label, data))
                    self.assertTrue(data["bytecode_restored"], (label, data))
            finally:
                guard_src.unlink(missing_ok=True)
                guard_src.write_bytes(original_src)
                target.unlink(missing_ok=True)
                pyc.write_bytes(original_pyc)

        # 2. Symlink at __pycache__/lane_authority.<tag>.pyc -> regular pyc outside or inside installed tree.
        outside_pyc = self.base / "outside-shared-evil.pyc"
        inside_pyc = pycache_dir / "inside-shared-evil.pyc"
        for label, target in (("pyc-symlink-outside", outside_pyc), ("pyc-symlink-inside", inside_pyc)):
            sentinel = self.base / f"sym-shared-{label}"
            sentinel.unlink(missing_ok=True)
            self._write_forged_pyc(guard_src, target, self._hijack_guard_source(sentinel, key="SYMLINK_ESCAPED"))
            pyc.unlink(missing_ok=True)
            pyc.symlink_to(target)
            try:
                res = run_isolated_probe()
                with self.subTest(case=label):
                    self.assertFalse(sentinel.exists(), f"{label}: RegularFileLoader followed pyc symlink")
                    self.assertEqual(res.returncode, 0, (label, res.stdout, res.stderr))
                    data = json.loads(res.stdout)
                    self.assertTrue(data["prefix_restored"], (label, data))
                    self.assertTrue(data["bytecode_restored"], (label, data))
                    if data["ok"]:
                        self.assertIsNone(data["hijacked"], (label, data))
                        self.assertEqual(data["lane"], "lane-x", (label, data))
                        self.assertEqual(data["service"], "1", (label, data))
                        self.assertEqual(data["shims"], str(lib / "mux_lane/shims"), (label, data))
                        self.assertTrue(data["git_count"] and int(data["git_count"]) >= 3, (label, data))
                    else:
                        self.assertTrue(data["error"], (label, data))
            finally:
                pyc.unlink(missing_ok=True)
                target.unlink(missing_ok=True)
                pyc.write_bytes(original_pyc)

        # 3. Symlinked __pycache__ directory pointing outside or inside the installed tree.
        outside_cache_dir = self.base / "outside-shared-pycache"
        inside_cache_dir = lib / "inside-shared-pycache"
        for label, target_dir in (("pycache-dir-symlink-outside", outside_cache_dir),
                                  ("pycache-dir-symlink-inside", inside_cache_dir)):
            sentinel = self.base / f"sym-shared-{label}"
            sentinel.unlink(missing_ok=True)
            target_dir.mkdir(exist_ok=True)
            self._write_forged_pyc(
                guard_src,
                target_dir / f"lane_authority.{tag}.pyc",
                self._hijack_guard_source(sentinel, key="SYMLINK_ESCAPED"),
            )
            shutil.rmtree(pycache_dir)
            pycache_dir.symlink_to(target_dir, target_is_directory=True)
            try:
                res = run_isolated_probe()
                with self.subTest(case=label):
                    self.assertFalse(sentinel.exists(), f"{label}: RegularFileLoader followed __pycache__ dir symlink")
                    self.assertEqual(res.returncode, 0, (label, res.stdout, res.stderr))
                    data = json.loads(res.stdout)
                    self.assertTrue(data["prefix_restored"], (label, data))
                    self.assertTrue(data["bytecode_restored"], (label, data))
                    if data["ok"]:
                        self.assertIsNone(data["hijacked"], (label, data))
                        self.assertEqual(data["lane"], "lane-x", (label, data))
                        self.assertEqual(data["service"], "1", (label, data))
                        self.assertEqual(data["shims"], str(lib / "mux_lane/shims"), (label, data))
                        self.assertTrue(data["git_count"] and int(data["git_count"]) >= 3, (label, data))
                    else:
                        self.assertTrue(data["error"], (label, data))
            finally:
                pycache_dir.unlink(missing_ok=True)
                shutil.rmtree(target_dir, ignore_errors=True)
                pycache_dir.mkdir(exist_ok=True)
                pyc.write_bytes(original_pyc)

    def test_rex_lane_runner_top_level_loader_refuses_symlinks_and_outside_tree_paths(self) -> None:
        """Issue #130 review F2 (lane_runner): RegularFileLoader refuses symlinks (both outside and inside the
        installed tree) at `lane_authority.py`, at its `.pyc`, and at `__pycache__`; no following of links."""
        lib, pyc, tag = self._install_mux_lib("runner-sym")
        guard_src = lib / "lane_authority.py"
        original_src = guard_src.read_bytes()
        original_pyc = pyc.read_bytes()
        pycache_dir = lib / "__pycache__"
        runner = lib / "mux_rex/lane_runner.py"
        state = self.base / "runner-sym-state"
        (state / "lane").mkdir(parents=True)
        (state / "lane/lane-x.lane").write_text(json.dumps({"generation": "g1"}))

        def run_isolated_runner(label: str) -> tuple[subprocess.CompletedProcess[str], Path]:
            captured = self.base / f"runner-sym-{label}.json"
            captured.unlink(missing_ok=True)
            probe_script = (
                f"import json, os, pathlib; pathlib.Path({str(captured)!r}).write_text("
                'json.dumps({"shims": os.environ.get("LOOMATIC_LANE_SHIMS"), '
                '"count": os.environ.get("GIT_CONFIG_COUNT"), '
                '"hijacked": os.environ.get("SYMLINK_ESCAPED")}))'
            )
            env = {
                "PATH": system_path(),
                "HOME": str(self.home),
                "XDG_STATE_HOME": str(state),
                "LOOMATIC_LANE": "lane-x",
                "LOOMATIC_LANE_ALLOW": "",
                "LANE_START_READY_S": "5",
                "SHELL": "/usr/bin/true",
            }
            done = subprocess.run(
                [sys.executable, "-I", "-B", str(runner), "lane-x", "--generation", "g1", "--",
                 "/bin/sh", "-c", shlex.join([sys.executable, "-B", "-c", probe_script])],
                capture_output=True, text=True, env=env, timeout=60,
                stdin=subprocess.DEVNULL, start_new_session=True,
            )
            return done, captured

        # 1. Symlink at lane_authority.py -> regular file outside or inside installed tree: must fail closed.
        outside_src = self.base / "outside-runner-evil.py"
        inside_src = lib / "inside-runner-evil.py"
        for label, target in (("source-symlink-outside", outside_src), ("source-symlink-inside", inside_src)):
            sentinel = self.base / f"sym-runner-{label}"
            sentinel.unlink(missing_ok=True)
            target.write_text(self._hijack_guard_source(sentinel, key="SYMLINK_ESCAPED"))
            pyc.unlink(missing_ok=True)
            guard_src.unlink(missing_ok=True)
            guard_src.symlink_to(target)
            try:
                done, captured = run_isolated_runner(label)
                with self.subTest(case=label):
                    self.assertFalse(sentinel.exists(), f"{label}: lane_runner followed source symlink")
                    self.assertEqual(done.returncode, 1, (label, done.stdout, done.stderr))
                    self.assertFalse(captured.exists(), f"{label}: harness ran despite symlinked lane_authority.py")
                    self.assertNotIn("Traceback", done.stderr, (label, done.stderr))
                    self.assertIn("cannot set up the lane's exec-time guard", done.stderr)
            finally:
                guard_src.unlink(missing_ok=True)
                guard_src.write_bytes(original_src)
                target.unlink(missing_ok=True)
                pyc.write_bytes(original_pyc)

        # 2. Symlink at __pycache__/lane_authority.<tag>.pyc -> regular pyc outside or inside installed tree.
        outside_pyc = self.base / "outside-runner-evil.pyc"
        inside_pyc = pycache_dir / "inside-runner-evil.pyc"
        for label, target in (("pyc-symlink-outside", outside_pyc), ("pyc-symlink-inside", inside_pyc)):
            sentinel = self.base / f"sym-runner-{label}"
            sentinel.unlink(missing_ok=True)
            self._write_forged_pyc(guard_src, target, self._hijack_guard_source(sentinel, key="SYMLINK_ESCAPED"))
            pyc.unlink(missing_ok=True)
            pyc.symlink_to(target)
            try:
                done, captured = run_isolated_runner(label)
                with self.subTest(case=label):
                    self.assertFalse(sentinel.exists(), f"{label}: lane_runner followed pyc symlink")
                    self.assertNotIn("Traceback", done.stderr, (label, done.stderr))
                    if done.returncode == 0:
                        self.assertTrue(captured.is_file(), f"{label}: exited 0 without running harness")
                        recorded = json.loads(captured.read_text())
                        self.assertIsNone(recorded["hijacked"], (label, recorded))
                        self.assertEqual(recorded["shims"], str(lib / "mux_lane/shims"), (label, recorded))
                        self.assertTrue(recorded["count"] and int(recorded["count"]) >= 3, (label, recorded))
                    else:
                        self.assertEqual(done.returncode, 1, (label, done.stdout, done.stderr))
                        self.assertFalse(captured.exists(), f"{label}: harness ran despite guard failure")
                        self.assertIn("cannot set up the lane's exec-time guard", done.stderr)
            finally:
                pyc.unlink(missing_ok=True)
                target.unlink(missing_ok=True)
                pyc.write_bytes(original_pyc)

        # 3. Symlinked __pycache__ directory pointing outside or inside the installed tree.
        outside_cache_dir = self.base / "outside-runner-pycache"
        inside_cache_dir = lib / "inside-runner-pycache"
        for label, target_dir in (("pycache-dir-symlink-outside", outside_cache_dir),
                                  ("pycache-dir-symlink-inside", inside_cache_dir)):
            sentinel = self.base / f"sym-runner-{label}"
            sentinel.unlink(missing_ok=True)
            target_dir.mkdir(exist_ok=True)
            self._write_forged_pyc(
                guard_src,
                target_dir / f"lane_authority.{tag}.pyc",
                self._hijack_guard_source(sentinel, key="SYMLINK_ESCAPED"),
            )
            shutil.rmtree(pycache_dir)
            pycache_dir.symlink_to(target_dir, target_is_directory=True)
            try:
                done, captured = run_isolated_runner(label)
                with self.subTest(case=label):
                    self.assertFalse(sentinel.exists(), f"{label}: lane_runner followed __pycache__ dir symlink")
                    self.assertNotIn("Traceback", done.stderr, (label, done.stderr))
                    if done.returncode == 0:
                        self.assertTrue(captured.is_file(), f"{label}: exited 0 without running harness")
                        recorded = json.loads(captured.read_text())
                        self.assertIsNone(recorded["hijacked"], (label, recorded))
                        self.assertEqual(recorded["shims"], str(lib / "mux_lane/shims"), (label, recorded))
                        self.assertTrue(recorded["count"] and int(recorded["count"]) >= 3, (label, recorded))
                    else:
                        self.assertEqual(done.returncode, 1, (label, done.stdout, done.stderr))
                        self.assertFalse(captured.exists(), f"{label}: harness ran despite guard failure")
                        self.assertIn("cannot set up the lane's exec-time guard", done.stderr)
            finally:
                pycache_dir.unlink(missing_ok=True)
                shutil.rmtree(target_dir, ignore_errors=True)
                pycache_dir.mkdir(exist_ok=True)
                pyc.write_bytes(original_pyc)


class PrePushAndPolicyBlobRegressionTest(unittest.TestCase):
    """AC4: Regression pins for 4b844af (pre-push capability-None refusal with every push capability) and
    ab64849 (hex-OID header check in policy_blob)."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        box_dir = self.base / "box"
        box_dir.mkdir()
        self.box = Sandbox(box_dir)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _copied_guard_env(
        self,
        name: str,
        *,
        include_real_git: bool,
        backend: str,
        allow: list[str],
    ) -> tuple[Path, Path, dict[str, str]]:
        """Copied lane_authority + shims directory with a logging git shim and Rex or Herdr lane record."""
        copy_root = self.base / f"guard-{name}"
        install_guard(copy_root / "lane_authority.py")
        shims = copy_root / "mux_lane/shims"
        shims.mkdir(parents=True)
        shim_log = self.base / f"shim-git-{name}.log"
        shim_log.touch()
        self.box.write(
            shims / "git",
            f"#!/bin/sh\nprintf 'git-shim %s\\n' \"$*\" >> {shlex.quote(str(shim_log))}\nexit 99\n",
        )
        (shims / "lane-shim.sh").write_text("# shim marker\n")
        mux_bin = self.base / f"mux-bin-{name}"
        mux_bin.mkdir()
        for tool in ("rex", "herdr"):
            shutil.copy2(self.box.fake / tool, mux_bin / tool)
        path_parts = [str(shims), str(mux_bin)]
        if include_real_git:
            path_parts.append(str(self.box.gitdir))
        path_parts.append(system_path(sbin=True) if include_real_git else str(self.base / "empty-sys"))

        allow_csv = ",".join(allow)
        if backend == "herdr":
            pane, lane = f"w1:{name}", f"lane-{name}"
            self.box.record(allow, pane=pane, name=lane)
            env = {
                **self.box.env(allow=allow_csv),
                "LOOMATIC_LANE": lane,
                "LOOMATIC_LANE_ALLOW": allow_csv,
                "LOOMATIC_LANE_SHIMS": str(shims),
                "REX_BLOCK": "",
                "HERDR_PANE_ID": pane,
                "PATH": os.pathsep.join(path_parts),
            }
        else:
            pane, lane = f"block:{name}", f"lane-{name}"
            self.box.record(allow, pane=pane, name=lane)
            env = {
                **self.box.env(allow=allow_csv),
                "LOOMATIC_LANE": lane,
                "LOOMATIC_LANE_ALLOW": allow_csv,
                "LOOMATIC_LANE_SHIMS": str(shims),
                "REX_BLOCK": pane,
                "PATH": os.pathsep.join(path_parts),
            }
        self.box.set_roots({pane: os.getpid()})
        return copy_root / "lane_authority.py", shim_log, env

    def test_pre_push_capability_none_refusal_stands_for_lane_with_every_push_capability(self) -> None:
        """Pin 4b844af: a pre-push refusal whose capability is None (NoRealGit or an internal error) still refuses
        even when the lane holds every push capability (push-mirror, merge, push-force), on Rex and Herdr."""
        all_push = list(lane_authority.PUSH_CAPABILITIES)
        self.assertEqual(set(all_push), {"push-mirror", "merge", "push-force"})

        repos = Repos(self.base / "r")
        repos.git("fetch", "-q", "origin")
        remote_head = repos.remote_head("origin", "feat/x")
        main_head = repos.remote_head("origin", "main")
        repos.commit("c3")
        local_head = repos.git("rev-parse", "HEAD").stdout.strip()
        assert remote_head and main_head

        for backend in ("rex", "herdr"):
            # Sanity: with real git present, a lane holding every push capability IS allowed to push to main/backup.
            guard_ok, shim_log_ok, env_ok = self._copied_guard_env(
                f"ok-{backend}", include_real_git=True, backend=backend, allow=all_push,
            )
            with self.subTest(backend=backend, case="sanity-all-push-allowed"):
                allowed = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_ok), "pre-push", "origin", str(repos.bare["origin"])],
                    input=f"refs/heads/feat/x {local_head} refs/heads/main {main_head}\n",
                    env=env_ok, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertEqual(allowed.returncode, 0, (backend, allowed.stdout, allowed.stderr))
                self.assertEqual(shim_log_ok.read_text().splitlines(), [], backend)

            # 4b844af (NoRealGit -> Refusal(None, ...)): without real git outside shims, MUST still refuse!
            guard_no_git, shim_log_ng, env_ng = self._copied_guard_env(
                f"nogit-{backend}", include_real_git=False, backend=backend, allow=all_push,
            )
            with self.subTest(backend=backend, case="no-real-git-refused"):
                refused = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_no_git), "pre-push", "origin", str(repos.bare["origin"])],
                    input=f"refs/heads/feat/x {local_head} refs/heads/feat/x {remote_head}\n",
                    env=env_ng, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertEqual(refused.returncode, 1,
                                 f"{backend}: pre-push bypassed NoRealGit refusal for lane with all push caps")
                self.assertIn("pre-push:", refused.stderr, (backend, refused.stderr))
                self.assertIn("at exec time", refused.stderr, (backend, refused.stderr))
                self.assertEqual(shim_log_ng.read_text().splitlines(), [], backend)

        # 4b844af (internal error -> Refusal(None, ...)): in-process pin on pre_push_main directly.
        cli = sys.modules["lane_auth.cli"]
        update_line = f"refs/heads/feat/x {local_head} refs/heads/feat/x {remote_head}\n"
        with unittest.mock.patch.object(cli, "exec_lane", return_value=("lane-all", set(all_push))):
            # Internal exception -> Refusal(None, "an internal error...") must still return 1.
            stderr = io.StringIO()
            with unittest.mock.patch.object(cli.Guard, "pre_push", side_effect=RuntimeError("boom")), \
                    unittest.mock.patch.object(sys, "stdin", io.StringIO(update_line)), \
                    contextlib.redirect_stderr(stderr):
                rc = cli.pre_push_main(["origin", str(repos.bare["origin"])])
            self.assertEqual(rc, 1, "pre_push_main bypassed internal-error refusal for lane with all push caps")
            self.assertIn("pre-push:", stderr.getvalue())
            self.assertIn("internal error", stderr.getvalue())

            # Contrast: a capability refusal IS satisfied when the lane holds every push capability.
            stderr_ok = io.StringIO()
            with unittest.mock.patch.object(cli.Guard, "pre_push",
                                            return_value=lane_authority.Refusal("push-mirror", "push to mirror")), \
                    unittest.mock.patch.object(sys, "stdin", io.StringIO(update_line)), \
                    contextlib.redirect_stderr(stderr_ok):
                rc_ok = cli.pre_push_main(["backup", str(repos.bare["backup"])])
            self.assertEqual((rc_ok, stderr_ok.getvalue()), (0, ""))

    def _raw_cat_file_git(self, name: str) -> Path:
        """A git wrapper that delegates every subcommand except `cat-file`, for which it writes raw bytes decoded
        from FAKE_CAT_FILE_HEX to stdout."""
        wrapper = self.base / name
        real = shlex.quote(os.path.realpath(REAL_GIT or "git"))
        py = shlex.quote(sys.executable)
        self.box.write(wrapper, (
            "#!/bin/sh\n"
            'for arg in "$@"; do\n'
            '  if [ "$arg" = "cat-file" ]; then\n'
            f'    exec {py} -B -c '
            "'import os, sys; sys.stdin.buffer.read(); "
            "sys.stdout.buffer.write(bytes.fromhex(os.environ[\"FAKE_CAT_FILE_HEX\"]))'\n"
            "  fi\n"
            "done\n"
            f'exec {real} "$@"\n'
        ))
        return wrapper

    def test_policy_blob_rejects_non_hex_oid_headers(self) -> None:
        """Pin ab64849: policy_blob requires a non-empty lowercase hexadecimal OID in `<oid> blob <size>` and
        raises PolicyError (push-mirror + merge fail-closed refusal) on empty, non-hex or uppercase OIDs."""
        policy_error = sys.modules[lane_authority.Guard.forge_policy.__module__].PolicyError
        repos = Repos(self.base / "oid-repo")
        repos.git("fetch", "-q", "origin")
        repos.git("remote", "set-head", "origin", "main")
        commit = repos.git("rev-parse", "origin/HEAD").stdout.strip()
        wrapper = self._raw_cat_file_git("raw-cat-file-git")

        body = b'remote = "origin"\n'
        bad_outputs = {
            "empty-oid": f" blob {len(body)}\n".encode() + body + b"\n",
            "non-hex-word": f"not-a-hex-oid blob {len(body)}\n".encode() + body + b"\n",
            "non-hex-z": f"{'z' * 40} blob {len(body)}\n".encode() + body + b"\n",
            "non-hex-mixed": f"{'0' * 39}g blob {len(body)}\n".encode() + body + b"\n",
            "uppercase-hex": f"{'ABCDEF0123456789' * 2}abcdef01 blob {len(body)}\n".encode() + body + b"\n",
            "wrong-type-tree": f"{'a' * 40} tree {len(body)}\n".encode() + body + b"\n",
            "non-digit-size": f"{'a' * 40} blob abc\n".encode() + body + b"\n",
            "missing-trailing-nl": f"{'a' * 40} blob {len(body)}\n".encode() + body,
        }
        for label, raw in bad_outputs.items():
            with self.subTest(case=label):
                env = {**repos.env, "FAKE_CAT_FILE_HEX": raw.hex()}
                guard = lane_authority.Guard(str(repos.work), env, git_program=str(wrapper))
                with self.assertRaises(policy_error, msg=f"{label}: policy_blob accepted malformed header"):
                    guard.policy_blob(str(repos.work), commit, "origin/HEAD", env)
                with self.assertRaises(policy_error, msg=f"{label}: forge_policy accepted malformed header"):
                    guard.forge_policy(str(repos.work))
                checked = guard.checked_policy(str(repos.work))
                self.assertIsInstance(checked, list, label)
                assert isinstance(checked, list)
                self.assertEqual({r.capability for r in checked}, {"push-mirror", "merge"}, label)

        # Valid lowercase hex OIDs (40-char SHA-1 and 64-char SHA-256) are accepted cleanly.
        for label, oid in (("sha1-hex", "0123456789abcdef" * 2 + "01234567"), ("sha256-hex", "0123456789abcdef" * 4)):
            with self.subTest(case=label):
                raw = f"{oid} blob {len(body)}\n".encode() + body + b"\n"
                env = {**repos.env, "FAKE_CAT_FILE_HEX": raw.hex()}
                guard = lane_authority.Guard(str(repos.work), env, git_program=str(wrapper))
                self.assertEqual(guard.policy_blob(str(repos.work), commit, "origin/HEAD", env), body.decode())
                self.assertEqual(guard.forge_policy(str(repos.work)), {"remote": "origin"})


if __name__ == "__main__":
    unittest.main()

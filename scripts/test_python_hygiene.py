#!/usr/bin/env python3
"""Interpreter hygiene of the managed hooks and launchers.

Every managed hook command and extension runs on the interpreter the bootstrap records
(~/.local/lib/loomatic/python3, harness_config.HOOK_PYTHON; never the link earlier syncs kept at the former path,
harness_config.FORMER_HOOK_PYTHON, which a sync removes) and fails closed with one line naming the fix when it is
unusable; a Python launcher started on an interpreter older than 3.11 (a fake python3 reporting
3.9 first on PATH stands for macOS's /usr/bin/python3) runs again on the recorded one, or stops with one
line. Hermetic: temporary homes only.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))

import engram_config  # noqa: E402
from harness_config import (  # noqa: E402
    FORMER_HOOK_PYTHON, HOOK_PYTHON, LANE_GUARD, hook_python_missing, hook_python_problem, lane_guard_command,
    record_hook_python, retire_former_hook_python,
)

# A python3 that runs the script it is given as Python 3.9 would see itself (version_info and version), on the
# real interpreter: a launcher's version check takes it for macOS's /usr/bin/python3.
FAKE_OLD = """#!/bin/sh
exec '{real}' -c 'import runpy, sys
sys.version_info = (3, 9, 6, "final", 0)
sys.version = "3.9.6 (fake) [Clang]"
sys.argv = sys.argv[2:] if sys.argv[1:2] == ["-B"] else sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")' "$@"
"""
# The interpreter an install records, as a separate file: a launcher re-running on it is seen to run anew.
RECORDED = "#!/bin/sh\nexec '{real}' \"$@\"\n"
LAUNCHERS = ("mux/bin/lane", "herdr/bin/herdr-service")


def clean_env(**extra: str) -> dict[str, str]:
    """The environment without the lane variables of the session running the test (its own lane, if any), the Pi
    locations that would send a launcher to the real agent directory or memory home, CI runner flags, nor anything
    that chooses a multiplexer backend (the session's, MUX_BACKEND, a config home with the user's mux/config.toml)."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("LOOMATIC_LANE", "GIT_CONFIG_"))
           and key not in ("HERDR_PANE_ID", "HERDR_ENV", "REX_BLOCK", "REX_SESSION", "MUX_BACKEND", "XDG_CONFIG_HOME",
                           "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME", "CI", "GITHUB_ACTIONS")}
    for shims in {os.environ.get("LOOMATIC_LANE_SHIMS")} - {None, ""}:
        env["PATH"] = os.pathsep.join(entry for entry in env.get("PATH", "").split(os.pathsep)
                                      if os.path.realpath(entry) != os.path.realpath(shims))
    return {**env, "PYTHONDONTWRITEBYTECODE": "1", **extra}


class Base(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="py-hygiene-")
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.bin = self.base / "old-bin"
        self.bin.mkdir()
        self.write(self.bin / "python3", FAKE_OLD.format(real=sys.executable))

    def tearDown(self) -> None:
        self.tmp.cleanup()

    @staticmethod
    def write(path: Path, text: str) -> Path:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        path.chmod(0o755)
        return path

    def record(self, target: str | Path | None = None, relative: str = HOOK_PYTHON) -> Path:
        """The link an install leaves (`relative`: HOOK_PYTHON, or the one earlier syncs kept at FORMER_HOOK_PYTHON);
        by default to a wrapper of the real interpreter (another file)."""
        if target is None:
            target = self.write(self.base / "recorded-python", RECORDED.format(real=sys.executable))
        link = self.home / relative
        link.parent.mkdir(parents=True, exist_ok=True)
        link.unlink(missing_ok=True)
        link.symlink_to(target)
        return link

    def old_env(self, **extra: str) -> dict[str, str]:
        """HOME the temporary home and the fake 3.9 python3 first on PATH."""
        env = clean_env(HOME=str(self.home), **extra)
        return {**env, "PATH": f"{self.bin}{os.pathsep}{env.get('PATH', '')}"}


class LauncherTests(Base):
    def run_launcher(self, launcher: str, **extra: str) -> subprocess.CompletedProcess[str]:
        # Through PATH's python3, as the launcher's `#!/usr/bin/env python3` line runs it.
        return subprocess.run(["python3", str(ROOT / launcher), "--help"], capture_output=True, text=True,
                              env=self.old_env(**extra), timeout=60, cwd=self.base)

    def test_the_fake_is_an_old_python(self) -> None:
        shown = subprocess.run(["python3", "-c", "import sys; print(sys.version_info[:2])"], capture_output=True,
                               text=True, env=self.old_env(), timeout=30)
        self.assertEqual(shown.returncode, 1, "run_path takes a file, not -c")  # the fake runs scripts only
        probe = self.write(self.base / "probe.py", "import sys\nprint(tuple(sys.version_info[:2]))\n")
        shown = subprocess.run(["python3", str(probe)], capture_output=True, text=True, env=self.old_env(), timeout=30)
        self.assertEqual(shown.stdout.strip(), "(3, 9)")

    def test_an_old_python_without_a_recorded_one_stops_with_one_line(self) -> None:
        for launcher in LAUNCHERS:
            result = self.run_launcher(launcher)
            self.assertEqual(result.returncode, 1, (launcher, result.stderr))
            self.assertEqual(result.stdout, "")
            lines = result.stderr.splitlines()
            self.assertEqual(len(lines), 1, result.stderr)
            name = Path(launcher).name
            self.assertTrue(lines[0].startswith(f"{name}: needs Python 3.11+, not 3.9.6 ("), lines[0])
            self.assertIn(f"none is recorded at {self.home / HOOK_PYTHON}: rerun the Loomatic bootstrap", lines[0])

    def test_an_old_python_runs_the_launcher_again_on_the_recorded_one(self) -> None:
        self.record()
        for launcher in LAUNCHERS:
            result = self.run_launcher(launcher)
            self.assertEqual(result.returncode, 0, (launcher, result.stderr))
            # Each launcher names itself: `lane` with no backend chosen (its help needs none; there is no built-in
            # one), `herdr-service` as such.
            self.assertIn(f"usage: {Path(launcher).name}", result.stdout)
            self.assertEqual(result.stderr, "", launcher)
        self.assertFalse((self.home / ".config/mux/config.toml").exists())

    def test_a_recorded_python_that_is_old_too_stops_instead_of_looping(self) -> None:
        self.record(self.bin / "python3")  # the recorded file is the old python itself
        result = subprocess.run([str(self.home / HOOK_PYTHON), str(ROOT / LAUNCHERS[0]), "--help"],
                                capture_output=True, text=True, env=self.old_env(), timeout=60)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("needs Python 3.11+, not 3.9.6", result.stderr)
        # It names what is wrong: one is recorded, and it is too old.
        self.assertIn(f"and the one recorded at {self.home / HOOK_PYTHON} is not 3.11+ either", result.stderr)
        self.assertNotIn("none is recorded", result.stderr)

    def test_a_forking_recorded_wrapper_of_an_old_python_stops_instead_of_looping(self) -> None:
        # A wrapper that does not exec (a new pid for the python it starts) around an old python: the launcher
        # runs again on it at most once. The depth bound only keeps a regression from looping forever.
        wrapper = self.write(self.base / "forking-python", (
            '#!/bin/sh\nn=${HYGIENE_DEPTH:-0}\nif [ "$n" -ge 4 ]; then echo looped >&2; exit 99; fi\n'
            f'HYGIENE_DEPTH=$((n + 1)) \'{self.bin / "python3"}\' "$@"\n'))
        self.record(wrapper)
        for launcher in LAUNCHERS:
            result = self.run_launcher(launcher)
            self.assertEqual(result.returncode, 1, (launcher, result.stderr))
            self.assertNotIn("looped", result.stderr)
            self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
            self.assertIn("is not 3.11+ either", result.stderr)

    def test_a_mux_launcher_on_the_herdr_backend_chains_into_a_herdr_launcher(self) -> None:
        # mux/bin/mux-service runs again on the recorded python, then execs herdr-service, whose
        # `#!/usr/bin/env python3` line starts the old python once more (same pid): it must run again too.
        self.record()
        herdr_bin = str(ROOT / "herdr/bin")
        for backend in ({"MUX_BACKEND": "herdr"}, {"HERDR_ENV": "1"}):
            env = self.old_env(**backend)
            env["PATH"] = f"{self.bin}{os.pathsep}{herdr_bin}{os.pathsep}{env['PATH']}"
            result = subprocess.run(["python3", str(ROOT / "mux/bin/mux-service"), "--help"], capture_output=True,
                                    text=True, env=env, timeout=60, cwd=self.base)
            self.assertEqual(result.returncode, 0, (backend, result.stderr))
            self.assertIn("usage: herdr-service", result.stdout)
        # The marker never outlives the re-run: a 3.11+ launcher clears it for whatever it starts.
        probe = self.write(self.base / "env-probe", "#!/bin/sh\nprintf '%s' \"${LOOMATIC_PYTHON_REEXEC-unset}\"\n")
        shown = subprocess.run([sys.executable, "-c", (
            "import os, runpy, sys\nos.environ['LOOMATIC_PYTHON_REEXEC'] = '1'\n"
            "runpy.run_path(sys.argv[1], run_name='not-main')\nos.execv(sys.argv[2], [sys.argv[2]])"),
            str(ROOT / "mux/bin/lane"), str(probe)],
            capture_output=True, text=True, env=clean_env(HOME=str(self.home)), timeout=60)
        self.assertEqual(shown.stdout, "unset", shown.stderr)

    def test_a_directory_or_a_file_without_x_at_the_link_is_no_python(self) -> None:
        # Never an os.execv PermissionError traceback.
        link = self.home / HOOK_PYTHON
        for make in ("directory", "file"):
            link.parent.mkdir(parents=True, exist_ok=True)
            if make == "directory":
                link.mkdir()
            else:
                link.write_text("#!/bin/sh\nexit 0\n")
                link.chmod(0o644)
            for launcher in LAUNCHERS:
                result = self.run_launcher(launcher)
                self.assertEqual(result.returncode, 1, (make, launcher, result.stderr))
                self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
                self.assertIn(f"none is recorded at {link}", result.stderr)
            for launcher, name in (("engram/bin/agent-memory", "agent-memory"), ("pi/bin/pi-memory", "pi-memory")):
                refused = subprocess.run([str(ROOT / launcher), "status"], capture_output=True, text=True,
                                         env=self.old_env(), timeout=30)
                self.assertEqual(refused.returncode, 2, (make, launcher, refused.stderr))
                self.assertTrue(refused.stderr.startswith(f"{name}: no Python 3.11+ recorded at "), refused.stderr)
            if make == "directory":
                link.rmdir()
            else:
                link.unlink()

    def test_every_python_launcher_and_plugin_checks_first_and_parses_on_39(self) -> None:
        import ast
        # The bootstrap's own check runs before any import an old python cannot read.
        ast.parse((ROOT / "scripts/bootstrap.py").read_text(), feature_version=(3, 9))
        sources = [*sorted((ROOT / "mux/bin").iterdir()),
                   *(ROOT / "herdr/bin" / name for name in ("herdr-job", "herdr-heavy", "herdr-layout",
                                                             "herdr-service", "via-mac-egress")),
                   ROOT / "herdr/plugins/laneguard/laneguard.py", ROOT / "herdr/plugins/autoname/autoname.py"]
        checks: set[str] = set()
        for path in sources:
            text = path.read_text()
            ast.parse(text, feature_version=(3, 9))  # no syntax an old python cannot read before the check
            body = [node for node in ast.parse(text).body
                    if not (isinstance(node, ast.Expr) and isinstance(node.value, ast.Constant))]
            # from __future__, import sys, then the check: nothing else runs before it.
            self.assertIsInstance(body[0], ast.ImportFrom, path)
            self.assertEqual(ast.unparse(body[1]), "import sys", path)
            self.assertIsInstance(body[2], ast.If, path)
            self.assertEqual(ast.unparse(body[2].test), "sys.version_info < (3, 11)", path)
            # The recorded link only, never the former one.
            check = ast.unparse(body[2])
            self.assertIn(f"~/{HOOK_PYTHON}", check, path)
            self.assertNotIn(FORMER_HOOK_PYTHON, check, path)
            # On 3.11+ it clears the re-run marker, so a launcher it execs checks its own interpreter.
            self.assertIn("os.environ.pop('LOOMATIC_PYTHON_REEXEC', None)", ast.unparse(body[2].orelse[-1]), path)
            checks.add(ast.dump(body[2]))
        # One block, kept equal in every file: each is installed on its own, so none can import it.
        self.assertEqual(len(sources), 13)
        self.assertEqual(len(checks), 1, "the version check differs between launchers or plugins")

    def test_the_bootstrap_names_the_fix_on_an_old_python(self) -> None:
        result = subprocess.run(["python3", str(ROOT / "scripts/bootstrap.py"), "--help"], capture_output=True,
                                text=True, env=self.old_env(), timeout=60)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
        self.assertIn("bootstrap: needs Python 3.11+ (tomllib), not 3.9.6", result.stderr)

    def test_plugins_and_shell_launchers_name_the_recorded_python(self) -> None:
        import tomllib
        for plugin in ("laneguard", "autoname"):
            manifest = tomllib.loads((ROOT / f"herdr/plugins/{plugin}/herdr-plugin.toml").read_text())
            for event in manifest["events"]:
                command = event["command"][2]
                self.assertIn(f'"$HOME/{HOOK_PYTHON}"', command)
                self.assertNotIn(FORMER_HOOK_PYTHON, command)
                self.assertIn("|| py=python3;", command)
        for launcher, name in (("engram/bin/agent-memory", "agent-memory"), ("pi/bin/pi-memory", "pi-memory")):
            missing = subprocess.run([str(ROOT / launcher), "status"], capture_output=True, text=True,
                                     env=self.old_env(), timeout=30)
            self.assertEqual(missing.returncode, 2, missing.stderr)
            self.assertEqual(missing.stderr.strip(), f"{name}: no Python 3.11+ recorded at {self.home / HOOK_PYTHON}: "
                                                     "rerun the Loomatic bootstrap with Python 3.11+")


class HookTests(Base):
    """The lane guard's and Engram's hook commands, through sh as the harnesses run them."""

    def payload(self, harness: str, command: str) -> str:
        if harness == "agy":
            return json.dumps({"toolCall": {"name": "run_command", "args": {"CommandLine": command}},
                               "workspacePaths": [str(self.base)]})
        return json.dumps({"tool_name": "Bash", "cwd": str(self.base), "tool_input": {"command": command}})

    def hook(self, harness: str, command: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(["sh", "-c", lane_guard_command(self.home, harness)], input=self.payload(harness, command),
                              capture_output=True, text=True, env=self.old_env(**env), timeout=60, cwd=self.base)

    def install_guard(self) -> None:
        guard = self.home / LANE_GUARD
        guard.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(ROOT / "mux/lib/lane_authority.py", guard)
        shutil.copytree(ROOT / "mux/lib/lane_auth", guard.parent / "lane_auth",  # the package the guard loads
                        ignore=shutil.ignore_patterns("__pycache__"))

    def test_the_lane_guard_fails_closed_without_the_recorded_python(self) -> None:
        self.install_guard()
        missing = hook_python_missing(self.home)
        for harness in ("claude", "codex"):
            for command in ("gh pr merge 1", "sleep 1 &"):  # tier 1 and tier 2 of the prefilter
                result = self.hook(harness, command, LOOMATIC_LANE="lane-x")
                self.assertEqual((result.returncode, result.stdout), (2, ""), (harness, command, result.stderr))
                self.assertEqual(result.stderr.strip(), missing)
            # A command the prefilter skips, and any command outside a lane, never needs it.
            self.assertEqual(self.hook(harness, "ls -la", LOOMATIC_LANE="lane-x").returncode, 0)
            self.assertEqual(self.hook(harness, "gh pr merge 1").returncode, 0)
        for command in ("gh pr merge 1", "sleep 1 &"):
            result = self.hook("agy", command, LOOMATIC_LANE="lane-x")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(json.loads(result.stdout), {"decision": "deny", "reason": missing})
        self.assertEqual(json.loads(self.hook("agy", "ls -la", LOOMATIC_LANE="lane-x").stdout), {"decision": "ask"})

    def test_the_lane_guard_runs_on_the_recorded_python_not_the_old_one_on_path(self) -> None:
        self.install_guard()
        self.record()
        for harness in ("claude", "codex"):
            refused = self.hook(harness, "gh pr merge 1", LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="")
            self.assertEqual(refused.returncode, 0, refused.stderr)
            decision = json.loads(refused.stdout)["hookSpecificOutput"]["permissionDecision"]
            self.assertEqual(decision, "deny")
            allowed = self.hook(harness, "gh pr merge 1", LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="merge")
            self.assertEqual((allowed.returncode, allowed.stdout), (0, ""), allowed.stderr)
        refused = self.hook("agy", "gh pr merge 1", LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="")
        self.assertEqual(json.loads(refused.stdout)["decision"], "deny")

    def test_the_engram_hook_fails_closed_without_the_recorded_python(self) -> None:
        hook = self.home / engram_config.HOOK_TARGET
        self.write(hook, "#!/usr/bin/env python3\nimport sys\nprint('hook ran on', sys.argv[1])\n")
        for harness in ("claude", "codex"):
            command = engram_config.hook_command(self.home, harness)
            self.assertNotIn("python3 '", command.replace(str(self.home / HOOK_PYTHON), ""))
            missing = subprocess.run(["sh", "-c", command], capture_output=True, text=True, env=self.old_env(),
                                     timeout=30)
            self.assertEqual((missing.returncode, missing.stdout), (2, ""))
            self.assertEqual(missing.stderr.strip(), hook_python_missing(self.home))
        self.record()
        ran = subprocess.run(["sh", "-c", engram_config.hook_command(self.home, "claude")], capture_output=True,
                             text=True, env=self.old_env(), timeout=30)
        self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "hook ran on claude"), ran.stderr)

    def test_the_antigravity_engram_hook_answers_json_without_the_recorded_python(self) -> None:
        # Antigravity expects a JSON object on every SessionStart exit and memory never blocks a
        # session: the line goes to stderr and, as an injected system message, to the session; exit 0.
        command = engram_config.hook_command(self.home, "antigravity")
        self.assertNotIn("python3 '", command.replace(str(self.home / HOOK_PYTHON), ""))
        missing = subprocess.run(["sh", "-c", command], input="{}", capture_output=True, text=True,
                                 env=self.old_env(), timeout=30)
        self.assertEqual(missing.returncode, 0, missing.stderr)
        self.assertEqual(missing.stderr.strip(), hook_python_missing(self.home))
        self.assertEqual(json.loads(missing.stdout),
                         {"injectSteps": [{"systemMessage": {"systemMessage": hook_python_missing(self.home)}}]})

    def test_a_directory_at_the_link_fails_closed_in_every_hook(self) -> None:
        # `[ -x ]` holds on a directory, so the hooks ran it (exit 126, which Claude Code takes for
        # a non-blocking error; Antigravity fell through to ask). The link must be an executable file.
        self.install_guard()
        link = self.home / HOOK_PYTHON
        link.mkdir(parents=True)
        missing = hook_python_missing(self.home)
        for harness in ("claude", "codex"):
            result = self.hook(harness, "gh pr merge 1", LOOMATIC_LANE="lane-x")
            self.assertEqual((result.returncode, result.stderr.strip()), (2, missing), harness)
        result = self.hook("agy", "gh pr merge 1", LOOMATIC_LANE="lane-x")
        self.assertEqual(json.loads(result.stdout), {"decision": "deny", "reason": missing})
        engram = subprocess.run(["sh", "-c", engram_config.hook_command(self.home, "claude")], capture_output=True,
                                text=True, env=self.old_env(), timeout=30)
        self.assertEqual((engram.returncode, engram.stderr.strip()), (2, missing))
        shims = ROOT / "mux/lib/mux_lane/shims"
        env = self.old_env(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_SHIMS=str(shims))
        env["PATH"] = f"{shims}{os.pathsep}{env['PATH']}"
        shim = subprocess.run([str(shims / "gh"), "pr", "merge", "1"], capture_output=True, text=True, env=env,
                              timeout=30, cwd=self.base)
        self.assertEqual(shim.returncode, 2, shim.stderr)
        self.assertTrue(shim.stderr.startswith("gh: lane guard: no Python 3.11+ at "), shim.stderr)

    def test_a_root_session_is_never_refused_whatever_is_at_the_link(self) -> None:
        # The coordinator (LOOMATIC_LANE unset) cannot be locked out of its shell tool: every lane guard hook
        # answers neutrally before looking at the recorded interpreter, missing or broken.
        self.install_guard()
        link = self.home / HOOK_PYTHON
        for state in ("missing", "directory", "dangling"):
            if state == "directory":
                link.mkdir(parents=True)
            elif state == "dangling":
                link.rmdir()
                link.symlink_to(self.base / "gone")
            for command in ("gh pr merge 1", "git push origin main", "sleep 1 &", "forge-task finish 1", "ls"):
                for harness in ("claude", "codex"):
                    result = self.hook(harness, command)
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""),
                                     (state, harness, command))
                result = self.hook("agy", command)
                self.assertEqual((result.returncode, json.loads(result.stdout)), (0, {"decision": "ask"}),
                                 (state, command))

    def test_the_fail_closed_line_names_one_command_that_restores_the_link(self) -> None:
        hook = self.home / engram_config.HOOK_TARGET
        self.write(hook, "#!/usr/bin/env python3\nimport sys\nprint('hook ran on', sys.argv[1])\n")
        missing = hook_python_missing(self.home)
        self.assertIn("python3 scripts/bootstrap.py install --yes --skip-dependency-install", missing)
        restore = missing.split("restore the link alone: ", 1)[1]
        restore = restore.replace("<absolute path of a Python 3.11+>", sys.executable)
        done = subprocess.run(["sh", "-c", restore], capture_output=True, text=True, env=self.old_env(), timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        ran = subprocess.run(["sh", "-c", engram_config.hook_command(self.home, "claude")], capture_output=True,
                             text=True, env=self.old_env(), timeout=30)
        self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "hook ran on claude"), ran.stderr)

    def test_a_remote_lane_without_a_reported_guard_runs_no_python(self) -> None:
        # The line typed into a remote lane's pane once ran a bare python3 (which the guard then pinned as
        # LOOMATIC_LANE_PYTHON: 3.9 on macOS failed every shimmed git push), later the recorded link, else python3.
        # A peer that reported no guard now gets the refusal alone, whatever is installed there: no interpreter runs.
        sys.path.insert(0, str(ROOT / "mux/lib"))
        try:
            from mux_lane import backend_herdr, ctx
        finally:
            sys.path.remove(str(ROOT / "mux/lib"))
        before = ctx.MACHINE
        ctx.MACHINE = "peer"
        try:
            line = backend_herdr.lane_env_line()
        finally:
            ctx.MACHINE = before
        self.write(self.home / ".local/lib/mux/lane_authority.py",
                   "import sys\nprint('export LOOMATIC_LANE_SHIMS=/tmp')\n")
        script = f"{line}; printf '%s' \"STARTED ${{LOOMATIC_LANE_SHIMS-unset}}\""
        for links in ((), (FORMER_HOOK_PYTHON,), (HOOK_PYTHON, FORMER_HOOK_PYTHON)):
            for relative in (HOOK_PYTHON, FORMER_HOOK_PYTHON):
                (self.home / relative).unlink(missing_ok=True)
            for relative in links:
                self.record(None, relative)
            shown = subprocess.run(["sh", "-c", script], capture_output=True, text=True, env=self.old_env(),
                                   timeout=30)
            self.assertEqual((shown.returncode, shown.stdout), (1, ""), (links, shown.stderr))
            self.assertIn(backend_herdr.GUARD_SETUP_FAILED, shown.stderr)

    def test_a_lane_shim_without_any_python_refuses(self) -> None:
        shims = ROOT / "mux/lib/mux_lane/shims"
        env = self.old_env(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_SHIMS=str(shims))
        env["PATH"] = f"{shims}{os.pathsep}{env['PATH']}"
        result = subprocess.run([str(shims / "gh"), "pr", "merge", "1"], capture_output=True, text=True, env=env,
                                timeout=30, cwd=self.base)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(result.stderr.strip(), f"gh: lane guard: no Python 3.11+ at {self.home / HOOK_PYTHON}: "
                                                "rerun the Loomatic bootstrap with Python 3.11+")


class RecordTests(Base):
    def test_record_points_the_link_at_an_absolute_interpreter_once(self) -> None:
        self.assertTrue(record_hook_python(self.home, sys.executable))
        link = self.home / HOOK_PYTHON
        self.assertEqual(os.readlink(link), sys.executable)
        self.assertFalse(record_hook_python(self.home, sys.executable), "an unchanged link is not rewritten")
        other = self.write(self.base / "other-python", RECORDED.format(real=sys.executable))
        self.assertTrue(record_hook_python(self.home, str(other)))
        self.assertEqual(os.readlink(link), str(other))
        self.assertEqual([path.name for path in link.parent.iterdir()], ["python3"], "no staged link is left")
        for bad in ("python3", str(self.base / "missing")):
            with self.assertRaises(ValueError):
                record_hook_python(self.home, bad)

    def test_record_writes_only_the_recorded_link(self) -> None:
        former = self.home / FORMER_HOOK_PYTHON
        former.parent.mkdir(parents=True)
        former.symlink_to(self.base / "an-older-python")  # a link an earlier sync left
        self.assertTrue(record_hook_python(self.home, sys.executable))
        self.assertEqual(os.readlink(self.home / HOOK_PYTHON), sys.executable)
        self.assertEqual(os.readlink(former), str(self.base / "an-older-python"), "the former link is not written")
        self.assertFalse(record_hook_python(self.home, sys.executable), "an unchanged link is not rewritten")

    def test_the_former_link_goes_only_when_it_named_the_same_interpreter(self) -> None:
        """retire_former_hook_python removes ~/.local/lib/dotfiles/python3 (then the directory, once empty) only
        when it is a link to one of the interpreters given (what HOOK_PYTHON named before and after this run);
        anything else there is kept and named. Mutations caught: removing a link elsewhere, a file or a directory,
        or a directory holding anything else."""
        former = self.home / FORMER_HOOK_PYTHON
        self.assertIsNone(retire_former_hook_python(self.home, {sys.executable}), "nothing there: nothing to say")
        former.parent.mkdir(parents=True)
        former.symlink_to(sys.executable)
        self.assertIn("Removed", retire_former_hook_python(self.home, {"/an/older/python3", sys.executable}) or "")
        self.assertFalse(os.path.lexists(former.parent), "its directory goes once empty")
        for kind in ("elsewhere", "file", "directory", "beside another file"):
            with self.subTest(kind=kind):
                former.parent.mkdir(parents=True, exist_ok=True)
                if kind == "file":
                    former.write_text("#!/bin/sh\n")
                elif kind == "directory":
                    former.mkdir()
                else:
                    former.symlink_to("/an/older/python3" if kind == "elsewhere" else sys.executable)
                if kind == "beside another file":
                    (former.parent / "notes").write_text("mine")
                    self.assertIn("Removed", retire_former_hook_python(self.home, {sys.executable}) or "")
                    self.assertFalse(os.path.lexists(former))
                    self.assertTrue((former.parent / "notes").is_file(), "the directory keeps what is not ours")
                    continue
                note = retire_former_hook_python(self.home, {sys.executable}) or ""
                self.assertIn("is kept", note)
                self.assertTrue(os.path.lexists(former), kind)
                if former.is_dir() and not former.is_symlink():
                    former.rmdir()
                else:
                    former.unlink()

    def test_a_conflict_at_the_former_link_no_longer_stops_the_install(self) -> None:
        former = self.home / FORMER_HOOK_PYTHON
        former.mkdir(parents=True)
        self.assertIsNone(hook_python_problem(self.home, sys.executable))
        self.assertTrue(record_hook_python(self.home, sys.executable))
        self.assertTrue(former.is_dir(), "never touched")
        (self.home / HOOK_PYTHON).unlink()
        (self.home / HOOK_PYTHON).parent.rmdir()
        (self.home / HOOK_PYTHON).parent.symlink_to(self.base)  # a symlinked directory on the way
        self.assertIn("must be a real directory", hook_python_problem(self.home, sys.executable) or "")

    def test_the_rollback_journals_the_link_and_the_former_links_directory(self) -> None:
        import tomllib
        from bootstrap import BootstrapApp
        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest, dry_run=False)
        paths = app.configuration_rollback_paths(["git"])
        self.assertIn(self.home / ".local", paths)  # the link's topmost missing ancestor, once
        self.assertEqual(paths.count(self.home / ".local"), 1)
        (self.home / FORMER_HOOK_PYTHON).parent.mkdir(parents=True)
        (self.home / FORMER_HOOK_PYTHON).symlink_to(sys.executable)
        paths = app.configuration_rollback_paths(["git"])
        self.assertIn((self.home / FORMER_HOOK_PYTHON).parent, paths)
        self.assertIn((self.home / HOOK_PYTHON).parent, paths)

    def test_record_refuses_a_symlinked_directory_on_the_way(self) -> None:
        elsewhere = self.base / "elsewhere"
        elsewhere.mkdir()
        (self.home / ".local").mkdir()
        (self.home / ".local/lib").symlink_to(elsewhere)
        with self.assertRaises(ValueError):
            record_hook_python(self.home, sys.executable)
        self.assertEqual(list(elsewhere.iterdir()), [])

    def test_a_problem_at_the_link_is_named_before_anything_is_written(self) -> None:
        self.assertIsNone(hook_python_problem(self.home, sys.executable))
        link = self.home / HOOK_PYTHON
        link.mkdir(parents=True)
        self.assertIn("is not a link", hook_python_problem(self.home, sys.executable) or "")
        link.rmdir()
        link.write_text("")
        self.assertIn("is not a link", hook_python_problem(self.home, sys.executable) or "")
        with self.assertRaises(ValueError):
            record_hook_python(self.home, sys.executable)
        link.unlink()
        self.assertIn("not an absolute executable", hook_python_problem(self.home, str(self.base)) or "")

    def test_the_recorded_python_prefers_the_path_name_of_the_same_file(self) -> None:
        # Homebrew's sys.executable (opt/python@3.X) goes with its formula; the python3 on PATH that
        # is the same file (/opt/homebrew/bin/python3) follows brew's current Python. Another file never wins.
        same = self.base / "same-bin"
        same.mkdir()
        (same / "python3").symlink_to(os.path.realpath(sys.executable))
        script = "import sys; sys.path.insert(0, sys.argv[1]); import harness_config; print(harness_config.bootstrap_python())"
        for path, expected in ((str(same), str(same / "python3")), (str(self.bin), sys.executable)):
            shown = subprocess.run([sys.executable, "-c", script, str(ROOT / "scripts")], capture_output=True,
                                   text=True, env=clean_env(PATH=path), timeout=30)
            if path == str(self.bin) and sys.prefix != sys.base_prefix:
                expected = sys._base_executable
            self.assertEqual(shown.stdout.strip(), expected, shown.stderr)

    def test_an_install_records_the_link_before_any_component_is_synced(self) -> None:
        # The hooks, shims and launchers a sync writes run on the link, so it exists first; a
        # conflict at the link stops the install at its preflight, before any write.
        import contextlib
        import io
        import tomllib
        from bootstrap import BootstrapApp
        from bootstrap_journal import BootstrapError
        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest, dry_run=False)
        seen: list[tuple[str, bool]] = []
        original = app.sync_component

        def spy(component: str) -> None:
            seen.append((component, (self.home / HOOK_PYTHON).is_symlink()))
            original(component)

        app.sync_component = spy  # type: ignore[method-assign]
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertEqual(seen, [("git", True)])
        self.assertEqual(os.path.realpath(self.home / HOOK_PYTHON), os.path.realpath(sys.executable))

        home = self.base / "conflict-home"
        (home / HOOK_PYTHON).mkdir(parents=True)
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        app.sync_component = spy  # type: ignore[method-assign]
        seen.clear()
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(BootstrapError) as raised:
                app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertIn("is not a link", str(raised.exception))
        self.assertEqual(seen, [], "no component was synced")
        self.assertFalse((home / ".gitconfig").exists())

        # A failure after it rolls the link back with the files that run on it: the home is as it was.
        home = self.base / "failing-home"
        home.mkdir()
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)

        def failing(component: str) -> None:
            seen.append((component, (home / HOOK_PYTHON).is_symlink()))
            raise OSError("injected failure")

        app.sync_component = failing  # type: ignore[method-assign]
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(OSError):
                app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertEqual(seen, [("git", True)])
        self.assertFalse(os.path.lexists(home / ".local"), "nor the directories recording it created")

        # A home an earlier sync left with the former link to the same interpreter: the install removes it (and
        # its directory) before the components run, and a failure restores both as they were, and removes the
        # recorded link with the directory recording it created.
        from harness_config import bootstrap_python
        home = self.base / "former-home"
        (home / FORMER_HOOK_PYTHON).parent.mkdir(parents=True)
        (home / FORMER_HOOK_PYTHON).symlink_to(bootstrap_python())
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        former: list[bool] = []

        def failing_after_retiring(component: str) -> None:
            seen.append((component, (home / HOOK_PYTHON).is_symlink()))
            former.append(os.path.lexists((home / FORMER_HOOK_PYTHON).parent))
            raise OSError("injected failure")

        app.sync_component = failing_after_retiring  # type: ignore[method-assign]
        seen.clear()
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(OSError):
                app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertEqual(seen, [("git", True)], "the link was recorded before the component")
        self.assertEqual(former, [False], "the former link and its directory went first")
        self.assertEqual(os.readlink(home / FORMER_HOOK_PYTHON), bootstrap_python())
        self.assertFalse(os.path.lexists((home / HOOK_PYTHON).parent))

    def test_an_install_records_it_and_a_dry_run_does_not(self) -> None:
        env = clean_env(HOME=str(self.home), LOOMATIC_REX_AGENT_SETUP="0")
        base = [sys.executable, str(ROOT / "scripts/bootstrap.py"), "install", "--yes", "--packages", "git",
                "--skip-dependency-install", "--home", str(self.home)]
        dry = subprocess.run([*base, "--dry-run"], capture_output=True, text=True, env=env, timeout=300)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertFalse(os.path.lexists(self.home / HOOK_PYTHON))
        self.assertIn("Would record the hooks' Python", dry.stdout + dry.stderr)
        real = subprocess.run(base, capture_output=True, text=True, env=env, timeout=300)
        self.assertEqual(real.returncode, 0, real.stdout + real.stderr)
        self.assertEqual(os.path.realpath(self.home / HOOK_PYTHON), os.path.realpath(sys.executable))
        self.assertFalse(os.path.lexists(self.home / FORMER_HOOK_PYTHON), "the former link is never written")


class GateTests(Base):
    def test_clean_env_points_no_run_at_the_real_pi_locations(self) -> None:
        # A launcher run here (pi-memory, agent-memory) would read the real agent directory or memory home, and
        # ambient CI flags must not leak into local-mode gate tests.
        from unittest import mock
        names = ("PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME", "LOOMATIC_LANE", "HERDR_PANE_ID", "REX_BLOCK",
                 "CI", "GITHUB_ACTIONS")
        with mock.patch.dict(os.environ, dict.fromkeys(names, str(self.base / "real"))):
            env = clean_env()
        self.assertEqual([name for name in names if name in env], [])

    def test_the_lane_types_check_skips_without_basedpyright(self) -> None:
        # A machine or a stripped PATH without basedpyright skips with one note, never failing.
        empty = self.base / "empty-bin"
        empty.mkdir()
        result = subprocess.run([sys.executable, str(ROOT / "scripts/check_lane_types.py")], capture_output=True,
                                text=True, env=clean_env(PATH=str(empty)), timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(result.stderr, "")
        lines = result.stdout.splitlines()
        self.assertEqual(len(lines), 1, result.stdout)
        self.assertTrue(lines[0].startswith("[check_lane_types] SKIP: basedpyright is not on PATH"), lines[0])

    def test_the_lane_types_check_fails_in_ci_without_basedpyright(self) -> None:
        # In CI (CI or GITHUB_ACTIONS set), missing basedpyright fails closed instead of skipping.
        empty = self.base / "empty-bin"
        empty.mkdir()
        for ci_var in ("CI", "GITHUB_ACTIONS"):
            with self.subTest(ci_var=ci_var):
                result = subprocess.run([sys.executable, str(ROOT / "scripts/check_lane_types.py")],
                                        capture_output=True, text=True,
                                        env=clean_env(PATH=str(empty), **{ci_var: "true"}), timeout=60)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertEqual(result.stdout, "")
                lines = result.stderr.splitlines()
                self.assertEqual(len(lines), 1, result.stderr)
                self.assertTrue(lines[0].startswith("[check_lane_types] FAILED: basedpyright is not on PATH"),
                                lines[0])


# Hook commands exactly as a sync before the hooks' interpreter moved (commit 2a169b9) wrote them, frozen here as
# literals for a home at /HOME (@MISSING@: its missing-interpreter line; @HARNESS@: claude or codex), never derived
# from the production helpers, so a drift in harness_config.legacy_hook_command cannot follow them unseen.
PRE_MOVE_MISSING = (
    "dotfiles: no Python 3.11+ recorded at /HOME/.local/lib/dotfiles/python3 (the interpreter of the managed "
    "hooks): rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the dotfiles checkout "
    "with Python 3.11+ to record it, or restore the link alone: mkdir -p /HOME/.local/lib/dotfiles && ln -sfn "
    "<absolute path of a Python 3.11+> /HOME/.local/lib/dotfiles/python3")
PRE_MOVE_GUARD = (
    "[ -f '/HOME/.local/lib/mux/lane_authority.py' ] || exit 0; p=$(cat); "
    'case "${DOTFILES_LANE:+L}:$p" in '
    "L:*push*|L:*send-pack*|L:*merge*|L:*forge*task*|L:*kubectl*|L:*helm*|L:*\\\\u0026*) "
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || "
    """{ [ -n "${DOTFILES_LANE:-}" ] || exit 0; printf '%s\\n' '@MISSING@' >&2; exit 2; }; """
    """printf '%s' "$p" | '/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_authority.py' @HARNESS@;; """
    """*\\&*) printf '%s\\n' "$p" | grep -qE '(^|[^&><|;])&([^&>]|$)' || exit 0; """
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || "
    """{ [ -n "${DOTFILES_LANE:-}" ] || exit 0; printf '%s\\n' '@MISSING@' >&2; exit 2; }; """
    """printf '%s' "$p" | '/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_authority.py' @HARNESS@;; """
    "esac")
PRE_MOVE_ENGRAM = (
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || "
    "{ printf '%s\\n' '@MISSING@' >&2; exit 2; }; "
    "'/HOME/.local/lib/dotfiles/python3' '/HOME/.local/share/agent-memory/agent-memory-hook' @HARNESS@")
PRE_MOVE_SESSION = (
    """[ -n "${DOTFILES_LANE:-}" ] && [ -f '/HOME/.local/lib/mux/lane_session.py' ] && """
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || exit 0; "
    "'/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_session.py' codex >/dev/null 2>&1; exit 0")


def pre_move(template: str, home: Path, harness: str = "") -> str:
    """A PRE_MOVE_* command for `home` (and `harness`)."""
    return (template.replace("@MISSING@", PRE_MOVE_MISSING).replace("@HARNESS@", harness)
            .replace("/HOME", str(home)))


# The commands a sync after the interpreter moved but before the lane's rename (main before PR #160) wrote: the
# PRE_MOVE_* commands on HOOK_PYTHON with its missing-interpreter line, their lane marker still DOTFILES_LANE alone;
# and the root notifier's commands, which never named an interpreter. Frozen literals too, never derived from
# harness_config.
PRE_RENAME_MISSING = (
    "Loomatic: no Python 3.11+ recorded at /HOME/.local/lib/loomatic/python3 (the interpreter of the managed hooks): "
    "rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic checkout with "
    "Python 3.11+ to record it, or restore the link alone: mkdir -p /HOME/.local/lib/loomatic && ln -sfn "
    "<absolute path of a Python 3.11+> /HOME/.local/lib/loomatic/python3")
PRE_RENAME_NOTIFY = (
    """[ -z "${DOTFILES_LANE:-}" ] && [ -f '/HOME/.local/lib/mux/mux_notify.py' ] && """
    "grep -qE '^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true' "
    """"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml" 2>/dev/null || exit 0; """
    "python3 '/HOME/.local/lib/mux/mux_notify.py' hook @HARNESS@ >/dev/null 2>&1; exit 0")


def pre_rename(template: str, home: Path, harness: str = "") -> str:
    """A PRE_MOVE_* (or PRE_RENAME_NOTIFY) command as a sync before the lane's rename wrote it for `home`."""
    return (template.replace("@MISSING@", PRE_RENAME_MISSING).replace("@HARNESS@", harness)
            .replace("/HOME/.local/lib/dotfiles/python3", "/HOME/.local/lib/loomatic/python3")
            .replace("/HOME", str(home)))


# The guard and notifier commands a sync after the lane's rename but before the lane guard failed closed wrote (main
# before the fail-closed change): the pre-rename commands with the combined lane marker. Frozen literals too.
def pre_fail_closed(template: str, home: Path, harness: str = "") -> str:
    """A PRE_MOVE_GUARD or PRE_RENAME_NOTIFY command as a sync before the lane guard failed closed wrote it."""
    return (pre_rename(template, home, harness)
            .replace('p=$(cat); case "${DOTFILES_LANE:+L}:$p" in',
                     'p=$(cat); lane=${LOOMATIC_LANE:-${DOTFILES_LANE:-}}; case "${lane:+L}:$p" in')
            .replace('"${DOTFILES_LANE:-}"', '"${LOOMATIC_LANE:-${DOTFILES_LANE:-}}"'))


def pre_move_groups(home: Path) -> dict[str, dict]:
    """The managed matcher groups of a pre-move sync, literal in shape too, by name (claude_* in
    ~/.claude/settings.json, codex_* in ~/.codex/hooks.json; the event is in the name's comment)."""
    def group(command: str, timeout: int, matcher: str | None = None, **extra: str) -> dict:
        hooks = [{"type": "command", "command": command, "timeout": timeout, **extra}]
        return {"matcher": matcher, "hooks": hooks} if matcher else {"hooks": hooks}
    return {
        "claude_guard": group(pre_move(PRE_MOVE_GUARD, home, "claude"), 15, "^Bash$"),  # PreToolUse
        "claude_engram_start": group(pre_move(PRE_MOVE_ENGRAM, home, "claude"), 30,  # SessionStart
                                     "^(startup|resume|clear|compact)$"),
        "claude_engram_compact": group(pre_move(PRE_MOVE_ENGRAM, home, "claude"), 30),  # PostCompact
        "codex_guard": group(pre_move(PRE_MOVE_GUARD, home, "codex"), 15, "^Bash$", onFailure="block"),  # PreToolUse
        "codex_engram": group(pre_move(PRE_MOVE_ENGRAM, home, "codex"), 30),  # SessionStart
        "codex_session": group(pre_move(PRE_MOVE_SESSION, home), 10),  # SessionStart
    }


class UpgradeTests(Base):
    def test_engram_sync_replaces_the_bare_python3_hook_with_exactly_one(self) -> None:
        settings = self.home / ".claude/settings.json"
        codex = self.home / ".codex/hooks.json"
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        old = {name: {"hooks": [{"type": "command", "command": engram_config.former_hook_command(self.home, name),
                                 "timeout": 30}]} for name in ("claude", "codex")}
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {"SessionStart": [local, old["claude"]], "PostCompact": [old["claude"]]}}))
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"SessionStart": [old["codex"]]}}))
        for write in engram_config.plan(ROOT, self.home):
            write.path.parent.mkdir(parents=True, exist_ok=True)
            write.path.write_bytes(write.content)
            write.path.chmod(write.mode)
        claude_hooks = json.loads(settings.read_text())["hooks"]
        commands = [hook["command"] for groups in claude_hooks.values() for group in groups for hook in group["hooks"]]
        self.assertEqual(commands, ["local-hook", engram_config.hook_command(self.home, "claude"),
                                    engram_config.hook_command(self.home, "claude")])
        codex_hooks = json.loads(codex.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in codex_hooks["SessionStart"] for hook in group["hooks"]],
                         [engram_config.hook_command(self.home, "codex")])
        self.assertEqual(engram_config.plan(ROOT, self.home), [], "a second sync changes nothing")

    def test_a_home_synced_before_the_link_moved_ends_with_one_managed_group_per_event(self) -> None:
        # ~/.claude/settings.json and ~/.codex/hooks.json as a sync before the move left them (every managed
        # command on the former link, with the former missing-interpreter line), beside local groups.
        import contextlib
        import io
        import tomllib
        import claude_config
        from bootstrap import BootstrapApp
        from harness_config import lane_guard_hooks, lane_session_hooks, legacy_hooks, notify_hooks
        from harness_config import foreground_advice_hooks
        home = self.home
        old = pre_move_groups(home)
        # What sync matches them by is still exactly what the pre-move sync wrote (the last, oldest form of each;
        # Engram's hooks test no lane marker, so the rename left them alone: that one form only).
        self.assertEqual(legacy_hooks(home, lane_guard_hooks(home, "claude"))["PreToolUse"][-1], old["claude_guard"])
        self.assertEqual(legacy_hooks(home, lane_guard_hooks(home, "codex"))["PreToolUse"][-1], old["codex_guard"])
        self.assertEqual(legacy_hooks(home, engram_config.managed_hooks(home, "claude")),
                         {"SessionStart": [old["claude_engram_start"]], "PostCompact": [old["claude_engram_compact"]]})
        self.assertEqual(legacy_hooks(home, engram_config.managed_hooks(home, "codex")),
                         {"SessionStart": [old["codex_engram"]]})
        self.assertEqual(legacy_hooks(home, lane_session_hooks(home))["SessionStart"][-1], old["codex_session"])
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_guard"]],
            "SessionStart": [old["claude_engram_start"], local], "PostCompact": [old["claude_engram_compact"]]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {
            "PreToolUse": [old["codex_guard"], local],
            "SessionStart": [old["codex_session"], old["codex_engram"]]}}))
        self.assertIn(str(home / FORMER_HOOK_PYTHON), settings.read_text())
        self.assertIn(str(home / FORMER_HOOK_PYTHON), codex.read_text())

        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"],
                         {"PreToolUse": "in an earlier sync's form"})
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration", "engram-memory"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)
        self.assertTrue((home / HOOK_PYTHON).is_symlink())
        self.assertFalse(os.path.lexists(home / FORMER_HOOK_PYTHON))

        def commands(path: Path) -> dict[str, list[str]]:
            hooks = json.loads(path.read_text())["hooks"]
            return {event: [hook["command"] for group in groups for hook in group["hooks"]]
                    for event, groups in hooks.items()}
        guard = lane_guard_hooks(home, "claude")["PreToolUse"]["hooks"][0]["command"]
        engram = engram_config.hook_command(home, "claude")
        self.assertEqual(commands(settings), {
            "PreToolUse": ["local-hook", guard, notify_hooks(home)["PreToolUse"]["hooks"][0]["command"],
                           foreground_advice_hooks(home)["PreToolUse"]["hooks"][0]["command"]],
            "Notification": [notify_hooks(home)["Notification"]["hooks"][0]["command"]],
            "SessionStart": ["local-hook", engram], "PostCompact": [engram]})
        self.assertEqual(commands(codex), {
            "PreToolUse": ["local-hook", lane_guard_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"],
                           foreground_advice_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"]],
            "SessionStart": [lane_session_hooks(home)["SessionStart"]["hooks"][0]["command"],
                             engram_config.hook_command(home, "codex")]})
        for path in (settings, codex):
            self.assertNotIn(str(home / FORMER_HOOK_PYTHON), path.read_text(), path)
            self.assertIn(str(home / HOOK_PYTHON), path.read_text(), path)
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {})

    def test_drift_names_a_leftover_former_group_and_never_a_hand_mixed_one(self) -> None:
        # Drift names only what sync drops (drop_hook: a group running the former command alone), here beside the
        # current group; a group mixing it with a local hook is kept by sync, so drift never names it.
        from unittest import mock
        import claude_config
        from harness_config import lane_guard_hooks
        home = self.home
        current = lane_guard_hooks(home, "claude")["PreToolUse"]
        legacy = pre_move_groups(home)["claude_guard"]
        mixed = {"matcher": "^Bash$", "hooks": [*legacy["hooks"], {"type": "command", "command": "local-hook"}]}
        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)

        def synced(groups: list[dict]) -> tuple[dict[str, str], list[dict]]:
            """settings_drift's hooks for PreToolUse `groups`, and the PreToolUse groups sync would write."""
            settings.write_text(json.dumps({"hooks": {"PreToolUse": groups}}))
            with mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""}):
                [write] = [write for write in claude_config.plan(ROOT, home) if write.path == settings]
            return claude_config.settings_drift(home, spec)["hooks"], json.loads(write.content)["hooks"]["PreToolUse"]

        drift, kept = synced([current, legacy])
        self.assertEqual(drift, {"PreToolUse": "in an earlier sync's form"})
        self.assertNotIn(legacy, kept, "sync drops it")
        self.assertEqual(kept[0], current)
        drift, kept = synced([current, mixed])
        self.assertEqual(drift, {}, "a hand-mixed group is not legacy drift")
        self.assertIn(mixed, kept, "sync keeps it")
        self.assertEqual(kept[:2], [current, mixed])


    def test_a_home_synced_before_the_lane_rename_ends_with_one_managed_group_per_event(self) -> None:
        """Review of PR #160 (codex 2, gemini S2; PR-A2 folded in): the guard, lane session and root notifier groups
        a sync before the rename wrote (lane marker DOTFILES_LANE alone, PRE_RENAME_*) are replaced by the current
        ones, never doubled, beside local groups; Engram's are untouched; a second sync changes
        nothing, and drift names a leftover. Mutations caught: drop_legacy_hooks matching only the pre-move form
        (earlier_forms without former_lane_command), and claude_config not dropping the notify groups."""
        import contextlib
        import io
        import tomllib
        import claude_config
        from bootstrap import BootstrapApp
        from harness_config import lane_guard_hooks, lane_session_hooks, legacy_hooks, notify_hooks
        from harness_config import foreground_advice_hooks
        home = self.home

        def group(command: str, timeout: int, matcher: str | None = None, **extra: str) -> dict:
            hooks = [{"type": "command", "command": command, "timeout": timeout, **extra}]
            return {"matcher": matcher, "hooks": hooks} if matcher else {"hooks": hooks}
        old = {"claude_guard": group(pre_rename(PRE_MOVE_GUARD, home, "claude"), 15, "^Bash$"),
               "codex_guard": group(pre_rename(PRE_MOVE_GUARD, home, "codex"), 15, "^Bash$", onFailure="block"),
               "codex_session": group(pre_rename(PRE_MOVE_SESSION, home), 10),
               "claude_ask": group(pre_rename(PRE_RENAME_NOTIFY, home, "claude"), 10, "^AskUserQuestion$"),
               "claude_permission": group(pre_rename(PRE_RENAME_NOTIFY, home, "claude"), 10, "permission_prompt")}
        # What sync matches them by is exactly what that sync wrote (the earlier form after the rename's and the one
        # before the guard failed closed, for the guard and the notifier; after the rename's for the lane session).
        self.assertEqual(legacy_hooks(home, lane_guard_hooks(home, "claude"))["PreToolUse"][2], old["claude_guard"])
        self.assertEqual(legacy_hooks(home, lane_guard_hooks(home, "codex"))["PreToolUse"][2], old["codex_guard"])
        self.assertEqual(legacy_hooks(home, lane_session_hooks(home))["SessionStart"][1], old["codex_session"])
        self.assertEqual([forms[2] for forms in legacy_hooks(home, notify_hooks(home)).values()],
                         [old["claude_ask"], old["claude_permission"]])
        engram = engram_config.hook_command(home, "claude")
        engram_group = {"matcher": "^(startup|resume|clear|compact)$",
                        "hooks": [{"type": "command", "command": engram, "timeout": 30}]}
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_guard"], old["claude_ask"]],
            "Notification": [old["claude_permission"]], "SessionStart": [engram_group, local]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"PreToolUse": [old["codex_guard"], local],
                                               "SessionStart": [old["codex_session"]]}}))
        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {"PreToolUse": "in an earlier sync's form"})
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration", "engram-memory"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)

        def commands(path: Path) -> dict[str, list[str]]:
            hooks = json.loads(path.read_text())["hooks"]
            return {event: [hook["command"] for group in groups for hook in group["hooks"]]
                    for event, groups in hooks.items()}
        notify = notify_hooks(home)
        self.assertEqual(commands(settings), {
            "PreToolUse": ["local-hook", lane_guard_hooks(home, "claude")["PreToolUse"]["hooks"][0]["command"],
                           notify["PreToolUse"]["hooks"][0]["command"], foreground_advice_hooks(home)["PreToolUse"]["hooks"][0]["command"]],
            "Notification": [notify["Notification"]["hooks"][0]["command"]],
            "SessionStart": [engram, "local-hook"], "PostCompact": [engram_config.hook_command(home, "claude")]})
        self.assertEqual(commands(codex), {
            "PreToolUse": ["local-hook", lane_guard_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"],
                           foreground_advice_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"]],
            "SessionStart": [lane_session_hooks(home)["SessionStart"]["hooks"][0]["command"],
                             engram_config.hook_command(home, "codex")]})
        for path in (settings, codex):
            self.assertNotIn('"${DOTFILES_LANE:-}"', path.read_text(), path)
            self.assertNotIn("${DOTFILES_LANE:+L}", path.read_text(), path)
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {})

    def test_a_home_synced_before_the_guard_failed_closed_ends_with_one_managed_group_per_event(self) -> None:
        """The guard and notifier groups a sync before the lane guard failed closed wrote (a missing guard exits 0,
        the notifier on a bare python3: pre_fail_closed) are the newest earlier form, replaced by sync, never
        doubled, beside local groups; a second sync changes nothing and drift is clean after it."""
        import contextlib
        import io
        import tomllib
        import claude_config
        from bootstrap import BootstrapApp
        from harness_config import lane_guard_hooks, legacy_hooks, notify_hooks
        from harness_config import foreground_advice_hooks
        home = self.home

        def group(command: str, timeout: int, matcher: str, **extra: str) -> dict:
            return {"matcher": matcher, "hooks": [{"type": "command", "command": command, "timeout": timeout, **extra}]}
        old = {"claude_guard": group(pre_fail_closed(PRE_MOVE_GUARD, home, "claude"), 15, "^Bash$"),
               "codex_guard": group(pre_fail_closed(PRE_MOVE_GUARD, home, "codex"), 15, "^Bash$", onFailure="block"),
               "claude_ask": group(pre_fail_closed(PRE_RENAME_NOTIFY, home, "claude"), 10, "^AskUserQuestion$"),
               "claude_permission": group(pre_fail_closed(PRE_RENAME_NOTIFY, home, "claude"), 10,
                                          "permission_prompt")}
        self.assertIn(f"[ -f '{home}/.local/lib/mux/lane_authority.py' ] || exit 0;", old["claude_guard"]["hooks"][0]["command"])
        self.assertEqual(legacy_hooks(home, lane_guard_hooks(home, "claude"))["PreToolUse"][1], old["claude_guard"])
        self.assertEqual(legacy_hooks(home, lane_guard_hooks(home, "codex"))["PreToolUse"][1], old["codex_guard"])
        self.assertEqual([forms[1] for forms in legacy_hooks(home, notify_hooks(home)).values()],
                         [old["claude_ask"], old["claude_permission"]])
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_guard"], old["claude_ask"]],
            "Notification": [old["claude_permission"]]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"PreToolUse": [old["codex_guard"], local]}}))
        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {"PreToolUse": "in an earlier sync's form"})
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)
        notify = notify_hooks(home)
        claude_hooks = json.loads(settings.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in claude_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook", lane_guard_hooks(home, "claude")["PreToolUse"]["hooks"][0]["command"],
                          notify["PreToolUse"]["hooks"][0]["command"], foreground_advice_hooks(home)["PreToolUse"]["hooks"][0]["command"]])
        self.assertEqual([hook["command"] for group in claude_hooks["Notification"] for hook in group["hooks"]],
                         [notify["Notification"]["hooks"][0]["command"]])
        codex_hooks = json.loads(codex.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in codex_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook", lane_guard_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"],
                          foreground_advice_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"]])
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {})


    # SHA-256 of each hook command a sync during the lane's rename wrote (main d94198f, either lane name), for a home
    # at /HOME: frozen literals, never derived, so harness_config.dual_lane_command cannot drift from what every
    # machine synced before this change has installed.
    DURING_RENAME = {
        ("guard", "claude"): "2939d36576fc64382aa81b81ff214a1dbf49f3e1b9767a762d490b244b4256a6",
        ("guard", "codex"): "8f99dedadf0677869c932a0826dbec5fb35534f7922b9d3f5b9fd017df515190",
        ("guard", "agy"): "5476c40859a8c312abc974464e85d41bd068efb55134d97e2d61255b5a4a0f3f",
        ("notify", "claude"): "0f278e210b3b16a45e6c62626b6509efe7badcf68c8357affeec021aa3dcec18",
        ("notify", "codex"): "281b92401338ae25ee2453b0877b2651112effeefa2297f7daf69eeb9b4b4b0d",
        ("notify", "agy"): "a4ba6e2e2d56962c7d01b7d37f932052b241faf7fe9d0d9699816e3e131188f7",
        ("session", "codex"): "c0b72c696315f96d5d9f4b33cd0fc461600cc09c1a73ea209398019db2ef4c92",
        ("session", "agy"): "d31652e545ecc6fd6399893f47c5c5e3d9dd12ac79c83adb5391a7f68af562b1",
    }

    def test_a_home_synced_during_the_lane_rename_ends_with_one_managed_group_per_event(self) -> None:
        """The guard, lane session and root notifier groups a sync during the rename wrote (either lane name: the
        form every machine has before this change) are the newest earlier form, replaced by the current ones
        (LOOMATIC_LANE alone), never doubled, beside local groups; a second sync changes nothing and drift is clean
        after it. Mutations caught: earlier_forms without dual_lane_command (each such group would stay beside the
        new one, every hook then running twice), and a dual form that is not byte for byte what that sync wrote."""
        import contextlib
        import hashlib
        import io
        import tomllib
        import claude_config
        import harness_config
        from bootstrap import BootstrapApp
        from harness_config import foreground_advice_hooks
        from harness_config import (dual_lane_command, lane_guard_command, lane_guard_hooks, lane_session_command,
                                    lane_session_hooks, legacy_hooks, notify_command, notify_hooks)
        makers = {"guard": lane_guard_command, "notify": notify_command, "session": lane_session_command}
        for (kind, harness), digest in self.DURING_RENAME.items():
            with self.subTest(kind=kind, harness=harness):
                written = dual_lane_command(makers[kind](Path("/HOME"), harness))
                self.assertEqual(hashlib.sha256(written.encode()).hexdigest(), digest)
                self.assertIn(harness_config.DUAL_LANE_SET, written)
                self.assertNotIn("DOTFILES_LANE", makers[kind](Path("/HOME"), harness))
        home = self.home
        old = {"claude_guard": legacy_hooks(home, lane_guard_hooks(home, "claude"))["PreToolUse"][0],
               "codex_guard": legacy_hooks(home, lane_guard_hooks(home, "codex"))["PreToolUse"][0],
               "codex_session": legacy_hooks(home, lane_session_hooks(home))["SessionStart"][0],
               **{f"claude_{event}": forms[0] for event, forms in legacy_hooks(home, notify_hooks(home)).items()}}
        for group in old.values():
            self.assertIn(harness_config.DUAL_LANE_SET, group["hooks"][0]["command"])
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_guard"], old["claude_PreToolUse"]],
            "Notification": [old["claude_Notification"]]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"PreToolUse": [old["codex_guard"], local],
                                               "SessionStart": [old["codex_session"]]}}))
        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        baseline = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
        spec = json.loads(json.dumps(claude_config.managed_projection(
            baseline, claude_config.retired_settings(ROOT / claude_config.RETIRED_SETTINGS))))
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {"PreToolUse": "in an earlier sync's form"})
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)
        notify = notify_hooks(home)
        claude_hooks = json.loads(settings.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in claude_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook", lane_guard_hooks(home, "claude")["PreToolUse"]["hooks"][0]["command"],
                          notify["PreToolUse"]["hooks"][0]["command"], foreground_advice_hooks(home)["PreToolUse"]["hooks"][0]["command"]])
        self.assertEqual([hook["command"] for group in claude_hooks["Notification"] for hook in group["hooks"]],
                         [notify["Notification"]["hooks"][0]["command"]])
        codex_hooks = json.loads(codex.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in codex_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook", lane_guard_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"],
                          foreground_advice_hooks(home, "codex")["PreToolUse"]["hooks"][0]["command"]])
        self.assertEqual([hook["command"] for group in codex_hooks["SessionStart"] for hook in group["hooks"]],
                         [lane_session_hooks(home)["SessionStart"]["hooks"][0]["command"]])
        for path in (settings, codex):
            self.assertNotIn("DOTFILES_LANE", path.read_text(), path)
        self.assertEqual(claude_config.settings_drift(home, spec)["hooks"], {})

# A recorded interpreter that logs its tag before running the real one: which link a reader took.
TAGGED = "#!/bin/sh\necho {tag} >> '{log}'\nexec '{real}' \"$@\"\n"


class RecordedLinkTests(Base):
    """Every reader runs on HOOK_PYTHON, never on the link earlier syncs kept at FORMER_HOOK_PYTHON: the launchers,
    the lane shims and the Herdr plugin commands (which alone fall back to python3 on PATH)."""

    def setUp(self) -> None:
        super().setUp()
        self.log = self.base / "used.log"
        self.plugin_root = self.base / "plugin"
        for name in ("laneguard", "autoname"):
            self.write(self.plugin_root / f"{name}.py", "import sys\nprint('ran', sys.version_info[:2] >= (3, 11))\n")

    def link(self, *relatives: str) -> None:
        """Only `relatives` linked, each to a wrapper logging its own tag (the link's directory name)."""
        for relative in (HOOK_PYTHON, FORMER_HOOK_PYTHON):
            (self.home / relative).unlink(missing_ok=True)
        for relative in relatives:
            tag = Path(relative).parent.name
            wrapper = self.write(self.base / f"{tag}-python", TAGGED.format(tag=tag, log=self.log, real=sys.executable))
            self.record(wrapper, relative)

    def used(self) -> list[str]:
        """The tags logged since the last call, in order."""
        tags = self.log.read_text().split() if self.log.exists() else []
        self.log.unlink(missing_ok=True)
        return tags

    def run_readers(self) -> dict[str, list[str]]:
        """Each reader once, through the fake 3.9 python3 first on PATH: the tags it ran on."""
        seen: dict[str, list[str]] = {}
        for launcher in LAUNCHERS:
            result = subprocess.run(["python3", str(ROOT / launcher), "--help"], capture_output=True, text=True,
                                    env=self.old_env(), timeout=60, cwd=self.base)
            self.assertEqual(result.returncode, 0, (launcher, result.stderr))
            seen[launcher] = self.used()
        for launcher in ("engram/bin/agent-memory", "pi/bin/pi-memory"):
            # The CLI is not installed in this home: the interpreter it ran on still says which link it took.
            result = subprocess.run([str(ROOT / launcher), "status"], capture_output=True, text=True,
                                    env=self.old_env(), timeout=30)
            self.assertNotIn("no Python 3.11+ recorded", result.stderr)
            seen[launcher] = self.used()
        shims = ROOT / "mux/lib/mux_lane/shims"
        env = self.old_env(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_SHIMS=str(shims))
        env["PATH"] = f"{shims}{os.pathsep}{env['PATH']}"
        shim = subprocess.run([str(shims / "gh"), "pr", "merge", "1"], capture_output=True, text=True, env=env,
                              timeout=30, cwd=self.base)
        self.assertNotIn("no Python 3.11+", shim.stderr)
        seen["lane-shim"] = self.used()
        for name, command in self.plugin_events():
            ran = subprocess.run(command, capture_output=True, text=True, timeout=30,
                                 env={**self.old_env(), "HERDR_PLUGIN_ROOT": str(self.plugin_root)})
            # The plugin's own output (it ran on a 3.11+), apart from the tag of the interpreter it ran on.
            self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "ran True"), (name, ran.stderr))
            seen[name] = self.used()
        return seen

    @staticmethod
    def plugin_events() -> list[tuple[str, list[str]]]:
        """(plugin:<id>:<event>, command) of every event of both Herdr plugin manifests."""
        import tomllib
        events = []
        for plugin in ("laneguard", "autoname"):
            manifest = tomllib.loads((ROOT / f"herdr/plugins/{plugin}/herdr-plugin.toml").read_text())
            events += [(f"plugin:{plugin}:{event['on']}", event["command"]) for event in manifest["events"]]
        return events

    def expected(self, tag: str) -> dict[str, list[str]]:
        """Every reader, each plugin event included, ran exactly once on the wrapper tagged `tag`."""
        readers = [*LAUNCHERS, "engram/bin/agent-memory", "pi/bin/pi-memory", "lane-shim"]
        return {name: [tag] for name in [*readers, *(name for name, _ in self.plugin_events())]}

    def test_the_recorded_link_serves_every_reader_whatever_the_former_one_is(self) -> None:
        self.link(HOOK_PYTHON, FORMER_HOOK_PYTHON)
        self.assertEqual(self.run_readers(), self.expected("loomatic"))

    def test_the_former_link_alone_serves_no_reader(self) -> None:
        """Mutation caught: a reader falling back to the former link again."""
        self.link(FORMER_HOOK_PYTHON)
        for launcher in LAUNCHERS:
            result = subprocess.run(["python3", str(ROOT / launcher), "--help"], capture_output=True, text=True,
                                    env=self.old_env(), timeout=60, cwd=self.base)
            self.assertEqual(result.returncode, 1, (launcher, result.stderr))
            self.assertIn(f"none is recorded at {self.home / HOOK_PYTHON}", result.stderr)
        for launcher in ("engram/bin/agent-memory", "pi/bin/pi-memory"):
            result = subprocess.run([str(ROOT / launcher), "status"], capture_output=True, text=True,
                                    env=self.old_env(), timeout=30)
            self.assertEqual(result.returncode, 2, result.stderr)
        shims = ROOT / "mux/lib/mux_lane/shims"
        env = self.old_env(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_SHIMS=str(shims))
        env["PATH"] = f"{shims}{os.pathsep}{env['PATH']}"
        shim = subprocess.run([str(shims / "gh"), "pr", "merge", "1"], capture_output=True, text=True, env=env,
                              timeout=30, cwd=self.base)
        self.assertEqual(shim.returncode, 2, shim.stderr)
        for name, command in self.plugin_events():  # python3 on PATH (the fake 3.9), never the former link
            ran = subprocess.run(command, capture_output=True, text=True, timeout=30,
                                 env={**self.old_env(), "HERDR_PLUGIN_ROOT": str(self.plugin_root)})
            self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "ran False"), (name, ran.stderr))
        self.assertEqual(self.used(), [])

    def test_plugins_fall_back_to_python3_on_path_without_the_link(self) -> None:
        # Shell fallback class only: the plugin script then checks its own interpreter (here the fake 3.9).
        events = self.plugin_events()
        self.assertEqual(len(events), 4)  # laneguard's three events and autoname's one
        for name, command in events:
            ran = subprocess.run(command, capture_output=True, text=True, timeout=30,
                                 env={**self.old_env(), "HERDR_PLUGIN_ROOT": str(self.plugin_root)})
            self.assertEqual((ran.returncode, ran.stdout.strip(), self.used()), (0, "ran False", []),
                             (name, ran.stderr))


class CheckoutBytecodeTests(Base):
    """An install writes no bytecode into the checkout, and a cache an ordinary run left there never fails
    the tests' bytecode guards. Both run on a temporary copy of the checkout's files (tracked or not ignored),
    never on the checkout itself."""

    # One quick test of each suite whose guard watches a checkout directory, with the directory it watches.
    GUARDED = (("colab-llm/lib", "scripts/test_colab_llm.py", "ColabTests.test_opt_in_only"),
               ("vast-llm/lib", "scripts/test_vast_llm.py",
                "VastLlmTests.test_repository_profiles_are_valid_and_consistent"),
               ("mux/lib/mux_rex", "scripts/test_mux_rex_layout.py", "MuxRexLayoutTest.test_no_bytecode_in_repository"),
               ("mux/lib", "scripts/test_mux_rex_service.py", "RexServiceTest.test_launcher_runs_the_rex_backend"))

    def setUp(self) -> None:
        super().setUp()
        self.checkout = self.base / "checkout"
        listed = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                                capture_output=True, check=True).stdout
        for name in filter(None, listed.decode().split("\0")):
            source = ROOT / name
            if not os.path.lexists(source):  # deleted in the working tree
                continue
            target = self.checkout / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source, target, follow_symlinks=False)
        # As a user runs it: bytecode writes on, unlike the checks' own environment.
        self.env = {key: value for key, value in clean_env(HOME=str(self.home), LOOMATIC_REX_AGENT_SETUP="0",
                                                           SKIP_PACKAGE_INSTALL="1").items()
                    if key != "PYTHONDONTWRITEBYTECODE"}

    def caches(self) -> list[str]:
        return sorted(str(path.relative_to(self.checkout)) for path in self.checkout.rglob("__pycache__"))

    def test_an_install_writes_no_bytecode_into_the_checkout(self) -> None:
        self.assertEqual(self.caches(), [])
        done = subprocess.run([sys.executable, str(self.checkout / "scripts/bootstrap.py"), "install", "--yes",
                               "--skip-dependency-install", "--home", str(self.home)],
                              cwd=self.checkout, capture_output=True, text=True, env=self.env, timeout=300)
        self.assertEqual(done.returncode, 0, done.stdout[-2000:] + done.stderr[-2000:])
        self.assertTrue((self.home / HOOK_PYTHON).is_symlink(), "the install ran")
        self.assertEqual(self.caches(), [], "the install wrote bytecode into the checkout")

    def test_a_cache_left_before_a_guarded_test_does_not_fail_it(self) -> None:
        planted = []
        for directory, _, _ in self.GUARDED:
            cache = self.checkout / directory / "__pycache__/left.cpython-3.pyc"
            cache.parent.mkdir(exist_ok=True)
            cache.write_bytes(b"left by an earlier run")
            planted.append(str(cache.parent.relative_to(self.checkout)))
        for _, script, test in self.GUARDED:
            with self.subTest(test=test):
                done = subprocess.run([sys.executable, str(self.checkout / script), test], cwd=self.checkout,
                                      capture_output=True, text=True, env=self.env, timeout=300)
                self.assertEqual(done.returncode, 0, done.stdout[-2000:] + done.stderr[-2000:])
                self.assertIn("Ran 1 test", done.stderr)
        self.assertEqual(self.caches(), sorted(planted), "nothing else wrote bytecode")


if __name__ == "__main__":
    unittest.main()

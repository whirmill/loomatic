#!/usr/bin/env python3
"""Interpreter hygiene of the managed hooks and launchers (moved from installer/tests by #228: it checks the
checkout's real launchers, Herdr plugins and shell launchers; the record and upgrade mechanics stayed there, in
installer/tests/test_python_hygiene.py, on a fixture repository).

Every managed hook command and extension runs on the interpreter the bootstrap records
(~/.local/lib/loomatic/python3, harness_config.HOOK_PYTHON; never the link earlier syncs kept at the former path,
FORMER_HOOK_PYTHON) and fails closed with one line naming the fix when it is
unusable; a Python launcher started on an interpreter older than 3.11 (a fake python3 reporting
3.9 first on PATH stands for macOS's /usr/bin/python3) runs again on the recorded one, or stops with one
line. Hermetic: temporary homes only. The launchers run here are fixture launchers (fixture_launchers: the
version check the checked components' launchers share, then a body of their own); the checkout's launchers, Herdr
plugins and shell launchers are found through the manifest and the installer's tables, never by repository path.
"""
from __future__ import annotations

import ast
import json
import os
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[2]

import engram_config  # noqa: E402
import pi_config  # noqa: E402
import skill_selection  # noqa: E402
from harness_config import (  # noqa: E402
    HOOK_PYTHON, hook_python_missing,
)

# The link's path before the project was renamed from dotfiles, frozen: never edit. No reader and no install uses it
# (since stage 8c, #171, no install removes it either: docs/cleanup.md).
FORMER_HOOK_PYTHON = ".local/lib/dotfiles/python3"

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
# The components whose Python launchers and Herdr plugins carry the version check (docs/mux.md), by manifest name.
CHECKED_COMPONENTS = ("mux", "herdr")
LOCAL_BIN = "~/.local/bin/"
PLUGIN_MANIFEST = "herdr-plugin.toml"
# The fixture launchers (fixture_launchers): two plain ones, and one that execs FIXTURE_SERVICE beside it, as
# mux-service execs herdr-service on the Herdr backend.
FIXTURE_LANE = "fixture-lane"
FIXTURE_SERVICE = "fixture-service"
FIXTURE_CHAIN = "fixture-mux-service"
LAUNCHERS = (FIXTURE_LANE, FIXTURE_SERVICE)


def manifest_components() -> dict[str, dict]:
    return tomllib.loads((ROOT / skill_selection.MANIFEST).read_text())["components"]


def checked_launchers() -> dict[str, Path]:
    """Installed name -> repository source of every launcher CHECKED_COMPONENTS install into ~/.local/bin; a go sync
    root's command (a Go package built into a binary, the Go port's) is no Python launcher."""
    components = manifest_components()
    return {root["target"][len(LOCAL_BIN):]: ROOT / root["source"]
            for name in CHECKED_COMPONENTS for root in components[name].get("sync_roots", [])
            if root["target"].startswith(LOCAL_BIN) and root.get("type") != "go"}


def plugin_dirs() -> list[Path]:
    """The repository directories of the Herdr plugins CHECKED_COMPONENTS install (each with its PLUGIN_MANIFEST)."""
    components = manifest_components()
    return sorted(ROOT / root["source"] for name in CHECKED_COMPONENTS
                  for root in components[name].get("sync_roots", [])
                  if (ROOT / root["source"] / PLUGIN_MANIFEST).is_file())


def shell_launchers(home: Path) -> dict[str, Path]:
    """Installed name -> repository source of each shell launcher the installer puts into ~/.local/bin (Engram's
    and Pi's tables) that runs Python: a line that is no comment names python."""
    roots = [(ROOT / source, home / target) for source, target, _ in engram_config.FILES]
    roots += [(source, target) for source, target, _ in pi_config.source_roots(ROOT, home, ())]
    found = {}
    for source, target in roots:
        if target.parent != home / ".local/bin":
            continue
        lines = source.read_text().splitlines()
        if "python" not in lines[0] and any("python" in line for line in lines[1:] if not line.lstrip().startswith("#")):
            found[target.name] = source
    return found


def version_check() -> str:
    """The checked launchers' version check as a launcher starts it (from __future__, import sys, the check): the
    lines of the first one's source from its first statement after the docstring to the check's end."""
    text = sorted(checked_launchers().values())[0].read_text()
    body = [node for node in ast.parse(text).body
            if not (isinstance(node, ast.Expr) and isinstance(node.value, ast.Constant))]
    return "".join(text.splitlines(keepends=True)[body[0].lineno - 1:body[2].end_lineno])


def fixture_launchers(directory: Path) -> dict[str, Path]:
    """LAUNCHERS and FIXTURE_CHAIN in `directory`: each `#!/usr/bin/env python3`, version_check(), then its body
    (under __main__, as the launchers': `--help` prints its usage line; FIXTURE_CHAIN execs FIXTURE_SERVICE)."""
    plain = ("import argparse\nimport os\n\nif __name__ == \"__main__\":\n"
             "    argparse.ArgumentParser(prog=os.path.basename(__file__)).parse_args()\n")
    chain = ("import os\n\nif __name__ == \"__main__\":\n"
             f"    target = os.path.join(os.path.dirname(os.path.abspath(__file__)), {FIXTURE_SERVICE!r})\n"
             "    os.execv(target, [target, *sys.argv[1:]])\n")
    check, made = version_check(), {}
    for name, body in ((FIXTURE_LANE, plain), (FIXTURE_SERVICE, plain), (FIXTURE_CHAIN, chain)):
        path = directory / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(f'#!/usr/bin/env python3\n"""Fixture launcher {name}."""\n{check}\n{body}')
        path.chmod(0o755)
        made[name] = path
    return made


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
        self.launchers = fixture_launchers(self.base / "launchers")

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
        return subprocess.run(["python3", str(self.launchers[launcher]), "--help"], capture_output=True, text=True,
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
            self.assertTrue(lines[0].startswith(f"{launcher}: needs Python 3.11+, not 3.9.6 ("), lines[0])
            self.assertIn(f"none is recorded at {self.home / HOOK_PYTHON}: rerun the Loomatic bootstrap", lines[0])

    def test_an_old_python_runs_the_launcher_again_on_the_recorded_one(self) -> None:
        self.record()
        for launcher in LAUNCHERS:
            result = self.run_launcher(launcher)
            self.assertEqual(result.returncode, 0, (launcher, result.stderr))
            # Each launcher names itself.
            self.assertIn(f"usage: {launcher}", result.stdout)
            self.assertEqual(result.stderr, "", launcher)
        self.assertFalse((self.home / ".config/mux/config.toml").exists())

    def test_a_recorded_python_that_is_old_too_stops_instead_of_looping(self) -> None:
        self.record(self.bin / "python3")  # the recorded file is the old python itself
        result = subprocess.run([str(self.home / HOOK_PYTHON), str(self.launchers[LAUNCHERS[0]]), "--help"],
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
        # A launcher that execs another (mux-service -> herdr-service on the Herdr backend, which
        # test_mux_launchers.py covers) runs again on the recorded python, then execs the other, whose
        # `#!/usr/bin/env python3` line starts the old python once more (same pid): it must run again too.
        self.record()
        result = self.run_launcher(FIXTURE_CHAIN)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"usage: {FIXTURE_SERVICE}", result.stdout)
        # The marker never outlives the re-run: a 3.11+ launcher clears it for whatever it starts.
        probe = self.write(self.base / "env-probe", "#!/bin/sh\nprintf '%s' \"${LOOMATIC_PYTHON_REEXEC-unset}\"\n")
        shown = subprocess.run([sys.executable, "-c", (
            "import os, runpy, sys\nos.environ['LOOMATIC_PYTHON_REEXEC'] = '1'\n"
            "runpy.run_path(sys.argv[1], run_name='not-main')\nos.execv(sys.argv[2], [sys.argv[2]])"),
            str(self.launchers[FIXTURE_LANE]), str(probe)],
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
            for name, launcher in shell_launchers(self.home).items():
                refused = subprocess.run([str(launcher), "status"], capture_output=True, text=True,
                                         env=self.old_env(), timeout=30)
                self.assertEqual(refused.returncode, 2, (make, launcher, refused.stderr))
                self.assertTrue(refused.stderr.startswith(f"{name}: no Python 3.11+ recorded at "), refused.stderr)
            if make == "directory":
                link.rmdir()
            else:
                link.unlink()

    def test_every_python_launcher_and_plugin_checks_first_and_parses_on_39(self) -> None:
        import ast
        # Every launcher the checked components install into ~/.local/bin, and every Herdr plugin's script.
        launchers = checked_launchers()
        components = manifest_components()
        # Every target in ~/.local/bin but a Go command (a go sync root's: via-egress since #308).
        go_targets = {root["target"] for name in CHECKED_COMPONENTS for root in components[name].get("sync_roots", [])
                      if root.get("type") == "go"}
        self.assertEqual(sorted(launchers), sorted(target[len(LOCAL_BIN):] for name in CHECKED_COMPONENTS
                                                   for target in components[name]["targets"]
                                                   if target.startswith(LOCAL_BIN) and target not in go_targets))
        plugins = {directory: sorted(directory.glob("*.py")) for directory in plugin_dirs()}
        self.assertTrue(plugins, "no Herdr plugin found in the checked components")
        for directory, scripts in plugins.items():
            self.assertTrue(scripts, f"no plugin script in {directory}")
        sources = [*sorted(launchers.values()), *(script for scripts in plugins.values() for script in scripts)]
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
        self.assertEqual(len(checks), 1, "the version check differs between launchers or plugins")

    def test_the_installer_entry_point_names_the_fix_on_an_old_python(self) -> None:
        # installer/sync.py (#174), the installer's one entry point (the scripts/ forwarding stubs retired in 8a),
        # checks first, in syntax Python 3.9 reads, and stops with one line.
        sync = ROOT / "installer/sync.py"
        self.assertTrue(sync.is_file(), sync)
        ast.parse(sync.read_text(), feature_version=(3, 9))
        result = subprocess.run(["python3", str(sync), "--help"], capture_output=True, text=True,
                                env=self.old_env(), timeout=60)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout, "")
        self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
        self.assertIn("sync: needs Python 3.11+ (tomllib), not 3.9.6", result.stderr)
        self.assertIn("brew install python", result.stderr)

    def test_plugins_and_shell_launchers_name_the_recorded_python(self) -> None:
        directories = plugin_dirs()
        self.assertTrue(directories, "no Herdr plugin found in the checked components")
        for directory in directories:
            manifest = tomllib.loads((directory / PLUGIN_MANIFEST).read_text())
            for event in manifest["events"]:
                command = event["command"][2]
                self.assertIn(f'"$HOME/{HOOK_PYTHON}"', command)
                self.assertNotIn(FORMER_HOOK_PYTHON, command)
                self.assertIn("|| py=python3;", command)
        launchers = shell_launchers(self.home)
        self.assertTrue(launchers, "no shell launcher that runs Python")
        for name, launcher in launchers.items():
            missing = subprocess.run([str(launcher), "status"], capture_output=True, text=True,
                                     env=self.old_env(), timeout=30)
            self.assertEqual(missing.returncode, 2, missing.stderr)
            self.assertEqual(missing.stderr.strip(), f"{name}: no Python 3.11+ recorded at {self.home / HOOK_PYTHON}: "
                                                     "rerun the Loomatic bootstrap with Python 3.11+")


class HookTests(Base):
    """Engram's hook commands, through sh as the harnesses run them."""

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
        # a non-blocking error). The link must be an executable file.
        link = self.home / HOOK_PYTHON
        link.mkdir(parents=True)
        missing = hook_python_missing(self.home)
        engram = subprocess.run(["sh", "-c", engram_config.hook_command(self.home, "claude")], capture_output=True,
                                text=True, env=self.old_env(), timeout=30)
        self.assertEqual((engram.returncode, engram.stderr.strip()), (2, missing))

    def test_the_fail_closed_line_names_one_command_that_restores_the_link(self) -> None:
        hook = self.home / engram_config.HOOK_TARGET
        self.write(hook, "#!/usr/bin/env python3\nimport sys\nprint('hook ran on', sys.argv[1])\n")
        missing = hook_python_missing(self.home)
        self.assertIn("python3 installer/sync.py install --yes --skip-dependency-install", missing)
        restore = missing.split("restore the link alone: ", 1)[1]
        restore = restore.replace("<absolute path of a Python 3.11+>", sys.executable)
        done = subprocess.run(["sh", "-c", restore], capture_output=True, text=True, env=self.old_env(), timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        ran = subprocess.run(["sh", "-c", engram_config.hook_command(self.home, "claude")], capture_output=True,
                             text=True, env=self.old_env(), timeout=30)
        self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "hook ran on claude"), ran.stderr)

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
        result = subprocess.run([sys.executable, str(ROOT / "tools/mux/tests/check_lane_types.py")], capture_output=True,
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
                result = subprocess.run([sys.executable, str(ROOT / "tools/mux/tests/check_lane_types.py")],
                                        capture_output=True, text=True,
                                        env=clean_env(PATH=str(empty), **{ci_var: "true"}), timeout=60)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertEqual(result.stdout, "")
                lines = result.stderr.splitlines()
                self.assertEqual(len(lines), 1, result.stderr)
                self.assertTrue(lines[0].startswith("[check_lane_types] FAILED: basedpyright is not on PATH"),
                                lines[0])


# A recorded interpreter that logs its tag before running the real one: which link a reader took.
TAGGED = "#!/bin/sh\necho {tag} >> '{log}'\nexec '{real}' \"$@\"\n"


class RecordedLinkTests(Base):
    """Every reader runs on HOOK_PYTHON, never on the link earlier syncs kept at FORMER_HOOK_PYTHON: the launchers,
    and the Herdr plugin commands (which alone fall back to python3 on PATH). (The lane shims, a reader too, retired
    with the lane authority guard, #167.)"""

    def setUp(self) -> None:
        super().setUp()
        self.log = self.base / "used.log"
        self.plugin_root = self.base / "plugin"
        # A stand-in for each plugin's script, under its name: the event commands run it from HERDR_PLUGIN_ROOT.
        for script in (script for directory in plugin_dirs() for script in directory.glob("*.py")):
            self.write(self.plugin_root / script.name, "import sys\nprint('ran', sys.version_info[:2] >= (3, 11))\n")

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
            result = subprocess.run(["python3", str(self.launchers[launcher]), "--help"], capture_output=True,
                                    text=True, env=self.old_env(), timeout=60, cwd=self.base)
            self.assertEqual(result.returncode, 0, (launcher, result.stderr))
            seen[launcher] = self.used()
        for name, launcher in shell_launchers(self.home).items():
            # The CLI is not installed in this home: the interpreter it ran on still says which link it took.
            result = subprocess.run([str(launcher), "status"], capture_output=True, text=True,
                                    env=self.old_env(), timeout=30)
            self.assertNotIn("no Python 3.11+ recorded", result.stderr)
            seen[name] = self.used()
        for name, command in self.plugin_events():
            ran = subprocess.run(command, capture_output=True, text=True, timeout=30,
                                 env={**self.old_env(), "HERDR_PLUGIN_ROOT": str(self.plugin_root)})
            # The plugin's own output (it ran on a 3.11+), apart from the tag of the interpreter it ran on.
            self.assertEqual((ran.returncode, ran.stdout.strip()), (0, "ran True"), (name, ran.stderr))
            seen[name] = self.used()
        return seen

    @staticmethod
    def plugin_events() -> list[tuple[str, list[str]]]:
        """(plugin:<id>:<event>, command) of every event of the Herdr plugin manifests."""
        events = []
        for directory in plugin_dirs():
            manifest = tomllib.loads((directory / PLUGIN_MANIFEST).read_text())
            events += [(f"plugin:{directory.name}:{event['on']}", event["command"]) for event in manifest["events"]]
        return events

    def expected(self, tag: str) -> dict[str, list[str]]:
        """Every reader, each plugin event included, ran exactly once on the wrapper tagged `tag`."""
        readers = [*LAUNCHERS, *shell_launchers(self.home)]
        return {name: [tag] for name in [*readers, *(name for name, _ in self.plugin_events())]}

    def test_the_recorded_link_serves_every_reader_whatever_the_former_one_is(self) -> None:
        self.link(HOOK_PYTHON, FORMER_HOOK_PYTHON)
        self.assertEqual(self.run_readers(), self.expected("loomatic"))

    def test_the_former_link_alone_serves_no_reader(self) -> None:
        """Mutation caught: a reader falling back to the former link again."""
        self.link(FORMER_HOOK_PYTHON)
        for launcher in LAUNCHERS:
            result = subprocess.run(["python3", str(self.launchers[launcher]), "--help"], capture_output=True,
                                    text=True, env=self.old_env(), timeout=60, cwd=self.base)
            self.assertEqual(result.returncode, 1, (launcher, result.stderr))
            self.assertIn(f"none is recorded at {self.home / HOOK_PYTHON}", result.stderr)
        launchers = shell_launchers(self.home)
        self.assertTrue(launchers, "no shell launcher that runs Python")
        for launcher in launchers.values():
            result = subprocess.run([str(launcher), "status"], capture_output=True, text=True,
                                    env=self.old_env(), timeout=30)
            self.assertEqual(result.returncode, 2, result.stderr)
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
    GUARDED = (("tools/gpu/providers/colab/lib", "tools/gpu/tests/test_colab_llm.py", "ColabTests.test_opt_in_only"),
               ("tools/gpu/providers/vast/lib", "tools/gpu/tests/test_vast_llm.py",
                "VastLlmTests.test_repository_profiles_are_valid_and_consistent"),
               ("tools/mux/lib/mux_rex", "tools/mux/tests/tools/test_mux_launchers.py",
                "MuxLaunchersTest.test_mux_service_on_rex_runs_the_rex_backend_and_writes_no_bytecode"),
               ("tools/mux/lib", "tools/mux/tests/tools/test_mux_launchers.py",
                "MuxLaunchersTest.test_mux_service_on_rex_runs_the_rex_backend_and_writes_no_bytecode"))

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
        self.env = {key: value for key, value in clean_env(HOME=str(self.home), LOOMATIC_REX_AGENT_SETUP="0").items()
                    if key != "PYTHONDONTWRITEBYTECODE"}

    def caches(self) -> list[str]:
        return sorted(str(path.relative_to(self.checkout)) for path in self.checkout.rglob("__pycache__"))

    def pythonpath(self, script: str) -> str:
        """The module path pytest gives script: the `pythonpath` of the nearest pyproject.toml with a pytest table,
        relative to it (a moved member's tests import their modules and the bootstrap through it, #174)."""
        folder = (self.checkout / script).parent
        while True:
            config = folder / "pyproject.toml"
            if config.is_file():
                table = tomllib.loads(config.read_text()).get("tool", {}).get("pytest", {}).get("ini_options")
                if table is not None:
                    return os.pathsep.join(str(folder / entry) for entry in table.get("pythonpath", []))
            if folder == self.checkout:
                return ""
            folder = folder.parent

    def test_an_install_writes_no_bytecode_into_the_checkout(self) -> None:
        self.assertEqual(self.caches(), [])
        done = subprocess.run([sys.executable, str(self.checkout / "installer/sync.py"), "install", "--yes",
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
                                      capture_output=True, text=True, timeout=300,
                                      env={**self.env, "PYTHONPATH": self.pythonpath(script)})
                self.assertEqual(done.returncode, 0, done.stdout[-2000:] + done.stderr[-2000:])
                self.assertIn("Ran 1 test", done.stderr)
        self.assertEqual(self.caches(), sorted(planted), "nothing else wrote bytecode")


if __name__ == "__main__":
    unittest.main()

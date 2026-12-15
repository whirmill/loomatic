"""installer/sync.py, the installer's entry point since the installer moved into installer/ (#174, stage 7e), and the
one-release forwarding stubs it replaces (scripts/bootstrap.py and scripts/render_contracts.py, removed in stage 8a).

sync.py runs on the standard library alone (no uv, no workspace environment: it finds its lib/ from its own path), with
the engine's commands (install, preview, ...) and render-contracts. The cutover: forge-task finish runs the post-merge
command of the policy as it was before the merge, on the merged tree, so both the former command (scripts/bootstrap.py)
and the new one (installer/sync.py) must sync this tree from a noninteractive `zsh -f -c` whose PATH python3 is 3.9.
Hermetic: temporary homes; the commands run from this checkout.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SYNC = ROOT / "installer/sync.py"
STUB = ROOT / "scripts/bootstrap.py"
RENDER_STUB = ROOT / "scripts/render_contracts.py"
# The post-merge command of the forge policy before the move: a finish still runs it once, on the merged tree.
FORMER_POST_MERGE = ('py="$HOME/.local/lib/loomatic/python3"; [ -x "$py" ] || py=python3; '
                     '"$py" scripts/bootstrap.py install --yes --changed-since installed')
RECORDED = ".local/lib/loomatic/python3"
INSTALL_RECORD = ".local/state/loomatic/installed.json"
# A python3 that runs the script it is given as Python 3.9 would see itself, on the real interpreter: macOS's
# /usr/bin/python3 (the same fake as test_python_hygiene.py's).
FAKE_OLD = """#!/bin/sh
exec '{real}' -c 'import runpy, sys
sys.version_info = (3, 9, 6, "final", 0)
sys.version = "3.9.6 (fake) [Clang]"
sys.argv = sys.argv[2:] if sys.argv[1:2] == ["-B"] else sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")' "$@"
"""


def tool_path(directory: Path, *tools: str, python3: str | None = None) -> str:
    """A PATH of one directory holding links to `tools` (found on this PATH) and, when given, `python3`: no uv."""
    directory.mkdir(parents=True, exist_ok=True)
    for tool in tools:
        found = shutil.which(tool)
        if found is None:
            raise AssertionError(f"{tool} is not on PATH: these tests need it")
        (directory / tool).symlink_to(found)
    if python3 is not None:
        (directory / "python3").write_text(python3)
        (directory / "python3").chmod(0o755)
    return str(directory)


def run(command: list[str], home: Path, path: str, cwd: Path = ROOT) -> subprocess.CompletedProcess[str]:
    env = {"HOME": str(home), "PATH": path, "LANG": "C.UTF-8", "PYTHONDONTWRITEBYTECODE": "1"}
    return subprocess.run(command, cwd=cwd, env=env, capture_output=True, text=True, timeout=300)


class SyncEntryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="sync-entry-")
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        # git for the install record's commit; no uv, so nothing outside the standard library can be reached.
        self.path = tool_path(self.base / "bin", "git", "sh", "env")
        self.assertIsNone(shutil.which("uv", path=self.path))

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def sync(self, *args: str) -> subprocess.CompletedProcess[str]:
        # -I -S: no site-packages (the workspace's editable loomatic-installer), no PYTHONPATH, no script directory.
        return run([sys.executable, "-I", "-S", str(SYNC), *args], self.home, self.path)

    def test_sync_installs_on_the_standard_library_alone_without_uv(self) -> None:
        result = self.sync("install", "--yes", "--skip-dependency-install", "--components", "git",
                           "--home", str(self.home))
        self.assertEqual(result.returncode, 0, result.stdout[-3000:] + result.stderr[-3000:])
        self.assertTrue((self.home / ".gitconfig").is_file())
        self.assertTrue((self.home / ".local/bin/git-ff-default").is_file())
        record = json.loads((self.home / INSTALL_RECORD).read_text())
        self.assertEqual(record["components"], ["git"])
        self.assertEqual(record["repo"], str(ROOT))

    def test_sync_previews_and_renders_the_contracts(self) -> None:
        preview = self.sync("preview", "--components", "git", "--format", "json")
        self.assertEqual(preview.returncode, 0, preview.stderr)
        self.assertIn("git", json.dumps(json.loads(preview.stdout)))
        self.assertFalse((self.home / INSTALL_RECORD).exists(), "a preview wrote an install record")
        checked = self.sync("render-contracts")
        self.assertEqual(checked.returncode, 0, checked.stderr)
        printed = self.sync("render-contracts", "--print", "claude")
        self.assertEqual(printed.returncode, 0, printed.stderr)
        self.assertEqual(printed.stdout, (ROOT / "dotfiles/claude/.claude/CLAUDE.md").read_text())

    def test_sync_verify_runs_the_runtime_probes_on_the_standard_library_alone(self) -> None:
        # No harness on this PATH: every probe of installer/checks is reported skipped, never passing, and verify
        # passes (stage 7f; it replaced check_all.py --changed --runtime-only).
        verify = self.sync("verify")
        self.assertEqual(verify.returncode, 0, verify.stdout + verify.stderr)
        self.assertEqual(verify.stdout.splitlines()[-1],
                         "[verify] passed (runtime checks passed: none; skipped (not passing): pi, claude, worktrunk, "
                         "herdr, antigravity, rex)")
        # --changed selects by the changes since REF: an unknown ref is refused with its own exit.
        unknown = self.sync("verify", "--changed", "no-such-ref-for-verify")
        self.assertEqual(unknown.returncode, 2, unknown.stdout + unknown.stderr)
        self.assertIn("cannot list the changes since no-such-ref-for-verify", unknown.stderr)

    def test_the_former_entry_points_forward_to_sync(self) -> None:
        for stub, args, expected in (
                (STUB, ("preview", "--components", "git", "--format", "json"),
                 ("preview", "--components", "git", "--format", "json")),
                (RENDER_STUB, ("--print", "codex"), ("render-contracts", "--print", "codex"))):
            with self.subTest(stub=stub.name):
                former = run([sys.executable, "-I", "-S", str(stub), *args], self.home, self.path)
                self.assertEqual(former.returncode, 0, former.stderr)
                self.assertEqual(former.stdout, self.sync(*expected).stdout)

    def test_the_former_entry_points_import_as_the_engine_modules(self) -> None:
        # pytest's prepend import mode puts a test's directory (scripts/) first on sys.path: a suite there that imports
        # bootstrap or render_contracts gets the engine's module of that name, never the stub.
        code = ("import sys; sys.path.insert(0, sys.argv[1]); import bootstrap, render_contracts; "
                "print(bootstrap.__file__); print(render_contracts.__file__); "
                "print(sys.modules['bootstrap'] is bootstrap, hasattr(bootstrap, 'BootstrapApp'), "
                "callable(render_contracts.render))")
        shown = run([sys.executable, "-I", "-S", "-B", "-c", code, str(ROOT / "scripts")], self.home, self.path)
        self.assertEqual(shown.returncode, 0, shown.stderr)
        engine = ROOT / "installer/lib/loomatic_installer"
        self.assertEqual(shown.stdout.splitlines(), [str(engine / "bootstrap.py"), str(engine / "render_contracts.py"),
                                                     "True True True"])

    def test_the_runtime_probes_reach_the_engine_on_a_bare_interpreter(self) -> None:
        # The probes left scripts/ for installer/checks (#174); run by hand on any python3 (-I -S: no workspace
        # environment, no PYTHONPATH; their own directory first, as for a script) they still import the engine's
        # modules they use. Loaded under another name, their checks do not run.
        guarded = [path for path in sorted((ROOT / "installer/checks").glob("check_*.py"))
                   if 'if __name__ == "__main__":' in path.read_text()]
        self.assertGreaterEqual(len(guarded), 6, guarded)
        code = "import os, runpy, sys; sys.path.insert(0, os.path.dirname(sys.argv[1])); runpy.run_path(sys.argv[1], run_name='probe')"
        for probe in guarded:
            with self.subTest(probe=probe.name):
                loaded = run([sys.executable, "-I", "-S", "-B", "-c", code, str(probe)], self.home, self.path)
                self.assertEqual(loaded.returncode, 0, loaded.stderr[-2000:])

    def test_the_pi_sdk_probes_import_files_that_exist(self) -> None:
        # The Node probes left scripts/ for installer/checks (#174): each relative import (the Pi test kit's
        # pi_sdk.mjs and lane_markers.mjs) still names a file, and each repository root they derive is the checkout.
        probes = sorted((ROOT / "installer/checks").glob("check_*.mjs"))
        self.assertGreaterEqual(len(probes), 7, probes)
        for probe in probes:
            with self.subTest(probe=probe.name):
                text = probe.read_text()
                imports = re.findall(r"""from\s+['"](\.{1,2}/[^'"]+)['"]""", text)
                self.assertTrue(imports, "no relative import")
                for relative in imports:
                    self.assertTrue((probe.parent / relative).resolve().is_file(), relative)
                for relative in re.findall(r"""new URL\(\s*['"](\.{1,2}/[^'"]*)['"]\s*,\s*import\.meta\.url""", text):
                    self.assertEqual((probe.parent / relative).resolve(), ROOT, relative)
                for relative in re.findall(r"""fileURLToPath\(import\.meta\.url\)\),\s*['"](\.\.[^'"]*)['"]\)""", text):
                    self.assertEqual((probe.parent / relative).resolve(), ROOT, relative)

    def test_both_post_merge_commands_sync_this_tree_from_zsh_with_an_old_python3(self) -> None:
        command = tomllib.loads((ROOT / ".agents/forge.toml").read_text())["post_merge"]["command"]
        # Only the entry point's path changed: the recorded-Python prefix and the installed-scope sync stay.
        self.assertEqual(command, FORMER_POST_MERGE.replace("scripts/bootstrap.py", "installer/sync.py"))
        head = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "--verify", "--quiet", "HEAD"],
                              capture_output=True, text=True).stdout.strip()
        if not head:
            self.skipTest("not a Git checkout: --changed-since installed needs a commit")
        path = tool_path(self.base / "old-bin", "git", "zsh", "sh", "env",
                         python3=FAKE_OLD.format(real=os.path.realpath(sys.executable)))
        probe = self.base / "probe.py"
        probe.write_text("import sys\nprint(tuple(sys.version_info[:2]))\n")
        self.assertEqual(run(["python3", str(probe)], self.home, path).stdout.strip(), "(3, 9)")
        recorded = self.home / RECORDED
        recorded.parent.mkdir(parents=True)
        record = self.home / INSTALL_RECORD
        record.parent.mkdir(parents=True)
        for name, shell_command, program in (("former", FORMER_POST_MERGE, "bootstrap"), ("new", command, "sync")):
            with self.subTest(command=name):
                # The machine's last install recorded this commit and its 3.11+ Python: nothing changed since.
                recorded.unlink(missing_ok=True)
                recorded.symlink_to(sys.executable)
                record.write_text(json.dumps({"format": 1, "commit": head, "components": [], "dependencies": []}))
                done = run(["zsh", "-f", "-c", shell_command], self.home, path)
                self.assertEqual(done.returncode, 0, done.stdout[-3000:] + done.stderr[-3000:])
                self.assertIn(f"Components changed since installed ({head[:12]}): none", done.stdout)
                self.assertIn("Bootstrap completed.", done.stdout)
                self.assertEqual(json.loads(record.read_text())["repo"], str(ROOT))
                # Without a recorded Python the PATH python3 (3.9) runs it: one line naming the fix, nothing else.
                recorded.unlink()
                refused = run(["zsh", "-f", "-c", shell_command], self.home, path)
                self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
                self.assertEqual(refused.stdout, "")
                self.assertEqual(len(refused.stderr.splitlines()), 1, refused.stderr)
                self.assertIn(f"{program}: needs Python 3.11+ (tomllib), not 3.9.6", refused.stderr)


if __name__ == "__main__":
    unittest.main()

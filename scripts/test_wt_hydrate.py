#!/usr/bin/env python3
"""wt-hydrate: .worktreeinclude copy without secrets or venvs, locked installs only, one heavy slot, not lane start."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from gate_python import system_path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "worktrunk/bin/wt-hydrate"

# Logs its argv; `config show` prints FAKE_WT_USER; `step copy-ignored` plans FAKE_WT_ENTRIES minus the
# --config-set excludes (by name, or anchored /path/), as Worktrunk does at the entry level.
FAKE_WT = r'''import fnmatch, json, os, sys
argv = sys.argv[1:]
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write(json.dumps({"tool": "wt", "argv": argv, "slot": os.environ.get("HERDR_HEAVY_SLOT")}) + "\n")
if argv[:2] == ["config", "show"]:
    print(json.dumps({"user": {"config": json.loads(os.environ.get("FAKE_WT_USER", "{}"))}, "project": {}}))
    sys.exit(0)
excludes = []
if "--config-set" in argv:
    raw = argv[argv.index("--config-set") + 1]
    excludes = json.loads(raw.split("=", 1)[1])
plan = json.loads(os.environ.get("FAKE_WT_ENTRIES", "[]"))
def excluded(entry):
    for pattern in excludes:
        if pattern.startswith("/"):
            if pattern.strip("/") == entry["path"]:
                return True
        elif fnmatch.fnmatchcase(entry["path"].rsplit("/", 1)[-1], pattern.rstrip("/")):
            if not pattern.endswith("/") or entry["kind"] == "dir":
                return True
    return False
kept = [entry for entry in plan if not excluded(entry)]
dry = "--dry-run" in argv
print(json.dumps({"outcome": "planned" if dry else "copied", "dry_run": dry, "from": os.environ["FAKE_WT_FROM"],
                  "to": os.getcwd(), "entries": kept, "files": len(kept), "written": len(kept)}))
'''
FAKE_HEAVY = '''#!/bin/sh
printf '{"tool": "herdr-heavy", "argv": "%s"}\\n' "$*" >> "$FAKE_LOG"
[ "$1" = "--" ] && shift
HERDR_HEAVY_SLOT=fake exec "$@"
'''
FAKE_TOOL = '''#!/bin/sh
tool=$(basename "$0")
if read -r line; then stdin=open; else stdin=closed; fi
printf '{"tool": "%s", "argv": "%s", "slot": "%s", "cwd": "%s", "stdin": "%s"}\\n' \\
  "$tool" "$*" "${HERDR_HEAVY_SLOT:-}" "$(pwd -P)" "$stdin" >> "$FAKE_LOG"
eval "exit \\${FAKE_EXIT_$tool:-0}"
'''


class WtHydrateTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="wt hydrate ")).resolve()
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        self.log = self.tmp / "calls.jsonl"
        self.source = self.tmp / "primary"
        self.source.mkdir()
        self.tree = self.tmp / "lane tree"
        self.tree.mkdir()
        env = {"PATH": system_path(), "HOME": str(self.home), "GIT_CONFIG_NOSYSTEM": "1"}
        subprocess.run(["git", "init", "-q", str(self.tree)], env=env, check=True)
        self.tools("wt", "herdr-heavy", "pnpm", "npm", "yarn", "uv")
        # Only the fakes, git and basename: a real package manager on this machine must never run.
        self.system = self.tmp / "system"
        self.system.mkdir()
        for name in ("git", "basename"):
            found = shutil.which(name)
            assert found, name
            (self.system / name).symlink_to(found)

    def tools(self, *names: str) -> None:
        for name in names:
            path = self.bin / name
            fakes = {"wt": f"#!{sys.executable}\n{FAKE_WT}", "herdr-heavy": FAKE_HEAVY}
            path.write_text(fakes.get(name, FAKE_TOOL))
            path.chmod(0o755)

    def run_hydrate(self, *args: str, entries: list[dict[str, str]] | None = None, user: dict | None = None,
                    slot: bool = False, **extra: str) -> subprocess.CompletedProcess[str]:
        env = {"PATH": f"{self.bin}:{self.system}", "HOME": str(self.home), "GIT_CONFIG_NOSYSTEM": "1",
               "FAKE_LOG": str(self.log), "FAKE_WT_FROM": str(self.source),
               "FAKE_WT_ENTRIES": json.dumps(entries or []), "FAKE_WT_USER": json.dumps(user or {}), **extra}
        if slot:
            env["HERDR_HEAVY_SLOT"] = "held"
        return subprocess.run([sys.executable, str(SCRIPT), *args], cwd=self.tree, env=env, text=True,
                              capture_output=True, check=False)

    def calls(self, tool: str | None = None) -> list[dict]:
        if not self.log.exists():
            return []
        rows = [json.loads(line) for line in self.log.read_text().splitlines()]
        return [row for row in rows if tool is None or row["tool"] == tool]

    def copies(self) -> list[list[str]]:
        return [row["argv"] for row in self.calls("wt") if "copy-ignored" in row["argv"]]

    def excludes(self, argv: list[str]) -> list[str]:
        return json.loads(argv[argv.index("--config-set") + 1].split("=", 1)[1])

    def write(self, relative: str, text: str = "x\n", root: Path | None = None) -> None:
        path = (root or self.tree) / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    # Heavy-slot limiter

    def test_runs_itself_under_herdr_heavy(self) -> None:
        self.write("uv.lock")
        done = self.run_hydrate("--no-copy")
        self.assertEqual(done.returncode, 0, done.stderr)
        heavy = self.calls("herdr-heavy")
        self.assertEqual(len(heavy), 1)
        self.assertTrue(heavy[0]["argv"].startswith(f"-- {sys.executable} {SCRIPT}"), heavy)
        self.assertEqual([(row["argv"], row["slot"]) for row in self.calls("uv")], [("sync --locked", "fake")])

    def test_inside_a_slot_it_does_not_take_another(self) -> None:
        self.write("uv.lock")
        done = self.run_hydrate("--no-copy", slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.calls("herdr-heavy"), [])
        self.assertEqual(self.calls("uv")[0]["slot"], "held")

    def test_refuses_without_the_limiter(self) -> None:
        (self.bin / "herdr-heavy").unlink()
        self.write("uv.lock")
        done = self.run_hydrate(entries=[{"path": "node_modules", "kind": "dir"}])
        self.assertEqual(done.returncode, 69)
        self.assertIn("herdr-heavy not found", done.stderr)
        self.assertEqual(self.calls(), [])

    def test_runs_itself_under_lane_heavy_without_herdr_heavy(self) -> None:
        # carbon-a #7: wt-hydrate works on Rex/mux machines that have lane-heavy without herdr-heavy.
        (self.bin / "herdr-heavy").unlink()
        lane_heavy = self.bin / "lane-heavy"
        lane_heavy.write_text(FAKE_HEAVY.replace('"herdr-heavy"', '"lane-heavy"'))
        lane_heavy.chmod(0o755)
        self.write("uv.lock")
        done = self.run_hydrate("--no-copy")
        self.assertEqual(done.returncode, 0, done.stderr)
        heavy = self.calls("lane-heavy")
        self.assertEqual(len(heavy), 1, heavy)
        self.assertTrue(heavy[0]["argv"].startswith(f"-- {sys.executable} {SCRIPT}"), heavy)
        self.assertEqual([(row["argv"], row["slot"]) for row in self.calls("uv")], [("sync --locked", "fake")])

    def test_prefers_lane_heavy_over_herdr_heavy_when_both_exist(self) -> None:
        # carbon-a #7: when both lane-heavy and herdr-heavy are on PATH, wt-hydrate prefers lane-heavy.
        lane_heavy = self.bin / "lane-heavy"
        lane_heavy.write_text(FAKE_HEAVY.replace('"herdr-heavy"', '"lane-heavy"'))
        lane_heavy.chmod(0o755)
        self.write("uv.lock")
        done = self.run_hydrate("--no-copy")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(len(self.calls("lane-heavy")), 1, self.calls())
        self.assertEqual(self.calls("herdr-heavy"), [], self.calls())

    def test_dry_run_takes_no_slot_and_changes_nothing(self) -> None:
        self.write("pnpm-lock.yaml")
        (self.source / "node_modules").mkdir()
        done = self.run_hydrate("--dry-run", entries=[{"path": "node_modules", "kind": "dir"}])
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.calls("herdr-heavy"), [])
        self.assertEqual(self.calls("pnpm"), [])
        self.assertTrue(all("--dry-run" in argv for argv in self.copies()))
        self.assertIn("would copy from", done.stdout)
        self.assertIn("would run pnpm install --frozen-lockfile", done.stdout)

    # Copy

    def test_copy_requires_include_keeps_user_excludes_and_adds_the_deny_list(self) -> None:
        (self.source / "node_modules").mkdir()
        self.write("node_modules/pkg/index.js", root=self.source)
        entries = [{"path": "node_modules", "kind": "dir"}, {"path": ".env", "kind": "file"},
                   {"path": "build", "kind": "dir"}, {"path": "deploy.pem", "kind": "file"}]
        user = {"step": {"copy-ignored": {"exclude": ["build/"]}}}
        done = self.run_hydrate("--from", "main", entries=entries, user=user, slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        copies = self.copies()
        self.assertEqual(len(copies), 2)  # one dry-run plan, one copy
        for argv in copies:
            self.assertIn("--require-include", argv)
            self.assertNotIn("--force", argv)
            self.assertNotIn("--yes", argv)
            self.assertNotIn("-y", argv)
            self.assertEqual(argv[argv.index("--from") + 1], "main")
            patterns = self.excludes(argv)
            self.assertEqual(patterns[0], "build/")
            for pattern in (".env", "*.pem", ".venv/", "venv/"):
                self.assertIn(pattern, patterns)
        self.assertNotIn("--dry-run", copies[-1])
        self.assertIn("copied from", done.stdout)
        self.assertIn("node_modules", done.stdout)

    def test_directory_holding_a_secret_or_venv_is_left_out_whole(self) -> None:
        self.write("tools/bin/run", root=self.source)
        self.write("tools/conf/.env", root=self.source)
        self.write("pyenv/pyvenv.cfg", root=self.source)
        self.write("cache/data", root=self.source)
        self.write("config/master.key", root=self.source)
        # Installed packages ship test certificates: node_modules is not walked.
        self.write("node_modules/pkg/test/cert.pem", root=self.source)
        entries = [{"path": name, "kind": "dir"} for name in ("tools", "pyenv", "cache", "config", "node_modules")]
        done = self.run_hydrate(entries=entries, slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        final = self.copies()[-1]
        self.assertNotIn("--dry-run", final)
        for anchored in ("/tools/", "/pyenv/", "/config/"):
            self.assertIn(anchored, self.excludes(final))
        self.assertNotIn("/cache/", self.excludes(final))
        self.assertNotIn("/node_modules/", self.excludes(final))
        self.assertIn("not copying tools: tools/conf/.env matches .env", done.stdout)
        self.assertIn("not copying pyenv: pyenv is a virtual environment", done.stdout)
        self.assertIn("copied from", done.stdout)
        self.assertRegex(done.stdout, r"copied from .*: cache, node_modules \(")

    def test_nothing_selected_copies_nothing(self) -> None:
        done = self.run_hydrate("--no-install", slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(len(self.copies()), 1)
        self.assertIn("--dry-run", self.copies()[0])
        self.assertIn("nothing to copy", done.stdout)

    # Install

    def assert_install(self, files: dict[str, str], tool: str, argv: str) -> None:
        for relative, text in files.items():
            self.write(relative, text)
        done = self.run_hydrate("--no-copy", slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        rows = self.calls(tool)
        self.assertEqual([row["argv"] for row in rows], [argv])
        self.assertEqual(rows[0]["cwd"], str(self.tree))
        self.assertEqual(rows[0]["stdin"], "closed")

    def test_pnpm_frozen(self) -> None:
        self.assert_install({"package.json": "{}", "pnpm-lock.yaml": ""}, "pnpm", "install --frozen-lockfile")

    def test_npm_ci(self) -> None:
        self.assert_install({"package.json": "{}", "package-lock.json": "{}"}, "npm", "ci")

    def test_npm_ci_from_shrinkwrap(self) -> None:
        self.assert_install({"npm-shrinkwrap.json": "{}"}, "npm", "ci")

    def test_yarn_classic_frozen(self) -> None:
        self.assert_install({"package.json": '{"packageManager": "yarn@1.22.22"}', "yarn.lock": ""}, "yarn",
                            "install --frozen-lockfile")

    def test_yarn_berry_immutable(self) -> None:
        self.assert_install({"package.json": '{"packageManager": "yarn@4.5.0"}', "yarn.lock": ""}, "yarn",
                            "install --immutable")

    def test_yarn_berry_from_yarnrc(self) -> None:
        self.assert_install({".yarnrc.yml": "", "yarn.lock": ""}, "yarn", "install --immutable")

    def test_uv_locked(self) -> None:
        self.assert_install({"pyproject.toml": "", "uv.lock": ""}, "uv", "sync --locked")

    def test_javascript_and_uv_both_install(self) -> None:
        for relative in ("pnpm-lock.yaml", "uv.lock"):
            self.write(relative)
        done = self.run_hydrate("--no-copy", slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual([row["tool"] for row in self.calls()], ["pnpm", "uv"])

    def test_no_lockfile_means_no_install(self) -> None:
        self.write("package.json", "{}")
        self.write("pyproject.toml")
        done = self.run_hydrate("--no-copy", slot=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.calls(), [])
        self.assertIn("package.json has no lockfile", done.stdout)
        self.assertIn("pyproject.toml has no uv.lock", done.stdout)

    def test_ambiguous_lockfiles_are_refused_before_any_step(self) -> None:
        self.write("pnpm-lock.yaml")
        self.write("package-lock.json")
        done = self.run_hydrate(entries=[{"path": "node_modules", "kind": "dir"}], slot=True)
        self.assertEqual(done.returncode, 1)
        self.assertIn("several JavaScript lockfiles", done.stderr)
        self.assertEqual(self.calls(), [])

    def test_missing_package_manager_is_refused(self) -> None:
        (self.bin / "uv").unlink()
        self.write("pnpm-lock.yaml")
        self.write("uv.lock")
        done = self.run_hydrate("--no-copy", slot=True)
        self.assertEqual(done.returncode, 1)
        self.assertIn("not on PATH: uv", done.stderr)
        self.assertEqual(self.calls(), [])

    def test_failed_install_fails_the_run(self) -> None:
        self.write("pnpm-lock.yaml")
        self.write("uv.lock")
        done = self.run_hydrate("--no-copy", slot=True, FAKE_EXIT_pnpm="3")
        self.assertEqual(done.returncode, 1)
        self.assertIn("pnpm install --frozen-lockfile exited 3", done.stderr)
        self.assertEqual(self.calls("uv"), [])

    def test_outside_a_git_worktree(self) -> None:
        shutil.rmtree(self.tree / ".git")
        done = self.run_hydrate("--no-copy", slot=True, GIT_CEILING_DIRECTORIES=str(self.tmp))
        self.assertEqual(done.returncode, 1)
        self.assertIn("not inside a Git worktree", done.stderr)

    # Scope

    def test_lane_start_never_hydrates(self) -> None:
        for root in ("herdr", "mux"):
            for path in (REPO / root).rglob("*"):
                if path.is_file() and "/skills/" not in path.as_posix():
                    self.assertNotIn("wt-hydrate", path.read_text(errors="replace"), path)

    def test_script_is_executable(self) -> None:
        self.assertTrue(os.access(SCRIPT, os.X_OK))


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
"""Hermetic regressions for the rex component's `rex skill setup` step and Antigravity's Rex stub.

A fake `rex` CLI records each call (arguments and the environment it saw) and, like Rex, writes its stub and
appends its SessionStart group to the hooks it finds, keeping the rest. The real Rex CLI never runs: every
install sets REX_BIN_DIR to the fake (the managed shim prefers it), and the checks without Rex call the step
directly on a home with no shim.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

import antigravity_config
import engram_config
import rex_agents
import worktrunk_config
from bootstrap import BootstrapApp
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform
from fixture_tree import fixture_repo, provide_fake_go

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
STUB = """---
name: rex
description: Use the rex CLI to manage Rex sessions.
metadata:
  rex-stub: "2"
---
<!-- Installed by "rex skill setup". Remove it with "rex skill remove". -->

Run `rex __internal skill --feature-session-naming=false` and follow the guide it prints.
"""
FAKE = f"""#!{sys.executable}
import json, os, sys, time
from pathlib import Path

home = Path(os.environ["HOME"])
with open(os.environ["FAKE_REX_LOG"], "a") as log:
    log.write(json.dumps({{"argv": sys.argv[1:], "home": os.environ["HOME"],
                          "leaked": sorted(set(os.environ) & {{"CLAUDE_CONFIG_DIR", "CODEX_HOME"}})}}) + "\\n")
if os.environ.get("FAKE_REX_SLEEP"):
    time.sleep(float(os.environ["FAKE_REX_SLEEP"]))
if os.environ.get("FAKE_REX_EXIT"):
    print("rex: boom", file=sys.stderr)
    sys.exit(int(os.environ["FAKE_REX_EXIT"]))
if os.environ.get("FAKE_REX_GARBAGE"):
    print("not json")
    sys.exit(0)
dry = "--dry-run" in sys.argv
steps = []
for relative, harnesses in ((".claude/skills/rex/SKILL.md", ["claude"]), (".agents/skills/rex/SKILL.md", ["codex", "pi"])):
    path = home / relative
    change = "unchanged" if path.exists() else "created"
    if not dry:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text({STUB!r})
    steps.append({{"harnesses": harnesses, "kind": "skill", "path": str(path.parent), "change": change}})
for relative, agent in ((".claude/settings.json", "claude"), (".codex/hooks.json", "codex")):
    path = home / relative
    data = json.loads(path.read_text()) if path.exists() else {{}}
    command = f"/bin/sh -c 'rex __internal session-start --agent {{agent}} 2>/dev/null || true'"
    groups = data.setdefault("hooks", {{}}).setdefault("SessionStart", [])
    present = any(hook.get("command") == command for group in groups for hook in group.get("hooks", []))
    if not present:
        groups.append({{"hooks": [{{"type": "command", "command": command, "timeout": 5}}]}})
    if not dry and not present:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(data, indent=2))
    steps.append({{"harnesses": [agent], "kind": "hook", "path": str(path), "change": "unchanged" if present else "created"}})
steps.append({{"harnesses": ["pi"], "kind": "hook", "change": "skipped", "reason": "Pi has no command hooks"}})
print(json.dumps({{"dry_run": dry, "action": "install", "scope": "user", "steps": steps}}))
"""
# The rex component and every component whose hook merge shares Claude Code's or Codex's hook files.
MERGES = ["claude", "engram-memory", "worktrunk", "orchestration"]


def rex_command(agent: str) -> str:
    return f"/bin/sh -c 'rex __internal session-start --agent {agent} 2>/dev/null || true'"


def commands(path: Path, event: str) -> list[str]:
    groups = json.loads(path.read_text())["hooks"].get(event, [])
    return [hook["command"] for group in groups for hook in group["hooks"]]


class RexAgentSetupTests(unittest.TestCase):
    def setUp(self) -> None:
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        root = Path(scratch.name).resolve()
        self.home = root / "home"
        self.home.mkdir()
        self.fake_dir = root / "fake-bin"
        self.fake_dir.mkdir()
        (self.fake_dir / "rex").write_text(FAKE)
        (self.fake_dir / "rex").chmod(0o755)
        self.log = root / "calls.jsonl"
        # The caller's harness directories must not leak into Rex; CLAUDE_CONFIG_DIR names the home's own
        # ~/.claude because the claude component refuses any other.
        environment = patch.dict(os.environ, {"REX_BIN_DIR": str(self.fake_dir), "FAKE_REX_LOG": str(self.log),
                                              "CLAUDE_CONFIG_DIR": str(self.home / ".claude"),
                                              "CODEX_HOME": str(root / "elsewhere"), "LOOMATIC_PROBE_TIMEOUT": "20"})
        environment.start()
        self.addCleanup(environment.stop)
        # the test kit's plugin switches the step off for every source check; these tests run it against the fake.
        for name in ("FAKE_REX_EXIT", "FAKE_REX_GARBAGE", "FAKE_REX_SLEEP", "REX_APP", rex_agents.SWITCH):
            os.environ.pop(name, None)

    def app(self, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, components: list[str], *, dry_run: bool = False) -> str:
        if not dry_run:  # rex-app-settings is a Go command (#308): the pinned Go, stood in for
            provide_fake_go(self.home, REPO)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app(dry_run=dry_run).apply_install(components=components, dependencies=[],
                                                    skip_dependency_install=True, deps_only=False)
        return output.getvalue()

    def calls(self) -> list[dict[str, Any]]:
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []

    def setup_lines(self, output: str) -> list[str]:
        return [line for line in output.splitlines()
                if not line.startswith("[bootstrap] $") and ("Rex agent setup" in line or "rex skill setup" in line)]

    def assert_hooks_kept(self) -> None:
        settings, codex = self.home / ".claude/settings.json", self.home / ".codex/hooks.json"
        claude_start, codex_start = commands(settings, "SessionStart"), commands(codex, "SessionStart")
        self.assertEqual(claude_start.count(rex_command("claude")), 1)
        self.assertEqual(codex_start.count(rex_command("codex")), 1)
        self.assertEqual(claude_start.count(engram_config.hook_command(self.home, "claude")), 1)
        self.assertEqual(codex_start.count(engram_config.hook_command(self.home, "codex")), 1)
        self.assertIn(worktrunk_config.CLAUDE_MARKER, commands(settings, "UserPromptSubmit"))
        self.assertIn(worktrunk_config.CODEX_WORKING, commands(codex, "UserPromptSubmit"))

    def test_install_runs_setup_once_with_a_clean_environment(self) -> None:
        output = self.install(["rex"])
        self.assertEqual([call["argv"] for call in self.calls()],
                         [["skill", "setup", "--agent", "claude", "--agent", "codex", "--agent", "pi",
                           "--session-naming=false", "--json", "--autostart=false"]])
        self.assertEqual(self.calls()[0]["home"], str(self.home))
        self.assertEqual(self.calls()[0]["leaked"], [])
        self.assertEqual(self.setup_lines(output), [
            "[bootstrap] Rex agent setup: skill claude created, skill codex+pi created, hook claude created, "
            "hook codex created, hook pi skipped (Pi has no command hooks); Codex asks once to review the new "
            "hook, and approving it is yours"])
        self.assertEqual((self.home / ".claude/skills/rex/SKILL.md").read_text(), STUB)
        self.assertEqual((self.home / ".agents/skills/rex/SKILL.md").read_text(), STUB)
        # Rerun: Rex reports nothing new and no review.
        self.assertTrue(self.setup_lines(self.install(["rex"]))[0].endswith("hook pi skipped (Pi has no command hooks)"))

    def test_other_hook_merges_keep_rex_hooks_in_either_order(self) -> None:
        for order in (["rex", *MERGES], [*MERGES, "rex"], [*reversed(MERGES), "rex"], ["rex", *reversed(MERGES)]):
            with self.subTest(order=order):
                self.install(order)
                self.assert_hooks_kept()
        # Rex's group survives a sync of every merge alone, too.
        for name in MERGES:
            self.install([name])
            self.assert_hooks_kept()

    def test_antigravity_gets_the_stub_only_when_rex_set_itself_up(self) -> None:
        stub = self.home / rex_agents.ANTIGRAVITY_STUB
        os.environ["REX_BIN_DIR"] = str(self.home / "no-rex")
        self.install(["antigravity"])
        self.assertFalse(stub.parent.exists())
        # A rex skill Rex did not write (no marker) is not Rex's stub.
        own = self.home / rex_agents.SHARED_STUB
        own.parent.mkdir(parents=True)
        own.write_text("---\nname: rex\n---\nmy own\n")
        self.install(["antigravity"])
        self.assertFalse(stub.parent.exists())
        own.unlink()
        os.environ["REX_BIN_DIR"] = str(self.fake_dir)
        self.install(["rex", "antigravity"])
        self.assertEqual(stub.read_text(), STUB)
        self.assertEqual(stub.stat().st_mode & 0o777, 0o644)
        hooks = json.loads((self.home / antigravity_config.HOOKS).read_text())
        self.assertNotIn("rex", json.dumps(hooks))
        self.assertEqual(antigravity_config.plan(REPO, self.home), [])

    def test_the_switch_skips_the_step(self) -> None:
        for value in ("0", "no", ""):
            with self.subTest(value=value), patch.dict(os.environ, {rex_agents.SWITCH: value}):
                output = self.install(["rex"])
                self.assertIn(f"[bootstrap] Rex agent setup skipped: LOOMATIC_REX_AGENT_SETUP={value}\n", output)
        self.assertEqual(self.calls(), [])
        self.assertFalse((self.home / ".claude").exists())
        with patch.dict(os.environ, {rex_agents.SWITCH: "1"}):
            self.install(["rex"])
        self.assertEqual(len(self.calls()), 1)

    def test_no_rex_is_a_skip_with_reason(self) -> None:
        os.environ.pop("REX_BIN_DIR")
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().setup_rex_agents()
        self.assertEqual(output.getvalue().strip(), f"[bootstrap] Rex agent setup skipped: no Rex CLI at "
                                                    f"{self.home / rex_agents.SHIM} or $REX_BIN_DIR/rex")
        # The managed shim without Rex.app exits 127.
        shim = self.home / rex_agents.SHIM
        shim.parent.mkdir(parents=True)
        shim.write_text("#!/bin/sh\necho 'rex: no Rex CLI found' >&2\nexit 127\n")
        shim.chmod(0o755)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().setup_rex_agents()
        self.assertIn("[bootstrap] Rex agent setup skipped: Rex is not installed: rex: no Rex CLI found",
                      output.getvalue())
        self.assertEqual({path.name for path in self.home.rglob("*")}, {".local", "bin", "rex"})

    def test_dry_run_asks_rex_and_writes_nothing(self) -> None:
        output = self.install(["rex", "antigravity"], dry_run=True)
        self.assertEqual(self.calls()[0]["argv"][-1], "--dry-run")
        self.assertIn("[bootstrap] Rex agent setup (dry run): skill claude created", output)
        self.assertEqual(list(self.home.iterdir()), [])

    def test_rex_errors_are_warnings(self) -> None:
        cases = {"FAKE_REX_EXIT": ("3", "Warning: rex skill setup failed (exit 3): rex: boom; run it by hand"),
                 "FAKE_REX_GARBAGE": ("1", "Warning: rex skill setup printed no JSON report"),
                 "FAKE_REX_SLEEP": ("5", "Warning: rex skill setup timed out; run it by hand")}
        for variable, (value, expected) in cases.items():
            with self.subTest(variable=variable), patch.dict(os.environ, {variable: value,
                                                                          "LOOMATIC_PROBE_TIMEOUT": "0.5"}):
                output = self.install(["rex"])  # Returns: the install itself succeeds.
                self.assertIn(expected, output)

    def test_a_rex_that_cannot_start_is_a_warning(self) -> None:
        (self.fake_dir / "rex").write_bytes(b"\x00not a program")  # executable, but no interpreter: ENOEXEC
        # Run directly ($REX_BIN_DIR/rex, no shim yet): the exec itself fails.
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().setup_rex_agents()
        self.assertIn("Warning: rex skill setup could not start (", output.getvalue())
        # Through the managed shim (macOS) the shell reports it: an exit status, a warning as well.
        self.assertIn("Warning: rex skill setup ", self.install(["rex"]))
        self.assertFalse((self.home / ".claude").exists())

    def test_symlinked_targets_are_refused_before_rex_runs(self) -> None:
        """A legacy repo-backed ~/.codex link (test_bootstrap_symlink_safety.py's home) must never take Rex's
        writes into the checkout: Rex does not run, a warning says why."""
        outside = self.home.parent / "checkout-codex"
        outside.mkdir()
        (self.home / ".codex").symlink_to(outside)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().setup_rex_agents()
        self.assertIn("Warning: rex skill setup not run: Preserving symlinked Rex agent setup path; reconcile "
                      f"manually: {self.home / '.codex'}", output.getvalue())
        self.assertEqual(self.calls(), [])
        self.assertEqual(list(outside.iterdir()), [])

    def test_a_linux_rex_host_runs_the_setup_and_syncs_no_macos_file(self) -> None:
        # On Linux the rex component (a machine told rex gets it with its defaults, #239) pulls the pinned server
        # binary (its package step, installer/mise.toml's http:rex), not the macOS cask; its sync roots are macOS
        # files, so it copies none and only runs rex skill setup (against ~/.local/bin/rex there).
        app = self.app()
        app.platform = LinuxPlatform(key="linux")  # as detect_platform sets it
        app.told_mux_backend = "rex"
        self.assertIn("rex", app.default_components())
        self.assertEqual(app.package_selection(["rex"]), {"brew": [], "distro": ["mise"], "mise": ["http:rex"], "uv": []})
        self.assertEqual(app.sync_roots_for_platform(MANIFEST["components"]["rex"]), [])
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            app.apply_install(components=["rex"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertEqual([call["argv"][:2] for call in self.calls()], [["skill", "setup"]])
        self.assertTrue(self.setup_lines(output.getvalue())[0].startswith("[bootstrap] Rex agent setup: skill claude created"))
        for relative in (".config/rex/init.lua", ".config/rex/app-settings.toml", ".local/bin/rex-app-settings"):
            self.assertFalse((self.home / relative).exists(), relative)
        # The rex shim, a macOS file, never lands on Linux: ~/.local/bin/rex there is the pinned binary's link.
        self.assertFalse((self.home / ".local/bin/rex").exists())
        # On a Mac it is the cask (installer/Brewfile's rex-app, #171), never the Linux binary.
        mac = self.app()
        mac.platform = MacOSPlatform(key="darwin")
        mac.told_mux_backend = "rex"
        self.assertIn("rex", mac.default_components())
        # With the go key (and mise) for rex-app-settings, a Go command since #308.
        self.assertEqual(mac.package_selection(["rex"]), {"brew": ["rex-app", "mise"], "distro": [], "mise": ["go"],
                                                          "uv": []})

    def test_summary_rejects_reports_without_steps(self) -> None:
        for output in ("", "[]", '{"steps": "x"}', '{"steps": [1]}'):
            with self.subTest(output=output), self.assertRaises(ValueError):
                rex_agents.summary(output)
        self.assertEqual(rex_agents.summary('{"steps": []}'), "Rex agent setup: nothing to do")

    def test_manifest_and_docs_describe_the_step(self) -> None:
        component = MANIFEST["components"]["rex"]
        self.assertIn("rex skill setup", component["description"])
        self.assertTrue(any("rex skill setup --agent claude --agent codex --agent pi --session-naming=false"
                            in line for line in component["consequences"]))
        self.assertNotIn("does not run rex skill setup", " ".join(component["consequences"]))


if __name__ == "__main__":
    unittest.main()

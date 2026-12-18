#!/usr/bin/env python3
"""Shared Engram component: files, idempotent hook merge and hook behavior."""
from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

import engram_config
import harness_config
from bootstrap import BootstrapApp, BootstrapError
from engram_fixture import CLI_DIR, Memory
from test_pi_engram_memory import FIXTURE_CORE

REPO = Path(__file__).resolve().parents[3]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
HOOK = REPO / "tools/engram/hooks/agent-memory-hook"
memory = Memory()
HERDR = {"type": "command", "command": "bash '/fixture/herdr-agent-state.sh' session", "timeout": 10}

# Records its arguments and stdin, then answers like the real CLI.
FAKE_CLI = """import json, os, sys
from pathlib import Path
log = Path(os.environ["HOME"]) / "cli-calls.jsonl"
with log.open("a") as handle:
    handle.write(json.dumps({"args": sys.argv[1:], "stdin": sys.stdin.read(), "cwd": os.getcwd()}) + "\\n")
enabled = os.environ.get("FIXTURE_ENABLED") == "1"
if sys.argv[1] == "recall":
    context = os.environ.get("FIXTURE_CONTEXT", "Protocol: fixture\\n\\nDurable notes: fixture")
    reply = {"enabled": True, "text": "Durable notes: fixture", "context": context}
    if context == "<missing>":
        del reply["context"]
    print(json.dumps(reply if enabled else {"enabled": False}))
else:
    print(json.dumps({"enabled": enabled, "topic": "sessions/main"}))
"""


class EngramBootstrapTests(unittest.TestCase):
    def app(self, home: Path, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, home: Path, *, dry_run: bool = False) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            self.app(home, dry_run=dry_run).apply_install(
                components=["engram-memory"], dependencies=[], skip_dependency_install=True, deps_only=False)

    def seed(self, home: Path) -> tuple[Path, Path]:
        claude = home / ".claude/settings.json"
        codex = home / ".codex/hooks.json"
        claude.parent.mkdir(parents=True)
        codex.parent.mkdir(parents=True)
        claude.write_text(json.dumps({"theme": "dark", "hooks": {"SessionStart": [
            {"matcher": "^(startup|resume)$", "hooks": [HERDR]}]}}))
        codex.write_text(json.dumps({"hooks": {"SessionStart": [{"hooks": [HERDR]}]}}))
        return claude, codex

    def test_component_is_default_and_sources_exist(self) -> None:
        for platform in ("darwin", "linux", "default"):
            self.assertIn("engram-memory", MANIFEST["defaults"]["components"][platform])
        modules = REPO / engram_config.CLI_SOURCE
        self.assertEqual(set(engram_config.APP_MODULES), {path.name for path in modules.parent.glob("engram_app/*.py")})
        for source, _, _ in engram_config.FILES:
            self.assertTrue((REPO / source).is_file(), source)
        self.assertTrue(os.access(HOOK, os.X_OK) and os.access(REPO / "tools/engram/bin/agent-memory", os.X_OK))

    def test_one_skill_source_for_every_harness(self) -> None:
        """Every harness gets the same global skill; the thin Pi package does not copy one into itself."""
        import antigravity_config
        source = REPO / engram_config.SKILL_SOURCE
        text = source.read_text()
        self.assertTrue(text.startswith("---\nname: engram-memory\n"), "engram-memory lost its front matter")
        self.assertIn("`agent-memory` (alias `pi-memory`)", text)
        committed = subprocess.run(["git", "ls-files", "*/engram-memory/SKILL.md"], cwd=REPO, check=True,
                                   capture_output=True, text=True).stdout.split()
        self.assertEqual(committed, [engram_config.SKILL_SOURCE])
        self.assertEqual({src for src, target, _ in engram_config.FILES if target.endswith("/SKILL.md")},
                         {engram_config.SKILL_SOURCE})
        self.assertIn((engram_config.SKILL_SOURCE, "engram-memory"), antigravity_config.EXTRA_SKILLS)
        self.assertIn((engram_config.SKILL_SOURCE, ".pi/agent/skills/engram-memory/SKILL.md", 0o644),
                      engram_config.FILES)

    def test_component_installs_pi_skill_and_pi_memory_alias_to_shared_cli(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(home)
            cli = home / ".local/share/agent-memory/engram_memory.py"
            skill = home / ".pi/agent/skills/engram-memory/SKILL.md"
            launcher = home / ".local/bin/pi-memory"
            self.assertEqual(skill.read_bytes(), (REPO / engram_config.SKILL_SOURCE).read_bytes())
            self.assertEqual(launcher.read_bytes(), (REPO / "tools/engram/bin/pi-memory").read_bytes())
            python = home / ".local/lib/loomatic/python3"
            # The install recorded this link to a real interpreter: replace the link, never write through it.
            python.unlink()
            log = home / "pi-memory-call.json"
            python.write_text("#!/usr/bin/env python3\n"
                              "import json, os, sys\n"
                              "from pathlib import Path\n"
                              "Path(os.environ['PI_MEMORY_TEST_LOG']).write_text(json.dumps(sys.argv[1:]))\n")
            python.chmod(0o755)
            result = subprocess.run([str(launcher), "status"], env={**os.environ, "HOME": str(home),
                                    "PI_MEMORY_TEST_LOG": str(log)}, capture_output=True, text=True, check=False)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(json.loads(log.read_text()), [str(cli), "status"])

    def test_install_merges_hooks_preserving_others_and_repeats_cleanly(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            claude, codex = self.seed(home)
            self.install(home)
            command = engram_config.hook_command(home, "claude")
            settings = json.loads(claude.read_text())
            self.assertEqual(settings["theme"], "dark")
            start = settings["hooks"]["SessionStart"]
            self.assertEqual(start[0]["hooks"], [HERDR])
            self.assertEqual([group["hooks"][0]["command"] for group in start[1:]], [command])
            self.assertEqual(settings["hooks"]["PostCompact"][0]["hooks"][0]["command"], command)
            codex_hooks = json.loads(codex.read_text())["hooks"]["SessionStart"]
            self.assertEqual(codex_hooks[0]["hooks"], [HERDR])
            self.assertEqual(codex_hooks[1]["hooks"][0]["command"], engram_config.hook_command(home, "codex"))
            for _, target, mode in engram_config.FILES:
                self.assertEqual((home / target).stat().st_mode & 0o777, mode, target)
            self.assertEqual((home / ".local/share/agent-memory/engram_memory.py").read_bytes(),
                             (REPO / engram_config.CLI_SOURCE).read_bytes())
            before = {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in engram_config.paths(home)}
            self.install(home)
            self.assertEqual(before, {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in before})
            self.assertEqual(engram_config.plan(REPO, home), [])

    def test_changed_managed_group_is_replaced_not_duplicated(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            stale = {"hooks": [{"type": "command", "command": engram_config.hook_command(home, "codex"), "timeout": 5}]}
            merged = harness_config.merge_hooks({"SessionStart": [{"hooks": [HERDR]}, stale, stale]},
                                                engram_config.managed_hooks(home, "codex"), "Codex")
            self.assertEqual(len(merged["SessionStart"]), 2)
            self.assertEqual(merged["SessionStart"][1]["hooks"][0]["timeout"], 30)

    def test_invalid_state_and_symlinks_fail_before_writes(self) -> None:
        for body in ("{broken", '{"hooks": []}', '{"hooks": {"SessionStart": {}}}'):
            with self.subTest(body=body), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                codex = home / ".codex/hooks.json"
                codex.parent.mkdir(parents=True)
                codex.write_text(body)
                with self.assertRaises(BootstrapError):
                    self.install(home)
                self.assertEqual(codex.read_text(), body)
                self.assertFalse((home / ".local/bin/agent-memory").exists())
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            (home / ".local").mkdir(parents=True)
            outside = Path(raw).resolve() / "outside"
            outside.mkdir()
            (home / ".local/bin").symlink_to(outside)
            with self.assertRaises(BootstrapError):
                self.install(home)
            self.assertEqual(list(outside.iterdir()), [])

    def test_dry_run_writes_nothing(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            self.install(home, dry_run=True)
            self.assertFalse(home.exists())

    def run_hook(self, home: Path, harness: str, payload: object, *, enabled: bool = True,
                 extra: dict[str, str] | None = None) -> str:
        env = {**os.environ, "HOME": str(home), "FIXTURE_ENABLED": "1" if enabled else "0", **(extra or {})}
        body = payload if isinstance(payload, str) else json.dumps(payload)
        result = subprocess.run([sys.executable, str(HOOK), harness], input=body, text=True,
                                capture_output=True, env=env, timeout=30, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def test_hook_recall_checkpoint_and_silence(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            work = home / "work"
            work.mkdir()
            start = {"hook_event_name": "SessionStart", "source": "startup", "cwd": str(work)}
            self.assertEqual(self.run_hook(home, "claude", start), "")  # CLI not installed
            cli = home / ".local/share/agent-memory/engram_memory.py"
            cli.parent.mkdir(parents=True)
            cli.write_text(FAKE_CLI)
            for harness in ("claude", "codex"):
                output = json.loads(self.run_hook(home, harness, start))["hookSpecificOutput"]
                self.assertEqual(output["hookEventName"], "SessionStart")
                # recall's context, verbatim: the CLI owns the protocol and the empty-store fallback.
                self.assertEqual(output["additionalContext"], "Protocol: fixture\n\nDurable notes: fixture")
            for context in ("<missing>", "", "  \n"):
                self.assertEqual(self.run_hook(home, "claude", start, extra={"FIXTURE_CONTEXT": context}), "")
                self.assertEqual(json.loads(self.run_hook(home, "antigravity", {"workspacePaths": [str(work)]},
                                                          extra={"FIXTURE_CONTEXT": context})), {})
            self.assertEqual(self.run_hook(home, "claude", start, enabled=False), "")
            # Antigravity: no event name or cwd, an injected system message, and always a JSON object.
            antigravity = {"conversationId": "c1", "workspacePaths": [str(work)], "modelName": "fixture"}
            steps = json.loads(self.run_hook(home, "antigravity", antigravity))["injectSteps"]
            message = steps[0]["systemMessage"]["systemMessage"]
            self.assertEqual(message, "Protocol: fixture\n\nDurable notes: fixture")
            for silent in ("not json", antigravity):  # unreadable payload, then memory disabled
                self.assertEqual(json.loads(self.run_hook(home, "antigravity", silent, enabled=False)), {})
            self.assertEqual(self.run_hook(home, "claude", "not json"), "")
            compact = {"hook_event_name": "PostCompact", "trigger": "auto", "cwd": str(work),
                       "compact_summary": "Goal: fixture\nNext steps: verify"}
            self.assertEqual(self.run_hook(home, "claude", compact), "")
            calls = [json.loads(line) for line in (home / "cli-calls.jsonl").read_text().splitlines()]
            # The start's source reaches recall; Antigravity names none, so it recalls as a fresh start.
            self.assertEqual({tuple(call["args"]) for call in calls if call["args"][0] == "recall"},
                             {("recall", "--source", "startup")})
            resume = {**start, "source": "resume"}
            json.loads(self.run_hook(home, "codex", resume))
            self.assertEqual(json.loads((home / "cli-calls.jsonl").read_text().splitlines()[-1])["args"],
                             ["recall", "--source", "resume"])
            checkpoint = [call for call in calls if call["args"] == ["checkpoint"]]
            self.assertEqual([call["stdin"] for call in checkpoint], ["Goal: fixture\nNext steps: verify"])
            self.assertTrue(all(Path(call["cwd"]).resolve() == work for call in calls))

    def test_hook_injects_the_real_cli_context(self) -> None:
        """End to end: the hook runs the real memory CLI (copied as the installer does) over the fixture core."""
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw).resolve()
            home, root, work = base / "home", base / "memory", base / "work"
            work.mkdir()
            subprocess.run(["git", "init", "-q", str(work)], check=True, capture_output=True)
            shutil.copytree(CLI_DIR, home / ".local/share/agent-memory",
                            ignore=shutil.ignore_patterns("__pycache__"))
            memory.check_root(root)
            memory.initialize(root)
            directory = memory.runtime_dir(root)
            directory.mkdir(parents=True)
            data = (f"#!{sys.executable}\n" + FIXTURE_CORE).encode()
            (directory / "engram").write_bytes(data)
            (directory / "engram").chmod(0o700)
            name, sha = memory.archive_spec()
            memory.atomic_json(directory / "receipt.json", {"version": memory.VERSION, "platform": name,
                               "archive_sha256": sha, "binary_sha256": memory.digest(data)})
            extra = {"PI_ENGRAM_HOME": str(root)}
            start = {"hook_event_name": "SessionStart", "source": "startup", "cwd": str(work)}
            output = json.loads(self.run_hook(home, "claude", start, extra=extra))["hookSpecificOutput"]
            self.assertEqual(output["additionalContext"],
                             f"{memory.PROTOCOL}\n\nNo notes saved yet for this repository.")
            self.assertIn('run `agent-memory search "<terms>"`', output["additionalContext"])
            self.assertNotIn("pi-memory", output["additionalContext"])
            env = {**os.environ, "HOME": str(home), **extra}
            subprocess.run([sys.executable, str(home / ".local/share/agent-memory/engram_memory.py"), "save",
                            "--title", "hook fact", "--topic", "hook/fact", "--evidence", "Synthetic request",
                            "--type", "decision", "--confirm"], cwd=work, env=env, input="hook marker",
                           text=True, capture_output=True, timeout=30, check=True)
            steps = json.loads(self.run_hook(home, "antigravity", {"workspacePaths": [str(work)]}, extra=extra))
            message = steps["injectSteps"][0]["systemMessage"]["systemMessage"]
            self.assertTrue(message.startswith(memory.PROTOCOL + "\n\n"), message)
            self.assertIn("hook fact (project:1", message)


if __name__ == "__main__":
    unittest.main()

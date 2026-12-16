#!/usr/bin/env python3
from __future__ import annotations

import argparse
import contextlib
import io
import json
import os
import re
import stat
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

import bootstrap_sync
import codex_source_inventory
import bootstrap
import unittest
from bootstrap import BootstrapApp, BootstrapError


def argparse_accepts_separator_before_subcommand() -> bool:
    """Whether this Python's argparse takes `-- <subcommand>` (newer releases do; 3.11 and early 3.12 do not)."""
    parser = argparse.ArgumentParser()
    parser.add_subparsers(dest="command").add_parser("preview")
    try:
        with contextlib.redirect_stderr(io.StringIO()):
            return parser.parse_args(["--", "preview"]).command == "preview"
    except SystemExit:
        return False


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


class BootstrapSyncTests(unittest.TestCase):
    def test_preview_cli_never_consults_the_target_or_executes_install_code(self) -> None:
        # Run the real entry point with cold imports. Reject attempts, not just
        # persistent effects; an unchanged HOME alone cannot detect private reads.
        guarded_entrypoint = """
import os
import re
import sys

# Load the guard's helpers without caches. The entry point runs with bytecode
# writes enabled again, and the bootstrap modules have not been imported yet.
sys.dont_write_bytecode = True
import pwd
import shutil

script, protected, *preview_args = sys.argv[1:]
repo = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(script))))
manifest = os.path.join(repo, 'installer', 'manifest.toml')
with open(script, 'rb') as source:
    code = compile(source.read(), script, 'exec')
sys.argv = [script, *preview_args]
sys.path.insert(0, os.path.dirname(script))
sys.pycache_prefix = os.path.join(os.path.dirname(protected), 'cache')

def check_path(path):
    if isinstance(path, (str, bytes, os.PathLike)):
        absolute = os.path.abspath(os.fsdecode(path))
        assert absolute != protected and not absolute.startswith(protected + os.sep), 'target or PATH fixture accessed'
        return absolute
    return None

def audit(event, args):
    if event == 'open':
        path, _, flags = args
        path = check_path(path)
        assert not flags & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND), 'write attempted'
        if path is not None and path.startswith(repo + os.sep) and path != manifest:
            assert path.endswith(('.py', '.pyc')), 'preview read extra checkout data'
    elif event in {'os.scandir', 'os.listdir'}:
        check_path(args[0])
    elif event.startswith(('socket.', 'subprocess.')) or event in {
        'os.system', 'os.exec', 'os.posix_spawn', 'os.fork', 'os.chdir', 'os.mkdir',
        'os.remove', 'os.rename', 'os.rmdir', 'os.link', 'os.symlink', 'os.chmod',
        'os.chown', 'os.utime', 'os.truncate', 'fcntl.lockf', 'fcntl.flock',
    }:
        raise AssertionError('unexpected preview operation: ' + event)

sys.addaudithook(audit)

def protect(func):
    def guarded(path, *args, **kwargs):
        check_path(path)
        return func(path, *args, **kwargs)
    return guarded

def forbid(operation):
    def forbidden(*args, **kwargs):
        raise AssertionError('unexpected preview operation: ' + operation)
    return forbidden

os.stat, os.lstat, os.readlink = map(protect, (os.stat, os.lstat, os.readlink))
os.access = forbid('os.access')
shutil.which = forbid('shutil.which')
pwd.getpwnam = forbid('pwd.getpwnam')
pwd.getpwuid = forbid('pwd.getpwuid')
sys.dont_write_bytecode = False
exec(code, {'__name__': '__main__', '__file__': script})
"""
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            protected = root / "targets"
            home, outside, linked_home = protected / "home", protected / "outside", protected / "linked-home"
            private = "fixture-private-preview-data"
            secrets = home / ".config/zsh/secrets.zsh"
            secrets.parent.mkdir(parents=True)
            trap = "printf '%s\\n' fixture-private-preview-data > \"$HOME/preview-was-sourced\"\n"
            secrets.write_text(trap)
            auth = home / ".pi/agent/auth.json"
            auth.parent.mkdir(parents=True)
            auth.write_text(private)
            outside.mkdir()
            (outside / "settings.json").write_text(private)
            (auth.parent / "models.json").symlink_to(outside / "settings.json")
            (home / ".claude").symlink_to(outside, target_is_directory=True)
            linked_home.symlink_to(home, target_is_directory=True)
            sandbox_env = {
                "PATH": str(protected / "bin"),
                "PI_CODING_AGENT_DIR": str(outside), "CLAUDE_CONFIG_DIR": str(outside),
                "OPENROUTER_API_KEY": private, "VAST_API_KEY": private,
                "LOOMATIC_PACKAGES": "none", "LOOMATIC_DEPENDENCIES": "kubernetes-azure",
            }

            def run_preview(*args: str, home_in_env: bool = False) -> subprocess.CompletedProcess[str]:
                env = {**sandbox_env, "HOME": str(home)} if home_in_env else sandbox_env
                return subprocess.run([
                    sys.executable, "-I", "-S", "-c", guarded_entrypoint,
                    str(Path(bootstrap.__file__).resolve()), str(protected), *args,
                ], env=env, capture_output=True, text=True, timeout=20)

            flags = ("--home", str(linked_home), "--format", "json",
                     "--components", "pi,claude harlequin,nvim vast-llm,pi")
            result = run_preview("preview", *flags, home_in_env=True)
            ensure(result.returncode == 0, result.stderr)
            # The retired dependency name (kubernetes-azure, [retired.dependencies]) prints its one deprecation line.
            deprecation = ("[bootstrap] Deprecated: --dependencies: 'kubernetes-azure' is no longer a dependency: the "
                           "package lists install it with the component kubernetes-azure")
            ensure(len(result.stderr.splitlines()) == 1 and result.stderr.startswith(deprecation),
                   f"preview printed unexpected diagnostics: {result.stderr}")
            for command in [("preview",), ("--", "preview")]:
                explicit_home = run_preview(*command, *flags)
                if command[0] == "--" and not argparse_accepts_separator_before_subcommand():
                    # Older argparse (Python 3.11, Ubuntu 24.04's 3.12.3) rejects a -- before a subcommand.
                    ensure(explicit_home.returncode == 2 and not explicit_home.stdout and
                           "invalid choice: '--'" in explicit_home.stderr,
                           f"unexpected argparse result on Python {sys.version.split()[0]}: {explicit_home.stderr}")
                    continue
                ensure(explicit_home.returncode == 0, explicit_home.stderr)
                ensure(explicit_home.stdout == result.stdout and explicit_home.stderr == result.stderr,
                       f"unset HOME changed the {command!r} preview result")
                missing_home = run_preview(*command)
                ensure(missing_home.returncode == 2 and not missing_home.stdout and
                       "--home is required when HOME is unset" in missing_home.stderr and "Traceback" not in missing_home.stderr,
                       f"expected a preview usage error with HOME unset: {missing_home.stderr}")
            ensure(private not in result.stdout and str(outside) not in result.stdout, "preview leaked runtime data")
            report = json.loads(result.stdout)
            ensure(report["target_state"] == "not_inspected" and report["home"] == str(linked_home),
                   "preview inspected or resolved HOME")
            ensure(report["selection"] == {"components": "explicit", "dependencies": "explicit"},
                   "flag or environment selection was lost")
            components = report["components"]
            # kubernetes-azure: the component carrying the retired dependency name; agent-shell: the one the harnesses
            # imply.
            ensure(set(components) == {"pi", "claude", "harlequin", "nvim", "vast-llm", "kubernetes-azure", "agent-shell"},
                   "preview did not use the explicit component selection, the retired name's carrier and the implied one")
            ensure(components["claude"]["destinations"][0]["path"] == str(linked_home / ".claude"),
                   "Claude's declared root was not projected lexically")
            ensure("settings" in components["pi"]["managed_sections"], "Pi's managed categories were lost")
            dynamic = [item for item in components["vast-llm"]["destinations"] if "PI_CODING_AGENT_DIR" in item["declared"]]
            ensure(dynamic and all(item["path"] is None for item in dynamic), "preview expanded a runtime path template")
            harlequin = ("Library/Application Support/harlequin/config.toml" if report["platform"] == "darwin"
                         else ".config/harlequin/config.toml")
            ensure([item["path"] for item in components["harlequin"]["destinations"]] == [str(linked_home / harlequin)],
                   "preview did not filter sync roots for the platform")
            ensure(components["nvim"]["destinations"][0]["delete"], "preview omitted the declared deletion policy")
            dependencies = report["dependencies"]
            # No manifest dependency is left (#171: antigen, the last, became a manual step in 8f); a selected one and
            # its prerequisites: test_preview_lists_prerequisites_apart, on a fixture.
            ensure(dependencies == {}, f"preview listed dependencies the manifest no longer has: {dependencies}")
            # Claude Code's and Pi's CLIs and Worktrunk come from the package lists (#171): the preview names their
            # mise.toml keys (Pi's with the node it runs on).
            ensure(components["claude"]["packages"].get("mise") == ["aqua:anthropics/claude-code",
                                                                    "aqua:max-sixty/worktrunk"],
                   f"preview omitted the harness CLI's package-list entry: {components['claude']['packages']}")
            ensure(components["pi"]["packages"].get("mise") == ["node", "npm:@earendil-works/pi-coding-agent",
                                                                "aqua:max-sixty/worktrunk"],
                   f"preview omitted Pi's package-list entries: {components['pi']['packages']}")
            ensure(secrets.read_text() == trap and auth.read_text() == (outside / "settings.json").read_text() == private,
                   "preview modified its private fixtures")
            ensure(not (home / "preview-was-sourced").exists() and not (root / "cache").exists(),
                   "preview sourced secrets or wrote bytecode")

    def test_preview_defaults_text_and_none_selection(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "missing-home"
            output = io.StringIO()
            with patch.dict(os.environ, {"HOME": str(home)}, clear=True), contextlib.redirect_stdout(output), patch.object(
                bootstrap.BootstrapApp, "__init__", side_effect=AssertionError("preview entered the installer"),
            ):
                ensure(bootstrap.main(["preview", "--format", "json"]) == 0, "default preview failed")
                report = json.loads(output.getvalue())
                manifest = bootstrap.load_manifest(Path(bootstrap.__file__).resolve().parents[3] / "installer/manifest.toml")
                defaults = manifest["defaults"]
                ensure(report["selection"] == {"components": "platform_default", "dependencies": "platform_default"},
                       "default selection not identified")
                # The defaults, and the agent-shell component their harnesses imply.
                ensure(report["home"] == str(home) and
                       set(report["components"]) == {*defaults["components"][report["platform"]], "agent-shell"},
                       "preview did not select manifest defaults")
                ensure({name for name, config in report["dependencies"].items() if config["selected"]} ==
                       set(defaults["dependencies"][report["platform"]]), "preview did not select platform dependencies")
                output.seek(0)
                output.truncate()
                with patch.dict(os.environ, {}, clear=True), patch.object(
                    Path, "home", side_effect=AssertionError("preview looked up the account home"),
                ):
                    ensure(bootstrap.main(["preview", "--home", str(home), "--packages", "none", "--dependencies", "none"]) == 0,
                           "empty preview with explicit HOME failed")
            text = output.getvalue()
            ensure(text.count("(none)") == 2 and "not a diff" in text, "text preview omitted empty selections or caveats")
            ensure(not home.exists(), "preview created a missing HOME")

    def test_preview_lists_prerequisites_apart(self) -> None:
        # Moved from test_preview_cli_never_consults_the_target_or_executes_install_code onto a fixture when the
        # manifest's last prerequisite (worktrunk's git) moved to the package lists (#171): a selected dependency and
        # the prerequisite it requires, which preview lists without selecting it.
        from bootstrap_preview import build_preview

        manifest = {"components": {}, "dependencies": {"tool": {"requires": ["prerequisite"]}, "prerequisite": {},
                                                       "unrelated": {}}}
        with tempfile.TemporaryDirectory() as raw:
            dependencies = build_preview(manifest, Path(raw) / "home", components_raw="none",
                                         dependencies_raw="tool")["dependencies"]
        ensure(dependencies["tool"]["selected"], "preview did not select the named dependency")
        ensure(not dependencies["prerequisite"]["selected"] and dependencies["tool"]["requires"] == ["prerequisite"],
               "preview did not distinguish selected dependencies from prerequisites")
        ensure({"tool", "prerequisite"} == dependencies.keys(), "preview omitted a prerequisite or listed another")

    def test_preview_selects_the_components_carrying_retired_dependency_names(self) -> None:
        # [retired.dependencies]: a former dependency (kubectl) or alias (full, whose last members git and zsh moved
        # too) selects the components carrying it, as install does, with one deprecation line on stderr (#171, 8a).
        # The carriers and their kinds: full also named herdr, now the herdr component's, its editor toolchain and curl
        # moved to the nvim component, git and zsh to theirs, all sync ones, its agent toolbelt to the agent-shell
        # component and playwright-cli to browser-debug. A former npm CLI (pi-coding-agent) selects its harness component.
        cases = {"kubectl": ({"kubernetes-azure": "dependencies"}, set()),
                 "full": ({"agent-shell": "dependencies", "browser-debug": "dependencies", "git": "sync", "herdr": "sync",
                           "nvim": "sync", "toolkit": "dependencies", "zsh": "sync"}, set()),
                 "playwright-cli": ({"browser-debug": "dependencies"}, set())}
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            for name, (carriers, members) in cases.items():
                for output_format in ("json", "text"):
                    with self.subTest(name=name, format=output_format):
                        output, errors = io.StringIO(), io.StringIO()
                        with patch.dict(os.environ, {}, clear=True), contextlib.redirect_stdout(output), \
                                contextlib.redirect_stderr(errors), patch.object(
                                    bootstrap.BootstrapApp, "__init__",
                                    side_effect=AssertionError("preview entered the installer")):
                            code = bootstrap.main(["preview", "--home", str(home), "--packages", "none",
                                                   "--dependencies", name, "--format", output_format])
                        self.assertEqual(code, 0, errors.getvalue())
                        self.assertEqual(len(errors.getvalue().splitlines()), 1, errors.getvalue())
                        self.assertIn(f"[bootstrap] Deprecated: --dependencies: {name!r} ", errors.getvalue())
                        if output_format == "json":
                            report = json.loads(output.getvalue())
                            self.assertEqual(list(report["components"]), list(carriers))
                            self.assertEqual({dep for dep, config in report["dependencies"].items()
                                              if config["selected"]}, members)
                        else:
                            text = output.getvalue()
                            for carrier, kind in carriers.items():
                                self.assertIn(f"\n  {carrier} [{kind}]: ", text)
                            for member in members:
                                self.assertRegex(text, rf"\n  {re.escape(member)}( = [^ ]+| >= [^ ]+)? \(selected")
            self.assertFalse(home.exists(), "preview created a missing HOME")

    def test_directory_plan_inventories_each_root_once(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source, target = root / "source", root / "target"
            (source / "nested").mkdir(parents=True)
            target.mkdir()
            (source / "nested/new").write_text("new", encoding="utf-8")
            (target / "stale").write_text("stale", encoding="utf-8")
            walks = 0
            inventories = 0
            real_walk, real_rglob = bootstrap_sync.os.walk, Path.rglob

            def counted_walk(path: Path):
                nonlocal walks
                walks += 1
                return real_walk(path)

            def counted_rglob(path: Path, pattern: str):
                nonlocal inventories
                if path == target and pattern == "*":
                    inventories += 1
                return real_rglob(path, pattern)

            with patch.object(bootstrap_sync.os, "walk", counted_walk), patch.object(Path, "rglob", counted_rglob):
                plan = bootstrap_sync.plan_directory_sync(source, target, delete=True, exclude=[])
            ensure(walks == 1, f"source was traversed {walks} times")
            ensure(inventories == 1, f"target was inventoried {inventories} times")
            ensure(plan.files == (Path("nested/new"),), "plan lost source file")
            ensure(plan.removals == (Path("stale"),), "plan lost stale target file")

    def test_apply_plan_preserves_excluded_local_files(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source, target = root / "source", root / "target"
            source.mkdir()
            target.mkdir()
            (source / "managed").write_text("new", encoding="utf-8")
            (target / "managed").write_text("old", encoding="utf-8")
            (target / "local").write_text("keep", encoding="utf-8")
            bootstrap_sync.apply_directory_sync_plan(
                bootstrap_sync.plan_directory_sync(source, target, delete=True, exclude=["local"])
            )
            ensure((target / "managed").read_text(encoding="utf-8") == "new", "managed file was not updated")
            ensure((target / "local").read_text(encoding="utf-8") == "keep", "excluded local file was removed")

    def test_atomic_write_leaves_no_partial_file_and_sets_the_mode(self) -> None:
        # Moved from test_bootstrap_download_safety.py's downloaded-file case when the download-file method retired
        # (#171, 8f): the component and Codex writes still go through atomic_write_bytes.
        with tempfile.TemporaryDirectory() as raw:
            target = Path(raw) / "data/file.txt"
            with patch("bootstrap_sync.os.replace", side_effect=OSError("disk full")):
                with self.assertRaises(OSError):
                    bootstrap_sync.atomic_write_bytes(target, b"data", mode=0o644)
            ensure(list(target.parent.iterdir()) == [], "a failed write left a partial file")
            target.write_bytes(b"old")
            with patch("bootstrap_sync.os.replace", side_effect=OSError("disk full")):
                with self.assertRaises(OSError):
                    bootstrap_sync.atomic_write_bytes(target, b"new", mode=0o644)
            ensure(target.read_bytes() == b"old" and list(target.parent.iterdir()) == [target],
                   "a failed write changed the old file or left a temporary one")
            bootstrap_sync.atomic_write_bytes(target, b"data", mode=0o644)
            ensure(target.read_bytes() == b"data" and stat.S_IMODE(target.stat().st_mode) == 0o644,
                   "the file was not written with mode 0644")

    def test_directory_plan_ignores_and_removes_python_cache(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source, target = root / "source", root / "target"
            (source / "scripts/__pycache__").mkdir(parents=True)
            (target / "scripts/__pycache__").mkdir(parents=True)
            (source / "scripts/tool.py").write_text("print('managed')\n", encoding="utf-8")
            (source / "scripts/__pycache__/tool.pyc").write_bytes(b"source-cache")
            (target / "scripts/__pycache__/tool.pyc").write_bytes(b"target-cache")
            plan = bootstrap_sync.plan_directory_sync(source, target, delete=True, exclude=[])
            ensure(Path("scripts/tool.py") in plan.files, "managed Python source was omitted")
            ensure(
                Path("scripts/__pycache__/tool.pyc") not in plan.files,
                "Python bytecode was included in the sync plan",
            )
            bootstrap_sync.apply_directory_sync_plan(plan)
            ensure((target / "scripts/tool.py").is_file(), "managed Python source was not synced")
            ensure(not (target / "scripts/__pycache__").exists(), "stale Python cache survived sync")

    def test_authoritative_deletion_stops_at_exclusion_boundary(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source, target = root / "source", root / "target"
            source.mkdir()
            target.mkdir()
            (source / "managed").write_text("desired", encoding="utf-8")
            (target / "stale-managed").write_text("remove", encoding="utf-8")
            (target / "runtime").mkdir()
            (target / "runtime/state").write_text("keep", encoding="utf-8")
            plan = bootstrap_sync.plan_directory_sync(source, target, delete=True, exclude=["runtime/***"])
            ensure(Path("stale-managed") in plan.removals, "managed stale path was not authoritatively removed")
            ensure(Path("runtime/state") not in plan.removals, "excluded runtime state crossed deletion boundary")
            bootstrap_sync.apply_directory_sync_plan(plan)
            ensure(not (target / "stale-managed").exists(), "managed stale file remained")
            ensure((target / "runtime/state").read_text(encoding="utf-8") == "keep", "runtime state was removed")

    def test_dry_run_directory_plan_matches_real_actions(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source, target = root / "source", root / "target"
            source.mkdir()
            target.mkdir()
            (source / "managed").write_text("new", encoding="utf-8")
            (target / "managed").write_text("old", encoding="utf-8")
            (target / "stale").write_text("old", encoding="utf-8")
            plan = bootstrap_sync.plan_directory_sync(source, target, delete=True, exclude=[])
            dry = BootstrapApp(repo_root=root, home=root / "home", manifest={}, dry_run=True)
            logged: list[str] = []
            dry.runner.log = logged.append  # type: ignore[method-assign]
            dry.sync_directory(source, target, delete=True, exclude=[])
            for relative in plan.files:
                ensure(
                    f"Syncing file {target / relative} from {source / relative}" in logged,
                    f"dry-run output omitted planned file sync for {relative}: {logged!r}",
                )
            for relative in plan.removals:
                removed = str(target / relative)
                matching = [line for line in logged if removed in line]
                ensure(
                    any("mov" in line.lower() and ("backup" in line.lower() or str(dry.backup_dir) in line) for line in matching),
                    f"dry-run output did not report moving unmanaged path {removed} to backup: {logged!r}",
                )
            ensure(not dry.backup_dir.exists(), "dry-run created a backup directory")
            ensure((target / "stale").read_text(encoding="utf-8") == "old", "dry-run modified the target directory")
            bootstrap_sync.apply_directory_sync_plan(plan)
            ensure((target / "managed").read_text(encoding="utf-8") == "new", "real plan did not apply dry-run update")
            ensure(not (target / "stale").exists(), "real plan did not apply dry-run deletion")

    def test_repo_backed_root_is_inventoried_once_per_run(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            home, inventory_root = root / "home", root / "inventory"
            inventory_root.mkdir(parents=True)
            app = BootstrapApp(repo_root=root / "repo", home=home, manifest={}, dry_run=False)
            calls = 0
            real_rglob = Path.rglob

            def counted_rglob(path: Path, pattern: str):
                nonlocal calls
                if path.resolve(strict=False) == inventory_root.resolve(strict=False) and pattern == "*":
                    calls += 1
                return real_rglob(path, pattern)

            with patch.object(Path, "rglob", counted_rglob):
                app.materialize_repo_backed_paths_under(inventory_root)
                app.materialize_repo_backed_paths_under(inventory_root)
            ensure(calls == 1, f"clean target root was inventoried {calls} times")

    def test_single_file_sync_does_not_inventory_unrelated_siblings(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "home"
            source = repo / "managed"
            target = home / ".codex/AGENTS.md"
            source.parent.mkdir(parents=True)
            target.parent.mkdir(parents=True)
            source.write_text("managed\n", encoding="utf-8")
            (target.parent / "sessions").mkdir()
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)

            with patch.object(
                app,
                "materialize_repo_backed_paths_under",
                side_effect=AssertionError("single-file sync inventoried its parent tree"),
            ):
                app.sync_file(source, target, backup=False)
            ensure(target.read_text(encoding="utf-8") == "managed\n", "single-file sync failed")

    def test_dependency_probe_is_cached_until_an_installer_invalidates_it(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            app = BootstrapApp(repo_root=root / "repo", home=root / "home", manifest={}, dry_run=False)
            checks = 0

            # The presence probe resolves the command (the version check it also ran retired with the pinned
            # dependencies, #171): counted here.
            def checked(_command: str) -> str:
                nonlocal checks
                checks += 1
                return "/test/tool"

            app.resolved_dependency_command = checked  # type: ignore[method-assign]
            with patch("shutil.which", return_value="/test/tool"):
                config = {"detect_commands": ["tool"]}
                ensure(app.is_dependency_present("tool", config), "dependency should be detected")
                ensure(app.is_dependency_present("tool", config), "cached dependency should remain detected")
                app.invalidate_dependency_probe("tool")
                ensure(app.is_dependency_present("tool", config), "dependency should be re-probed after invalidation")
            ensure(checks == 2, f"dependency verification ran {checks} times instead of once per cache epoch")

    def test_dependency_cycle_is_rejected_before_any_installer_runs(self) -> None:
        manifest = {"dependencies": {"one": {"requires": ["two"]}, "two": {"requires": ["one"]}}}
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest=manifest, dry_run=False)
        app.is_dependency_present = lambda *_args: False  # type: ignore[method-assign]
        try:
            app.install_dependency("one")
        except BootstrapError as error:
            ensure("cycle" in str(error).lower(), "dependency cycle error was not explicit")
        else:
            raise AssertionError("dependency cycle was accepted")

    def test_codex_source_selection_is_cached_per_inventory(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            skill = root / "skills/demo"
            skill.mkdir(parents=True)
            (skill / "SKILL.md").write_text("---\nname: demo\n---\n", encoding="utf-8")
            (root / "skills/extra").mkdir()
            (root / "skills/extra/SKILL.md").write_text("---\nname: extra\n---\n", encoding="utf-8")
            (root / "skills/selection.toml").write_text(
                '[skills]\ndemo = ["SKILL.md"]\n\n[optional.extra]\ncomponent = "extra-tool"\nfiles = ["SKILL.md"]\n',
                encoding="utf-8")
            calls: list[Path] = []
            real_collect = codex_source_inventory.collect_skill_sources

            def counted_collect(path: Path) -> dict[str, Path]:
                calls.append(path)
                return real_collect(path)

            inventory = codex_source_inventory.CodexSourceInventory(root)
            with patch.object(codex_source_inventory, "collect_skill_sources", counted_collect):
                # The source view lists every skill; a home's view only the enabled optional ones.
                ensure([path.name for path in inventory.selected_skill_dirs()] == ["demo", "extra"], "inventory lost a skill")
                ensure([path.name for path in inventory.selected_skill_dirs(())] == ["demo"], "a disabled optional skill")
                ensure([path.name for path in inventory.selected_skill_dirs({"extra"})] == ["demo", "extra"],
                       "an enabled optional skill was dropped")
            # One read of the shared skills/ tree, memoized.
            ensure(calls == [root / "skills"], f"the skills/ tree was collected {len(calls)} times instead of once")

    def test_retired_elixir_prints_its_manual_removal_once(self) -> None:
        # Elixir is no longer a dependency: a package manager's or Mason's copy stays, and the first install after
        # the change (the record still names it) prints the command that removes it, running nothing (Loomatic's
        # own ElixirLS release is removed by hand: docs/cleanup.md).
        repo = Path(__file__).resolve().parents[2]
        manifest = bootstrap.load_manifest(repo / "installer/manifest.toml")
        ensure(not {"elixir", "lsp-elixir"} & set(manifest["dependencies"]), "Elixir is still a dependency")
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home, prefix = root / "home", root / "homebrew"
            for formula in ("elixir", "elixir-ls", "erlang"):
                (prefix / "opt" / formula).mkdir(parents=True)
            (home / ".local/share/nvim/mason/packages/elixir-ls").mkdir(parents=True)
            app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
            record = app.install_record_path()
            record.parent.mkdir(parents=True)
            record.write_text(json.dumps({"format": 1, "components": ["nvim"],
                                          "dependencies": ["git", "elixir", "lsp-elixir"]}))
            located = {"brew": str(prefix / "bin/brew"), "elixir": "/usr/bin/elixir",
                       "elixir-ls": str(home / ".local/bin/elixir-ls")}

            def notices(installers: list[str]) -> list[str]:
                output = io.StringIO()
                which = {name: path for name, path in located.items() if name != "brew" or "brew" in installers}
                with contextlib.redirect_stdout(output), \
                        patch("shutil.which", side_effect=lambda name, *args, **kwargs: which.get(name)), \
                        patch.object(app.platform, "available_installers", return_value=installers), \
                        patch("subprocess.run", side_effect=AssertionError("a process ran")):
                    app.report_retired_elixir()
                return [line.split("remove them with: ", 1)[1] for line in output.getvalue().splitlines()
                        if "remove them with: " in line]

            mason = 'nvim --headless "+MasonUninstall elixir-ls" +qa'
            ensure(notices(["brew"]) == ["brew uninstall elixir-ls elixir",
                                         "brew uninstall erlang (Homebrew refuses while another formula needs it)",
                                         mason], f"macOS: {notices(['brew'])}")
            # Linux: the system elixir; Loomatic's own ~/.local/bin/elixir-ls link is no package.
            ensure(notices(["apt-get"]) == ["sudo apt-get remove elixir", mason], f"apt: {notices(['apt-get'])}")
            located["elixir-ls"] = "/usr/bin/elixir-ls"
            ensure(notices(["yay", "pacman"]) == ["yay -Rs elixir-ls elixir", mason], f"yay: {notices(['yay'])}")
            # Once the record no longer names Elixir, nothing more is printed.
            with contextlib.redirect_stdout(io.StringIO()):
                app.write_install_record(components=["nvim"], dependencies=["git"])
            ensure("elixir" not in record.read_text(), "the install record kept Elixir")
            ensure(notices(["brew"]) == [], "the notice repeats after the record dropped Elixir")


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
from __future__ import annotations

import argparse
import contextlib
import hashlib
import io
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

import bootstrap_sync
import codex_source_inventory
import bootstrap
import retired_paths
import unittest
from bootstrap import BootstrapApp, BootstrapError


# The delta component's last managed files (repository history was squashed, so frozen here): the git sync
# retires an exact copy (installer/legacy/retired-paths.json).
DELTA_GITCONFIG = (
    b'# Managed by the opt-in delta component (docs/delta.md); ~/.gitconfig includes it\n'
    b'# before ~/.gitconfig.local, so a local core.pager or interactive.diffFilter wins.\n'
    b'# Each command checks for delta on every run: without it git runs what it would\n'
    b'# without this file. The pager is PAGER (else less), handed to /bin/sh -c as git\n'
    b'# does (assignments, lists and compound commands work), and none when PAGER is\n'
    b'# empty or cat.\n'
    b'\n'
    b'[core]\n'
    b'  pager = "if command -v delta >/dev/null 2>&1; then exec delta --navigate; fi; p=${PAGER-less}; case $p in \'\'|cat) exec cat;; esac; exec /bin/sh -c -- \\"$p\\""\n'
    b'\n'
    b'[interactive]\n'
    b'  diffFilter = "if command -v delta >/dev/null 2>&1; then exec delta --color-only; fi; exec cat"\n'
    b'\n'
    b'[delta]\n'
    b'  # Dracula, like Herdr and Rex (dark terminals). On a\n'
    b'  # light terminal, set features = theme-light here in ~/.gitconfig.local; a\n'
    b'  # syntax-theme there wins over both. lazygit picks the feature matching the\n'
    b'  # terminal itself.\n'
    b'  features = theme-dark\n'
    b'  line-numbers = true\n'
    b'\n'
    b'[delta "theme-dark"]\n'
    b'  syntax-theme = Dracula\n'
    b'\n'
    b'[delta "theme-light"]\n'
    b'  syntax-theme = GitHub\n'
)
DELTA_LAZYGIT = (
    b'# Managed by the opt-in delta component (docs/delta.md); bootstrap replaces this\n'
    b'# file on every sync. lazygit reads it after your own config.yml: the managed\n'
    b'# zsh env sets LG_CONFIG_FILE to "<lazygit\'s config.yml>,<this file>", and later\n'
    b'# files win key by key (a list such as diffRenderers is replaced whole). Your\n'
    b'# config.yml is never read or written by bootstrap. Needs lazygit 0.66 or newer\n'
    b'# (git.diffRenderers).\n'
    b'git:\n'
    b'  diffRenderers:\n'
    b"    # delta when it is on PATH (git config's [delta] section, with the theme\n"
    b"    # feature matching the terminal); without it, git's own coloured diff\n"
    b'    # passes through unchanged.\n'
    b'    - name: delta\n'
    b"      command: 'if command -v delta >/dev/null 2>&1; then exec delta --{{colorScheme}} --features=theme-{{colorScheme}} --paging=never; fi; exec cat'\n"
    b"    # Press | to cycle to git's raw diff.\n"
    b'    - type: rawGit\n'
    b'      name: git\n'
)

# The glow component's last managed config, frozen likewise: the zsh sync retires an exact copy.
GLOW_CONFIG = (
    b'# Managed by loomatic bootstrap (glow component, docs/glow.md): edit the repository copy.\n'
    b'# Dracula, as in Herdr and Rex; glow -s auto picks dark or light instead.\n'
    b'style: "dracula"\n'
    b'# Word-wrap width: 0 fits the terminal, at most 120 columns.\n'
    b'width: 0\n'
    b'# TUI file browser: hidden and git-ignored files stay out of the list (glow -a shows them).\n'
    b'all: false\n'
    b"# Open files in glow's own pager or TUI, not $PAGER (glow -p uses $PAGER).\n"
    b'pager: false\n'
    b'# Mouse capture stays off so the terminal keeps text selection.\n'
    b'mouse: false\n'
    b"# Never fetch http(s) images: that would send this machine's IP address to the image host.\n"
    b'loadRemoteImages: false\n'
)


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
                "LOOMATIC_PACKAGES": "none", "LOOMATIC_DEPENDENCIES": "kubernetes-azure,antigen",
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
            # antigen, the manifest's one dependency left (#171); prerequisites: test_preview_lists_prerequisites_apart.
            ensure(dependencies["antigen"]["selected"], "preview did not select the named dependency")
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

    def test_fingerprint_retirement_moves_only_exact_copies(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "home"
            old, edited = b"former managed\n", b"former managed\n# local edit\n"
            digest = hashlib.sha256(old).hexdigest()
            (repo / "installer/legacy").mkdir(parents=True)
            (repo / retired_paths.MANIFEST).write_text(json.dumps({"pi": {
                "~/.pi/agent/prompts/old.md": [hashlib.sha256(b"older\n").hexdigest(), digest],
                "~/.pi/agent/skills/old": {"SKILL.md": digest},
                "~/.pi/agent/skills/revised": {"SKILL.md": [hashlib.sha256(b"older\n").hexdigest(), digest]},
                "~/.pi/agent/skills/extra": {"SKILL.md": digest},
                "~/.pi/agent/prompts/edited.md": digest,
                "~/.pi/agent/prompts/link.md": digest,
                "~/.pi/agent/linked/file.md": digest,
                "~/.local/bin/absent": digest,
            }}), encoding="utf-8")
            agent = home / ".pi/agent"
            for relative in ("prompts/old.md", "skills/old/SKILL.md", "skills/revised/SKILL.md", "skills/extra/SKILL.md"):
                (agent / relative).parent.mkdir(parents=True, exist_ok=True)
                (agent / relative).write_bytes(old)
            (agent / "skills/extra/local.md").write_text("local addition", encoding="utf-8")
            (agent / "prompts/edited.md").write_bytes(edited)
            (agent / "prompts/link.md").symlink_to(agent / "skills/extra/SKILL.md")
            outside = root / "outside"
            outside.mkdir()
            (outside / "file.md").write_bytes(old)
            (agent / "linked").symlink_to(outside, target_is_directory=True)

            journalled = retired_paths.paths(repo, home, "pi")
            ensure(agent / "linked/file.md" not in journalled, "path behind a symlinked ancestor was journalled")
            ensure(home / ".local/bin/absent" in journalled and len(journalled) == 7, "retired targets escaped rollback")
            ensure(retired_paths.split(repo, home, "claude") == ([], []), "retirement leaked across components")
            exact = [agent / "prompts/old.md", agent / "skills/old", agent / "skills/revised"]
            for dry_run in (True, False):
                app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=dry_run)
                app.retire_fingerprinted_paths("pi")
                ensure(all(path.exists() for path in exact) == dry_run, f"dry_run={dry_run} retirement mismatch")
            ensure((app.backup_dir / ".pi/agent/prompts/old.md").read_bytes() == old, "exact file was not backed up")
            ensure((app.backup_dir / ".pi/agent/skills/old/SKILL.md").read_bytes() == old, "exact tree was not backed up")
            ensure((app.backup_dir / ".pi/agent/skills/revised/SKILL.md").read_bytes() == old,
                   "a tree matching one of its listed revisions was not backed up")
            ensure((agent / "prompts/edited.md").read_bytes() == edited, "modified copy was retired")
            ensure((agent / "skills/extra/local.md").is_file(), "tree with a local addition was retired")
            ensure((agent / "prompts/link.md").is_symlink(), "symlinked target was retired")
            ensure((outside / "file.md").read_bytes() == old, "retirement followed a symlinked ancestor")

    def test_retired_ghostty_and_tmux_files_leave_with_the_zsh_sync(self) -> None:
        # The removed tmux and ghostty components cannot retire their own files (a removed name is never synced):
        # the default zsh component does, from the real manifest, for the last managed revision of each file.
        repo = Path(__file__).resolve().parents[2]
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            # The marker text changed with the rename: either text is a bootstrap-written marker.
            marker, renamed = b"ghostty installed by dotfiles bootstrap\n", b"ghostty installed by loomatic bootstrap\n"
            ghostty = (b"theme = Dracula\nfont-family = CaskaydiaCove Nerd Font Mono\nfont-size = 15\n"
                       b"adjust-font-baseline = 1\nkeybind = shift+enter=text:\\x0a\n")
            # The managed ~/.tmux.conf is checked by digest only (too long to inline); an edit keeps it.
            exact = {
                "Library/Application Support/com.mitchellh.ghostty/config": ghostty,
                ".config/ghostty/config": ghostty,
                ".local/state/dotfiles/ghostty.installed": marker,
                ".local/state/loomatic/ghostty.installed": renamed,
            }
            for relative, content in exact.items():
                (home / relative).parent.mkdir(parents=True, exist_ok=True)
                (home / relative).write_bytes(content)
            ensure(hashlib.sha256(ghostty).hexdigest()
                   == "5fdb620a46dd11d7af8379b40bbfcfc3b80ae36c90c0c61d1633484725e48933",
                   "the fixture is not the last managed Ghostty config")
            edited = b"set -g mouse on\n"
            (home / ".tmux.conf").write_bytes(edited)
            listed = {path.relative_to(home).as_posix() for path in retired_paths.paths(repo, home, "zsh")}
            glow = {"Library/Preferences/glow/glow.yml", ".config/glow/glow.yml", ".local/share/glow/3.1.0",
                    ".local/state/dotfiles/glow.installed", ".local/state/loomatic/glow.installed"}
            ensure(listed == {*exact, ".tmux.conf", *glow}, f"zsh retires {sorted(listed)}")
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.retire_fingerprinted_paths("zsh")
            for relative, content in exact.items():
                ensure(not (home / relative).exists(), f"exact copy {relative} was not retired")
                ensure((app.backup_dir / relative).read_bytes() == content, f"{relative} was not backed up")
            ensure((home / ".tmux.conf").read_bytes() == edited, "an edited ~/.tmux.conf was retired")
            ensure(f"Preserving modified retired path {home / '.tmux.conf'}" in output.getvalue(),
                   "the kept ~/.tmux.conf was not reported")

    def test_retired_codex_profile_and_mcp_census_leave_with_the_codex_sync(self) -> None:
        # The inactive experimental profile and the MCP census are no longer installed: the codex component
        # retires an exact copy of their last managed revision and keeps (and reports) an edited one.
        repo = Path(__file__).resolve().parents[2]
        ensure(not (repo / "dotfiles/codex/.codex/experimental.config.toml").exists()
               and not (repo / "dotfiles/codex/.codex/mcp-selection.toml").exists(), "a retired Codex source is still shipped")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            codex = home / ".codex"
            codex.mkdir(parents=True)
            profile = (b"# Inactive historical depth-2 compatibility profile. It inherits native\n"
                       b"# multi_agent=false/multi_agent_v2=false; this metadata does not enable delegation.\n"
                       b"# All useful delegation uses root sessions through Herdr.\n\n[agents]\nmax_depth = 2\n")
            ensure(hashlib.sha256(profile).hexdigest()
                   == "b2dad9c526321fea6e7c1976bc92e02cf59dfd3b0e29e998a16f2c49738e925f",
                   "the fixture is not the last managed experimental profile")
            (codex / "experimental.config.toml").write_bytes(profile)
            edited = b"# Codex MCP Census\n\nmy notes\n"
            (codex / "mcp-census.md").write_bytes(edited)
            listed = {path.relative_to(home).as_posix() for path in retired_paths.paths(repo, home, "codex")}
            ensure(listed == {".codex/experimental.config.toml", ".codex/mcp-census.json", ".codex/mcp-census.md"},
                   f"codex retires {sorted(listed)}")
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.retire_fingerprinted_paths("codex")
            ensure(not (codex / "experimental.config.toml").exists(), "the exact profile was not retired")
            ensure((app.backup_dir / ".codex/experimental.config.toml").read_bytes() == profile,
                   "the retired profile was not backed up")
            ensure((codex / "mcp-census.md").read_bytes() == edited, "an edited census was retired")
            ensure(f"Preserving modified retired path {codex / 'mcp-census.md'}" in output.getvalue(),
                   "the kept census was not reported")

    def test_retired_glow_files_leave_with_the_zsh_sync(self) -> None:
        # The removed glow component's config (one source, synced to glow's native path per platform), markers and
        # pinned release directory per platform archive (with its ~/.local/bin/glow link) leave with the zsh sync.
        repo = Path(__file__).resolve().parents[2]
        ensure(not (repo / "glow").exists(), "the glow sources are still shipped")
        entries = retired_paths.load(repo)["zsh"]
        ensure({next(iter(tree)).split("/")[0] for tree in entries["~/.local/share/glow/3.1.0"]} == {
            f"glow_3.1.0_{asset}" for asset in ("Darwin_arm64", "Darwin_x86_64", "Linux_x86_64", "Linux_arm64")},
            "glow release trees")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            exact = {
                "Library/Preferences/glow/glow.yml": GLOW_CONFIG,
                ".local/state/dotfiles/glow.installed": b"glow installed by dotfiles bootstrap\n",
                ".local/state/loomatic/glow.installed": b"glow installed by loomatic bootstrap\n",
            }
            edited = GLOW_CONFIG.replace(b'style: "dracula"', b'style: "light"')
            for relative, content in {**exact, ".config/glow/glow.yml": edited}.items():
                (home / relative).parent.mkdir(parents=True, exist_ok=True)
                (home / relative).write_bytes(content)
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.retire_fingerprinted_paths("zsh")
            for relative, content in exact.items():
                ensure(not (home / relative).exists(), f"exact copy {relative} was not retired")
                ensure((app.backup_dir / relative).read_bytes() == content, f"{relative} was not backed up")
            ensure((home / ".config/glow/glow.yml").read_bytes() == edited, "an edited glow.yml was retired")
            ensure(f"Preserving modified retired path {home / '.config/glow/glow.yml'}" in output.getvalue(),
                   "the kept glow.yml was not reported")

    def test_retired_gh_dash_files_leave_with_the_git_sync(self) -> None:
        # The removed gh-dash component: the git sync retires its exact files, marker and raw-binary release
        # directory (one per platform, the binary's SHA-256 being the download's); its config is checked by
        # digest only (too long to inline), an edited one stays.
        repo = Path(__file__).resolve().parents[2]
        ensure(not (repo / "gh-dash").exists(), "the gh-dash sources are still shipped")
        entries = retired_paths.load(repo)["git"]
        ensure([set(tree) for tree in entries["~/.local/share/gh-dash/4.27.0"]] == [{"gh-dash"}, {"gh-dash"}],
               "gh-dash release trees")
        pager = b"#!/bin/sh\n\nif command -v delta >/dev/null 2>&1; then\n\texec delta --paging always\nfi\n\nexec less\n"
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            exact = {
                ".local/bin/gh-dash-diff-pager": pager,
                ".local/state/dotfiles/gh-dash.installed": b"gh-dash installed by dotfiles bootstrap\n",
                ".local/state/loomatic/gh-dash.installed": b"gh-dash installed by loomatic bootstrap\n",
            }
            edited = b"prSections: []\n"
            for relative, content in {**exact, ".config/gh-dash/config.yml": edited}.items():
                (home / relative).parent.mkdir(parents=True, exist_ok=True)
                (home / relative).write_bytes(content)
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.retire_fingerprinted_paths("git")
            for relative, content in exact.items():
                ensure(not (home / relative).exists(), f"exact copy {relative} was not retired")
                ensure((app.backup_dir / relative).read_bytes() == content, f"{relative} was not backed up")
            ensure((home / ".config/gh-dash/config.yml").read_bytes() == edited, "an edited gh-dash config was retired")
            ensure(f"Preserving modified retired path {home / '.config/gh-dash/config.yml'}" in output.getvalue(),
                   "the kept gh-dash config was not reported")

    def test_retired_yazi_files_leave_with_the_nvim_sync(self) -> None:
        # The removed yazi component (its config was nvim's opener): the nvim sync retires its exact config, markers
        # and pinned release directory (one tree per platform archive, with its ~/.local/bin/yazi link); an edited
        # config or release directory stays, with its link, and is reported.
        repo = Path(__file__).resolve().parents[2]
        ensure(not (repo / "yazi").exists(), "the yazi sources are still shipped")
        entries = retired_paths.load(repo)["nvim"]
        trees = entries["~/.local/share/yazi/26.9.1"]
        ensure({next(iter(tree)).split("/")[0] for tree in trees} == {
            f"yazi-{triple}" for triple in ("aarch64-apple-darwin", "x86_64-apple-darwin",
                                            "x86_64-unknown-linux-gnu", "aarch64-unknown-linux-gnu")},
            "yazi release trees")
        ensure(all(f"{next(iter(tree)).split('/')[0]}/yazi" in tree for tree in trees), "a tree lacks its yazi binary")
        config = (b"# Yazi's built-in open rules use this opener for text files and code.\n[opener]\n"
                  b"edit = [{ run = 'nvim \"$@\"', desc = \"nvim\", block = true }]\n")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            exact = {
                ".config/yazi/yazi.toml": config,
                ".local/state/dotfiles/yazi.installed": b"yazi installed by dotfiles bootstrap\n",
                ".local/state/loomatic/yazi.installed": b"yazi installed by loomatic bootstrap\n",
            }
            binary = home / ".local/share/yazi/26.9.1/yazi-aarch64-apple-darwin/yazi"
            for relative, content in exact.items():
                (home / relative).parent.mkdir(parents=True, exist_ok=True)
                (home / relative).write_bytes(content)
            binary.parent.mkdir(parents=True)
            binary.write_bytes(b"not the release binary\n")
            link = home / ".local/bin/yazi"
            link.parent.mkdir(parents=True)
            link.symlink_to(binary)
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.retire_fingerprinted_paths("nvim")
            for relative, content in exact.items():
                ensure(not (home / relative).exists(), f"exact copy {relative} was not retired")
                ensure((app.backup_dir / relative).read_bytes() == content, f"{relative} was not backed up")
            ensure(binary.read_bytes() == b"not the release binary\n" and link.is_symlink(),
                   "a yazi release directory that is not the release archive's left, or lost its link")
            ensure(f"Preserving modified retired path {home / '.local/share/yazi/26.9.1'}" in output.getvalue(),
                   "the kept yazi directory was not reported")
            # An edited config stays.
            edited = config + b"[mgr]\nshow_hidden = true\n"
            (home / ".config/yazi/yazi.toml").write_bytes(edited)
            with contextlib.redirect_stdout(io.StringIO()):
                app.retire_fingerprinted_paths("nvim")
            ensure((home / ".config/yazi/yazi.toml").read_bytes() == edited, "an edited yazi.toml was retired")

    def test_retired_lnav_and_jless_leave_with_the_mux_sync(self) -> None:
        # The removed lnav-jless component synced no files: the mux sync retires its marker and the two pinned
        # release directories (one tree per platform archive, each with its ~/.local/bin link, as above).
        repo = Path(__file__).resolve().parents[2]
        entries = retired_paths.load(repo)["mux"]
        ensure([set(tree) for tree in entries["~/.local/share/lnav/0.14.1"]]
               == [{"lnav-0.14.1/lnav", "lnav-0.14.1/lnav.1", "lnav-0.14.1/NEWS.md", "lnav-0.14.1/README"}] * 2,
               "lnav release trees")
        ensure([set(tree) for tree in entries["~/.local/share/jless/0.9.0"]] == [{"jless"}] * 2, "jless release trees")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            exact = {f".local/state/{state}/lnav-jless.installed": f"lnav-jless installed by {who} bootstrap\n".encode()
                     for state, who in (("dotfiles", "dotfiles"), ("loomatic", "loomatic"))}
            for relative, content in exact.items():
                (home / relative).parent.mkdir(parents=True, exist_ok=True)
                (home / relative).write_bytes(content)
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            with contextlib.redirect_stdout(io.StringIO()):
                app.retire_fingerprinted_paths("mux")
            for relative, content in exact.items():
                ensure(not (home / relative).exists(), f"exact copy {relative} was not retired")
                ensure((app.backup_dir / relative).read_bytes() == content, f"{relative} was not backed up")

    def test_retired_elixir_prints_its_manual_removal_once(self) -> None:
        # Elixir is no longer a dependency: Loomatic's own ElixirLS release leaves with the nvim sync, a package
        # manager's or Mason's copy stays, and the first install after the change (the record still names it)
        # prints the command that removes it, running nothing.
        repo = Path(__file__).resolve().parents[2]
        manifest = bootstrap.load_manifest(repo / "installer/manifest.toml")
        ensure(not {"elixir", "lsp-elixir"} & set(manifest["dependencies"]), "Elixir is still a dependency")
        trees = retired_paths.load(repo)["nvim"]["~/.local/share/elixir-ls/v0.31.1"]
        ensure("language_server.sh" in trees and len(trees) == 17, "the ElixirLS release tree is not the archive's")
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
            # Linux: the system elixir; Loomatic's own ~/.local/bin/elixir-ls link is no package (it is retired).
            ensure(notices(["apt-get"]) == ["sudo apt-get remove elixir", mason], f"apt: {notices(['apt-get'])}")
            located["elixir-ls"] = "/usr/bin/elixir-ls"
            ensure(notices(["yay", "pacman"]) == ["yay -Rs elixir-ls elixir", mason], f"yay: {notices(['yay'])}")
            # Once the record no longer names Elixir, nothing more is printed.
            with contextlib.redirect_stdout(io.StringIO()):
                app.write_install_record(components=["nvim"], dependencies=["git"])
            ensure("elixir" not in record.read_text(), "the install record kept Elixir")
            ensure(notices(["brew"]) == [], "the notice repeats after the record dropped Elixir")

    def test_a_retired_release_directory_takes_its_bin_links(self) -> None:
        # A pinned archive install leaves ~/.local/share/<tool>/<version> and a ~/.local/bin link into it: an exact
        # directory moves into the backup with every link into it; an edited one keeps its link, and links into
        # anything else (another version, an absolute or relative target elsewhere) stay.
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            repo, home = root / "repo", root / "home"
            binary = b"#!/bin/sh\necho tool 1.0.0\n"
            tree = {"tool-1.0.0/tool": hashlib.sha256(binary).hexdigest()}
            (repo / "installer/legacy").mkdir(parents=True)
            (repo / retired_paths.MANIFEST).write_text(json.dumps({"git": {
                "~/.local/share/tool/1.0.0": [{"other/tool": "0" * 64}, tree],
                "~/.local/share/edited/1.0.0": tree,
            }}), encoding="utf-8")
            share, bin_dir = home / ".local/share", home / ".local/bin"
            for name in ("tool", "edited"):
                (share / name / "1.0.0/tool-1.0.0").mkdir(parents=True)
                (share / name / "1.0.0/tool-1.0.0/tool").write_bytes(binary)
            (share / "edited/1.0.0/tool-1.0.0/notes").write_text("mine\n")
            (share / "tool/2.0.0").mkdir(parents=True)
            bin_dir.mkdir(parents=True)
            (bin_dir / "tool").symlink_to(share / "tool/1.0.0/tool-1.0.0/tool")
            (bin_dir / "tool-relative").symlink_to("../share/tool/1.0.0/tool-1.0.0/tool")
            # The home as the install named it, unresolved (macOS temp directories sit behind /var -> /private/var).
            (bin_dir / "tool-spelled").symlink_to(Path(raw) / "home/.local/share/tool/1.0.0/tool-1.0.0/tool")
            (bin_dir / "edited").symlink_to(share / "edited/1.0.0/tool-1.0.0/tool")
            (bin_dir / "newer").symlink_to(share / "tool/2.0.0")
            (bin_dir / "sibling").symlink_to(share / "tool/1.0.0-other")
            (bin_dir / "plain").write_text("#!/bin/sh\n")
            gone = [share / "tool/1.0.0", bin_dir / "tool", bin_dir / "tool-relative", bin_dir / "tool-spelled"]
            journalled = retired_paths.paths(repo, home, "git")
            ensure(set(gone) | {share / "edited/1.0.0", bin_dir / "edited"} == set(journalled),
                   f"journal: {journalled}")
            for dry_run in (True, False):
                app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=dry_run)
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    app.retire_fingerprinted_paths("git")
                ensure(all(os.path.lexists(path) for path in gone) == dry_run,
                       f"dry_run={dry_run}: {output.getvalue()}")
            ensure((app.backup_dir / ".local/share/tool/1.0.0/tool-1.0.0/tool").read_bytes() == binary,
                   "the exact release directory was not backed up")
            ensure((app.backup_dir / ".local/bin/tool").is_symlink(), "the link was not backed up as a link")
            ensure((bin_dir / "edited").is_symlink() and (share / "edited/1.0.0/tool-1.0.0/notes").is_file(),
                   "an edited release directory or its link was retired")
            ensure(f"Preserving modified retired path {share / 'edited/1.0.0'}" in output.getvalue(),
                   "the kept release directory was not reported")
            for name in ("newer", "sibling", "plain"):
                ensure(os.path.lexists(bin_dir / name), f"{name} was retired")
            # A ~/.local/bin that is itself a link (to anywhere) is never searched.
            bin_dir.rename(root / "bin")
            bin_dir.symlink_to(root / "bin", target_is_directory=True)
            ensure(retired_paths.bin_links(home, share / "edited/1.0.0") == [], "a linked ~/.local/bin was searched")

    def test_retired_delta_files_leave_with_the_git_sync(self) -> None:
        # The removed delta component cannot retire its files: the default git component does, from the real
        # manifest (its pinned release directory per platform, with the ~/.local/bin/delta link, as above).
        repo = Path(__file__).resolve().parents[2]
        ensure(not (repo / "delta").exists(), "the delta sources are still shipped")
        gitconfig = (repo / "dotfiles/git/.gitconfig").read_text()
        ensure("delta" not in gitconfig, "the managed git config still includes delta's")
        entries = retired_paths.load(repo)["git"]
        releases = entries["~/.local/share/delta/0.23.0"]
        ensure({next(iter(tree)).split("/")[0] for tree in releases} == {
            "delta-0.23.0-aarch64-apple-darwin", "delta-0.23.0-x86_64-unknown-linux-gnu",
            "delta-0.23.0-aarch64-unknown-linux-gnu"}, f"delta release trees: {releases}")
        ensure(all({name.split("/", 1)[1] for name in tree} == {"delta", "LICENSE", "README.md"} for tree in releases),
               "a delta release tree is not the archive's")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            exact = {
                ".local/state/dotfiles/delta.installed": b"delta installed by dotfiles bootstrap\n",
                ".local/state/loomatic/delta.installed": b"delta installed by loomatic bootstrap\n",
                ".config/delta/lazygit.yml": DELTA_LAZYGIT,
            }
            ensure(hashlib.sha256(DELTA_GITCONFIG).hexdigest() == entries["~/.config/delta/gitconfig"]
                   and hashlib.sha256(DELTA_LAZYGIT).hexdigest() == entries["~/.config/delta/lazygit.yml"],
                   "the fixtures are not the last managed delta files")
            for relative, content in exact.items():
                (home / relative).parent.mkdir(parents=True, exist_ok=True)
                (home / relative).write_bytes(content)
            edited = DELTA_GITCONFIG + b"  features = mine\n"
            (home / ".config/delta/gitconfig").write_bytes(edited)
            app = BootstrapApp(repo_root=repo, home=home, manifest={}, dry_run=False)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                app.retire_fingerprinted_paths("git")
            for relative, content in exact.items():
                ensure(not (home / relative).exists(), f"exact copy {relative} was not retired")
                ensure((app.backup_dir / relative).read_bytes() == content, f"{relative} was not backed up")
            ensure((home / ".config/delta/gitconfig").read_bytes() == edited, "an edited delta gitconfig was retired")
            ensure(f"Preserving modified retired path {home / '.config/delta/gitconfig'}" in output.getvalue(),
                   "the kept delta gitconfig was not reported")


if __name__ == "__main__":
    unittest.main()

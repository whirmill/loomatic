#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import io
import os
import subprocess
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from runner import PROBE_TIMED_OUT, PROBE_TIMEOUT_ENV, Runner
from bootstrap_manifest import validate_manifest
from bootstrap import BootstrapApp, load_manifest


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def installer(method: str, url: str, sha256: object) -> dict[str, object]:
    return {"method": method, "url": url, "sha256": sha256}


# The harness CLIs, Worktrunk and the Herdr TUI are installer/mise.toml pins since #171 (their exact versions and
# per-platform sha256 or aube sidecars: test_package_lists.py); no manifest dependency is pinned any more.
REVISION = "0123456789abcdef0123456789abcdef01234567"
ANTIGEN_URL = f"https://raw.githubusercontent.com/zsh-users/antigen/{REVISION}/antigen.zsh"


def fake_command(directory: Path, name: str, body: str) -> Path:
    path = directory / name
    path.write_text("#!/bin/sh\n" + body)
    path.chmod(0o755)
    return path


@contextlib.contextmanager
def stdin_that_never_ends():
    """Make fd 0 a pipe nobody writes to: a probe that inherited it would block on a read."""
    read_end, write_end = os.pipe()
    saved = os.dup(0)
    os.dup2(read_end, 0)
    try:
        yield
    finally:
        os.dup2(saved, 0)
        for fd in (saved, read_end, write_end):
            os.close(fd)


class BootstrapManifestTests(unittest.TestCase):
    def test_repository_manifest_is_supply_chain_ready(self) -> None:
        root = Path(__file__).resolve().parents[2]
        manifest = load_manifest(root / "installer/manifest.toml")
        issues = validate_manifest(manifest)
        ensure(not issues, f"repository manifest has supply-chain issues: {issues}")

    def test_antigen_is_pinned_and_checksum_verified(self) -> None:
        root = Path(__file__).resolve().parents[2]
        installer_config = load_manifest(root / "installer/manifest.toml")["dependencies"]["antigen"]["installers"]["default"]
        revision = installer_config["revision"]
        ensure(installer_config["method"] == "download-file", "Antigen does not use the verified file installer")
        ensure(len(revision) == 40, "Antigen is not pinned to an immutable commit")
        ensure(revision in installer_config["url"], "Antigen URL does not use its pinned commit")
        ensure(len(installer_config["sha256"]) == 64, "Antigen does not have a SHA-256 digest")

    def test_no_dependency_installs_into_the_users_python(self) -> None:
        # The npm-global method's exact-pin and --before checks retired with it: Pi and the Playwright CLI moved to
        # installer/mise.toml's npm: keys (#171, 8a), whose pins and minimum_release_age test_package_lists.py checks.
        root = Path(__file__).resolve().parents[2]
        manifest = load_manifest(root / "installer/manifest.toml")
        dependencies = manifest["dependencies"]
        for name, config in dependencies.items():
            for installer_name, installer in config.get("installers", {}).items():
                where = f"dependencies.{name}.installers.{installer_name}"
                # pip --user --break-system-packages left with yaml-tools: Python tools are uv tools now.
                ensure(installer.get("method") != "python-user", f"{where} installs into the user's Python with pip")

    def test_opt_in_components_need_an_installed_marker(self) -> None:
        def manifest(**component: object) -> dict[str, object]:
            base = {"kind": "sync_vast_llm", "targets": ["~/.local/share/vast-llm"]}
            return {"defaults": {"components": {"default": []}}, "components": {"kit": {**base, **component}}}

        ensure(not validate_manifest(manifest(installed_marker="~/.local/state/loomatic/kit.installed")),
               "valid marker was rejected")
        ensure(validate_manifest(manifest()), "opt-in component without installed_marker was accepted")
        # Only the state file the bootstrap writes: a target (a config the tool may write itself), another
        # component's state file or a path outside the state directory could exist without a bootstrap install.
        for marker in ("~/.local/share/vast-llm", "~/.elsewhere", "~/.local/state/loomatic/other.installed",
                       "~/.local/state/loomatic/../kit.installed", "~/.local/state/loomatic/kit", 1):
            ensure(validate_manifest(manifest(installed_marker=marker)), f"marker {marker!r} was accepted")
        deps = {"defaults": {"components": {"default": []}},
                "components": {"kit": {"kind": "dependencies", "installed_marker": "~/.local/state/loomatic/kit.x"}}}
        ensure(any("installed_marker" in issue for issue in validate_manifest(deps)), "dependencies marker not checked")
        # Every opt-in component of the real manifest follows the rule.
        real = load_manifest(Path(__file__).resolve().parents[2] / "installer/manifest.toml")
        defaults = {name for names in real["defaults"]["components"].values() for name in names}
        for name, component in real["components"].items():
            if name not in defaults:
                ensure(component.get("installed_marker") == f"~/.local/state/loomatic/{name}.installed",
                       f"{name} marker: {component.get('installed_marker')}")
        default = manifest()
        default["defaults"] = {"components": {"default": ["kit"]}}
        ensure(not validate_manifest(default), "default component was asked for a marker")

    def test_local_pi_package_cutoff_is_a_timestamp_on_the_pi_component(self) -> None:
        def manifest(kind: str, value: object) -> dict[str, object]:
            return {"components": {"kit": {"kind": kind, "npm_before": value}}}

        ensure(not validate_manifest(manifest("sync_pi", "2026-11-03T00:00:00Z")), "valid npm_before was rejected")
        for kind, value in (("sync_pi", "2026-11-03"), ("sync_pi", 20261103), ("sync", "2026-11-03T00:00:00Z")):
            ensure(any("npm_before" in issue for issue in validate_manifest(manifest(kind, value))),
                   f"npm_before {value!r} on {kind} was accepted")
        root = Path(__file__).resolve().parents[2]
        pi = load_manifest(root / "installer/manifest.toml")["components"]["pi"]
        ensure(bool(pi.get("npm_before")), "the pi component lacks the npm_before cutoff its local lockfiles need")

    def test_rejects_missing_or_invalid_digest(self) -> None:
        # A download-file installer (antigen's), the one method left: the download-binary and archive-release methods
        # retired with their last callers (#171, 8d).
        def tool(**options: object) -> dict[str, object]:
            return {"dependencies": {"tool": {"installers": {"default": {
                "method": "download-file", "url": ANTIGEN_URL, "revision": REVISION, **options}}}}}

        ensure(not validate_manifest(tool(sha256="a" * 64)), "a complete download-file installer was refused")
        prefix = "dependencies.tool.installers.default"
        ensure(f"{prefix}.sha256 missing" in validate_manifest(tool()), "missing digest was accepted")
        ensure(f"{prefix}.sha256 must be a SHA-256 digest for its single URL" in validate_manifest(
            tool(sha256="not-a-digest")), "invalid digest was accepted")

    def test_rejects_floating_urls(self) -> None:
        # The per-platform URL maps (and their digest maps) left with the archive-release method (#171, 8d).
        floating = {"dependencies": {"tool": {"installers": {"default": {
            **installer("download-file", f"https://example.test/main/{REVISION}/tool", "a" * 64), "revision": REVISION}}}}}
        ensure("dependencies.tool.installers.default uses a floating download URL" in validate_manifest(floating),
               "floating URL was accepted")

    def test_rejects_a_retired_installer_method(self) -> None:
        # Every former package-manager, cask and archive install comes from a package list now (#171, 8d): the manifest
        # refuses those methods instead of failing at install time.
        for method in ("package", "brew-cask", "archive-release", "download-binary"):
            with self.subTest(method):
                manifest = {"dependencies": {"tool": {"installers": {"default": {"method": method, "package": "tool"}}}}}
                ensure("dependencies.tool.installers.default.method must be download-file; anything else comes from a "
                       "package list (a component's packages)" in validate_manifest(manifest),
                       f"{method} was accepted: {validate_manifest(manifest)}")

    def test_rejects_a_script_download_without_immutable_revision(self) -> None:
        # A download-file installer (antigen's) names the commit it downloads from; nvm's install script, the other
        # such installer, retired with nvm (#171, F7).
        payload = {
            "dependencies": {
                "antigen": {
                    "installers": {
                        "default": {**installer(
                            "download-file",
                            "https://raw.githubusercontent.com/zsh-users/antigen/0123456789abcdef0123456789abcdef01234567/antigen.zsh",
                            "a" * 64,
                        ), "target": "~/.antigen/antigen.zsh"}
                    }
                }
            }
        }
        ensure(validate_manifest(payload), "a script download without immutable revision was accepted")
        payload["dependencies"]["antigen"]["installers"]["default"]["revision"] = "0123456789abcdef0123456789abcdef01234567"
        ensure(not validate_manifest(payload), "a script download with its immutable revision was refused")

    def test_selector_aliases_expand_in_order_without_duplicates(self) -> None:
        manifest = {
            "defaults": {"dependencies": {"default": ["one"]}},
            "aliases": {"dependencies": {"bundle": ["one", "two"], "extra": ["two", "three"]}},
            "dependencies": {name: {} for name in ("one", "two", "three")},
        }
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest=manifest, dry_run=True)
        ensure(
            app.resolve_dependencies("bundle, extra one") == ["one", "two", "three"],
            "dependency selector aliases did not expand deterministically",
        )

    def test_dependency_references_are_validated(self) -> None:
        unknown = {"dependencies": {"one": {"requires": ["missing"]}}}
        ensure(any("unknown dependency" in issue for issue in validate_manifest(unknown)), "unknown prerequisite accepted")
        cycle = {"dependencies": {"one": {"requires": ["two"]}, "two": {"requires": ["one"]}}}
        ensure(any("cycle" in issue for issue in validate_manifest(cycle)), "prerequisite cycle accepted")
        legacy = {"dependencies": {"one": {"depends_on": ["two"]}, "two": {}}}
        ensure(any("depends_on" in issue for issue in validate_manifest(legacy)), "legacy dependency key accepted")

    def test_install_preflight_is_scoped_and_orders_prerequisites(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            (root / "selected").write_text("selected", encoding="utf-8")
            manifest = {
                "components": {
                    "selected": {"kind": "sync", "sync_roots": [{"source": "selected"}]},
                    "unrelated": {"kind": "sync", "sync_roots": [{"source": "missing"}]},
                },
                "dependencies": {
                    "tool": {"requires": ["prerequisite"]},
                    "prerequisite": {},
                    "unrelated": {},
                },
            }
            app = BootstrapApp(repo_root=root, home=root / "home", manifest=manifest, dry_run=True)
            probes: list[str] = []
            installs: list[str] = []
            installer_probes: list[str] = []
            app.platform.available_installers = lambda: installer_probes.append("called") or []
            app.is_dependency_present = lambda name, config: probes.append(name) or False
            app.install_dependency = lambda name: installs.append(name)
            app.sync_component = lambda name: None
            app.print_next_steps = lambda selected: None
            app.apply_install(components=["selected"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(probes == [], f"skip-dependency install probed dependencies: {probes}")
            ensure(installer_probes == [], f"component-only install probed package managers: {installer_probes}")
            app.apply_install(components=[], dependencies=["tool"], skip_dependency_install=False, deps_only=True)
            ensure(set(probes) == {"tool", "prerequisite"}, f"dependency preflight scope wrong: {probes}")
            ensure(installs == ["tool"], f"unexpected dependency installation: {installs}")
            try:
                app.apply_install(components=["unrelated"], dependencies=[], skip_dependency_install=True, deps_only=False)
            except Exception as error:
                ensure("missing" in str(error), f"selected missing component error unclear: {error}")
            else:
                raise AssertionError("selected missing component did not fail")
            manifest["dependencies"]["tool"]["requires"] = ["absent"]
            try:
                app.apply_install(components=[], dependencies=["tool"], skip_dependency_install=False, deps_only=True)
            except Exception as error:
                ensure("unknown dependency absent" in str(error), f"invalid prerequisite error unclear: {error}")
            else:
                raise AssertionError("unknown prerequisite did not fail")

            zsh_manifest = {
                "components": {"zsh": {"kind": "sync", "sync_roots": [{"source": "selected"}]}},
                "dependencies": {"antigen": {}, "unrelated": {}},
            }
            # An explicit install preflights the zsh component's implicit Antigen and installs it; a configuration-only
            # one (#171, 8.1) preflights no dependency and only checks Antigen is there, to name it when it is not.
            for skip, expected in ((False, ["antigen", "antigen"]), (True, ["antigen"])):
                zsh_app = BootstrapApp(repo_root=root, home=root / "home", manifest=zsh_manifest, dry_run=True)
                zsh_probes: list[str] = []
                zsh_app.is_dependency_present = lambda name, config, probes=zsh_probes: probes.append(name) or True
                zsh_app.sync_component = lambda name: None
                zsh_app.clear_zsh_runtime_artifacts = lambda: None
                zsh_app.ensure_local_templates = lambda selected: None
                zsh_app.print_next_steps = lambda selected: None
                zsh_app.apply_install(components=["zsh"], dependencies=[], skip_dependency_install=skip, deps_only=False)
                ensure(zsh_probes == expected, f"zsh implicit Antigen preflight changed (skip={skip}): {zsh_probes}")

    def test_a_prerequisite_is_installable_in_order(self) -> None:
        # A fixture pair: the manifest's last requires (worktrunk on git) left with both to the package lists (#171).
        root = Path(__file__).resolve().parents[2]
        config = {"dependencies": {"wt": {"requires": ["git"]}, "git": {}}}
        with tempfile.TemporaryDirectory() as raw:
            ui = BootstrapApp(repo_root=root, home=Path(raw), manifest=config, dry_run=True)
            ui.is_dependency_present = lambda name, dep: True
            item = next(item for item in ui.build_selection_items() if item["name"] == "wt")
            ensure("Depends on: git" in item["meta"], "dependency UI does not display requires")
            app = BootstrapApp(repo_root=root, home=Path(raw), manifest=config, dry_run=True)
            installed: list[str] = []
            app.is_dependency_present = lambda name, dep: False
            app.select_dependency_installer = lambda dep: ("default", {"method": "download-file"})
            app.run_dependency_installer = lambda name, installer, options: installed.append(name)
            app.install_dependency("wt")
            ensure(installed == ["git", "wt"], f"prerequisite installation order wrong: {installed}")

    def test_retired_opencode_and_fff_mcp_surfaces_are_absent(self) -> None:
        root = Path(__file__).resolve().parents[2]
        manifest_path = root / "installer/manifest.toml"
        manifest = load_manifest(manifest_path)
        manifest_text = manifest_path.read_text(encoding="utf-8").lower()
        ensure("opencode" not in manifest["components"], "OpenCode remains a bootstrap component")
        ensure("fff-mcp" not in manifest["dependencies"], "FFF MCP remains a bootstrap dependency")
        ensure("fff-mcp" not in manifest_text, "FFF MCP remains in the bootstrap manifest")
        ensure(not (root / "opencode").exists(), "retired OpenCode source tree remains")
        ensure(
            not (root / ".agents/skills/customize-opencode").exists(),
            "retired OpenCode customization skill remains",
        )
        editor = (root / "dotfiles/nvim/.config/nvim/lua/loomatic/plugins/editor.lua").read_text(encoding="utf-8")
        ensure("dmtrKovalenko/fff.nvim" in editor, "fff.nvim editor integration was removed")

    def test_hanging_probes_end_at_the_bound_and_count_as_absent(self) -> None:
        """A probe (the runner's probe=True: pacman -T's distro check; formerly the version probes of the pinned
        dependencies, retired with them, #171) reads /dev/null and stops at LOOMATIC_PROBE_TIMEOUT; the run goes on."""
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            tools = root / "bin"
            tools.mkdir()
            # The sleep has a unique duration, to find a leaked grandchild afterwards.
            sleeper = fake_command(tools, "sleeper", "sleep 31.731\necho 'tool 1.0.0'\n")
            reader = fake_command(tools, "reader", 'if read line; then echo "tool 1.0.0"; else exit 3; fi\n')
            good = fake_command(tools, "good", "echo 'tool 1.0.0'\n")
            app = BootstrapApp(repo_root=root, home=root / "home", manifest={"components": {}}, dry_run=False)

            def check(command: Path) -> tuple[bool, float, str]:
                output = io.StringIO()
                started = time.monotonic()
                with contextlib.redirect_stdout(output):
                    result = app.runner.run([str(command), "--version"], capture_output=True, check=False, probe=True)
                passed = result.returncode == 0 and "tool 1.0.0" in result.stdout
                return passed, time.monotonic() - started, output.getvalue()

            with patch.dict(os.environ, {PROBE_TIMEOUT_ENV: "0.5"}), stdin_that_never_ends():
                passed, elapsed, output = check(sleeper)
                ensure(not passed, "a hanging probe counted as present")
                # The timeout result below proves the bound fired; a wall-clock lower bound races scheduler timing.
                ensure(elapsed < 10, f"the hanging probe did not end promptly: {elapsed:.2f}s")
                ensure(f"Probe timed out after 0.5s and counts as not present: {sleeper} --version" in output,
                       f"the timeout is not logged by name: {output!r}")
                passed, elapsed, output = check(reader)
                ensure(not passed and elapsed < 0.5 and "timed out" not in output,
                       f"a probe reading stdin did not get /dev/null: {passed}, {elapsed:.2f}s")
                passed, _, _ = check(good)
                ensure(passed, "the run did not go on to the next probe")
            leaked = subprocess.run(["pgrep", "-f", "sleep 31.731"], capture_output=True, text=True)
            ensure(not leaked.stdout.strip(), f"the timed-out probe left its child running: {leaked.stdout}")

    def test_installer_commands_are_not_bounded_by_the_probe_timeout(self) -> None:
        runner = Runner(dry_run=False)
        with patch.dict(os.environ, {PROBE_TIMEOUT_ENV: "0.2"}), contextlib.redirect_stdout(io.StringIO()):
            started = time.monotonic()
            result = runner.run(["sh", "-c", "sleep 0.6; echo installed"], capture_output=True)
            ensure(result.returncode == 0 and result.stdout == "installed\n" and time.monotonic() - started >= 0.6,
                   f"an installer command was cut: {result}")
            probe = runner.run(["sh", "-c", "sleep 5"], capture_output=True, check=False, probe=True)
            ensure(probe.returncode == PROBE_TIMED_OUT, f"the same command as a probe was not bounded: {probe}")



if __name__ == "__main__":
    unittest.main()

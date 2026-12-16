#!/usr/bin/env python3
"""Hermetic black-box tests for minimal bootstrap defaults (issue #25, phase B).

Covers default components and dependencies, the harness agent-checks toolbelt,
opt-in nvim/ssh markers and dependencies, the full alias and the toolkit component its former
alias and tools select ([retired.dependencies]),
existing-install preservation (install --yes, configuration only),
fresh-home dry-run selection, and overlay [selection] installation.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import bootstrap
from bootstrap import BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.overlay import OVERLAY_MANIFEST, SelectionCatalog, load_overlay
from bootstrap_manifest import validate_manifest
from bootstrap_platforms import BasePlatform, LinuxPlatform, MacOSPlatform
from gate_python import system_path
from loomatic_paths import INSTALL_RECORD

REPO = Path(__file__).resolve().parents[2]
MANIFEST_PATH = REPO / "installer/manifest.toml"

DEFAULT_COMPONENTS_WITH_REX = [
    "zsh", "rex", "mux", "codex", "pi", "claude", "antigravity",
    "engram-memory", "worktrunk", "herdr", "orchestration", "git",
]
DEFAULT_COMPONENTS_FALLBACK = [
    "zsh", "mux", "codex", "pi", "claude", "antigravity",
    "engram-memory", "worktrunk", "herdr", "orchestration", "git",
]

# The Herdr TUI and the Rex Linux server are the default herdr and rex components' package-list entries (#171).
DEFAULT_DEPENDENCIES_DARWIN = ["git", "zsh"]
DEFAULT_DEPENDENCIES_LINUX = ["git", "zsh"]
DEFAULT_DEPENDENCIES_FALLBACK = ["git", "zsh"]
DEFAULT_PACKAGE_ENTRIES = {"darwin": ["github:herdrdev/herdr"], "linux": ["github:herdrdev/herdr", "http:rex"]}

AGENT_SEARCH = ["ripgrep", "fd", "jq", "fzf", "gh"]
AGENT_SHELL = ["uv", "yq", "shellcheck", "shfmt", "actionlint", "ast-grep", "glab"]
AGENT_CHECKS = ["timeout", "yamllint"]
# Each harness brings its CLI: Pi's as a manifest dependency, the others' from installer/mise.toml (#171, 8a).
HARNESS_CLIS = {"pi": "pi-coding-agent"}
HARNESS_CLI_PACKAGES = {
    "claude": "aqua:anthropics/claude-code",
    "codex": "aqua:openai/codex",
    "antigravity": "http:antigravity-cli",
}

# The editor toolchain, ruff, the language servers and StyLua are nvim's package-list entries (test_package_lists.py);
# nvm is the Node the npm servers run on, uv runs uv-tools.toml.
NVIM_DEPENDENCIES = ["ripgrep", "fd", "uv", "nvm"]
# A few of nvim's package-list entries: an install that does not select nvim names none of them.
NVIM_PACKAGE_ENTRIES = ("npm:basedpyright", "github:JohnnyMorganz/StyLua", "marksman", "lua-language-server",
                        "tree-sitter-cli", "base-devel")
# nvim's package lists (#171, 8a): the editor toolchain, lazygit, the default language servers, StyLua and ruff.
NVIM_PACKAGES = {
    "brew": ["neovim", "tree-sitter-cli", "make", "unzip", "gnu-tar", "curl", "lazygit", "lua-language-server",
             "marksman", "mise"],
    "distro": ["neovim", "tree-sitter-cli", "base-devel", "make", "unzip", "tar", "curl", "lazygit",
               "lua-language-server", "marksman", "mise"],
    "mise": ["npm:vscode-langservers-extracted", "npm:typescript", "npm:typescript-language-server",
             "npm:basedpyright", "npm:bash-language-server", "npm:dockerfile-language-server-nodejs",
             "npm:@microsoft/compose-language-service", "npm:yaml-language-server", "github:tamasfe/taplo",
             "github:JohnnyMorganz/StyLua"],
    "uv": ["ruff"],
}
# The former toolkit alias's tools: the toolkit component carries them now, and each former name selects it.
TOOLKIT_FORMER = ["bat", "btop", "watch", "direnv", "tree", "pv", "gitleaks", "lazygit"]
# The editor toolchain and ruff left full for the nvim component, herdr for the herdr component
# ([retired.dependencies]).
FULL_DEPENDENCIES = [
    "git", "zsh", "curl",
    "ripgrep", "fd", "fzf", "jq", "timeout", "nvm", "gh",
    "yamllint", "playwright-cli",
    "uv", "yq", "shellcheck", "shfmt", "actionlint", "ast-grep", "glab",
]
# Former dependency names that select the nvim component now (and base and full, which also select the toolkit).
EDITOR_FORMER = ["nvim", "neovim", "tree-sitter", "c-compiler", "make", "unzip", "tar", "ruff"]


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def manifest() -> dict:
    return load_manifest(MANIFEST_PATH)


def platform_for(key: str) -> BasePlatform:
    if key == "darwin":
        platform: BasePlatform = MacOSPlatform()
        platform.key = "darwin"
        platform.installer_priority = ("brew",)
        return platform
    platform = LinuxPlatform()
    platform.key = key
    platform.installer_priority = ("apt-get", "dnf", "yay", "pacman", "brew")
    return platform


def clean_env(home: Path) -> dict[str, str]:
    env = {
        key: value
        for key, value in os.environ.items()
        if not key.startswith(("XDG_", "LOOMATIC_")) and key != "CODEX_HOME"
    }
    env.update(HOME=str(home), CLAUDE_CONFIG_DIR="", PATH=system_path())
    return env


def write_install_record(
    home: Path,
    *,
    commit: str,
    components: list[str],
    dependencies: list[str] | None = None,
) -> Path:
    path = home / INSTALL_RECORD
    path.parent.mkdir(parents=True, exist_ok=True)
    record = {
        "format": 1,
        "commit": commit,
        "components": list(components),
        "dependencies": list(dependencies or []),
    }
    path.write_text(json.dumps(record), encoding="utf-8")
    return path


def repo_head() -> str:
    return subprocess.run(
        ["git", "-C", str(REPO), "rev-parse", "HEAD"],
        capture_output=True,
        text=True,
        check=True,
    ).stdout.strip()


class MinimalDefaultsBootstrapTests(unittest.TestCase):
    def assertExactListMembers(self, actual: list[str], expected: list[str], label: str) -> None:
        self.assertIsInstance(actual, list, f"{label} must be a list, got {actual!r}")
        self.assertEqual(len(actual), len(set(actual)), f"{label} contains duplicates: {actual!r}")
        self.assertEqual(set(actual), set(expected), f"{label}: got {actual!r}, expected {expected!r}")

    def dry_run_selection(
        self,
        home: Path,
        *extra_args: str,
        platform_key: str | None = None,
    ) -> tuple[list[str], list[str], str]:
        synced: list[str] = []
        installed: list[str] = []
        output = io.StringIO()
        patches = [
            patch.dict(os.environ, clean_env(home), clear=True),
            patch.object(
                BootstrapApp,
                "install_dependency",
                autospec=True,
                side_effect=lambda _self, name, *_a, **_k: installed.append(name),
            ),
            patch.object(
                BootstrapApp,
                "sync_component",
                autospec=True,
                side_effect=lambda _self, name: synced.append(name),
            ),
        ]
        if platform_key is not None:
            patches.append(
                patch("bootstrap_app.selection.detect_platform", side_effect=lambda: platform_for(platform_key))
            )
        with contextlib.ExitStack() as stack:
            for item in patches:
                stack.enter_context(item)
            stack.enter_context(contextlib.redirect_stdout(output))
            try:
                rc = bootstrap.main(["install", "--yes", "--dry-run", "--home", str(home), *extra_args])
            except BootstrapError as error:
                self.fail(f"bootstrap install --yes --dry-run failed: {error}")
        self.assertEqual(rc, 0, output.getvalue())
        return synced, installed, output.getvalue()

    def run_cli_install_skip_deps(self, home: Path, *extra_args: str) -> subprocess.CompletedProcess[str]:
        antigen = home / ".antigen/antigen.zsh"
        antigen.parent.mkdir(parents=True, exist_ok=True)
        if not antigen.exists():
            antigen.write_text("# fixture\n", encoding="utf-8")
        return subprocess.run(
            [
                sys.executable,
                str(REPO / "installer/sync.py"),
                "install",
                "--yes",
                "--skip-dependency-install",
                "--home",
                str(home),
                *extra_args,
            ],
            capture_output=True,
            text=True,
            env=clean_env(home),
            timeout=120,
        )

    # Criterion 1
    def test_default_components_exclude_nvim_and_ssh(self) -> None:
        data = manifest()
        self.assertEqual(validate_manifest(data), [])
        defaults = data["defaults"]["components"]
        self.assertExactListMembers(defaults["darwin"], DEFAULT_COMPONENTS_WITH_REX, "defaults.components.darwin")
        self.assertExactListMembers(defaults["linux"], DEFAULT_COMPONENTS_WITH_REX, "defaults.components.linux")
        self.assertExactListMembers(defaults["default"], DEFAULT_COMPONENTS_FALLBACK, "defaults.components.default")
        for platform, names in defaults.items():
            self.assertNotIn("nvim", names, f"nvim must not be a default on {platform}")
            self.assertNotIn("ssh", names, f"ssh must not be a default on {platform}")
        self.assertIn("nvim", data["components"])
        self.assertIn("ssh", data["components"])
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw).resolve(), manifest=data, dry_run=True)
            for key, expected in (
                ("darwin", DEFAULT_COMPONENTS_WITH_REX),
                ("linux", DEFAULT_COMPONENTS_WITH_REX),
                ("other", DEFAULT_COMPONENTS_FALLBACK),
            ):
                app.platform = platform_for(key)
                self.assertExactListMembers(app.default_components(), expected, f"default_components({key})")

    # Criterion 2
    def test_default_dependencies_are_minimal_per_platform(self) -> None:
        data = manifest()
        defaults = data["defaults"]["dependencies"]
        self.assertExactListMembers(defaults["darwin"], DEFAULT_DEPENDENCIES_DARWIN, "defaults.dependencies.darwin")
        self.assertExactListMembers(defaults["default"], DEFAULT_DEPENDENCIES_FALLBACK, "defaults.dependencies.default")
        self.assertExactListMembers(defaults["linux"], DEFAULT_DEPENDENCIES_LINUX, "defaults.dependencies.linux")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw).resolve(), manifest=data, dry_run=True)
            for key, expected in (
                ("darwin", DEFAULT_DEPENDENCIES_DARWIN),
                ("linux", DEFAULT_DEPENDENCIES_LINUX),
                ("other", DEFAULT_DEPENDENCIES_FALLBACK),
            ):
                app.platform = platform_for(key)
                self.assertExactListMembers(app.default_dependencies(), expected, f"default_dependencies({key})")

    # Criterion 3
    def test_harnesses_bring_agent_checks_alias_alongside_toolbelt(self) -> None:
        data = manifest()
        aliases = data["aliases"]["dependencies"]
        self.assertIn("agent-checks", aliases, "agent-checks alias is missing from [aliases.dependencies]")
        self.assertExactListMembers(aliases["agent-checks"], AGENT_CHECKS, "aliases.dependencies.agent-checks")
        self.assertExactListMembers(aliases.get("agent-search", []), AGENT_SEARCH, "aliases.dependencies.agent-search")
        self.assertExactListMembers(aliases.get("agent-shell", []), AGENT_SHELL, "aliases.dependencies.agent-shell")
        for dep in AGENT_CHECKS:
            self.assertIn(dep, data["dependencies"])

        expected_toolbelt = [*AGENT_SEARCH, *AGENT_SHELL, *AGENT_CHECKS]
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=REPO, home=home, manifest=data, dry_run=True)
            self.assertExactListMembers(app.resolve_dependencies("agent-checks"), AGENT_CHECKS, "resolve agent-checks")
            for harness in [*HARNESS_CLIS, *HARNESS_CLI_PACKAGES]:
                deps = app.component_dependencies([harness])
                self.assertExactListMembers(
                    deps,
                    [*([HARNESS_CLIS[harness]] if harness in HARNESS_CLIS else []), "worktrunk", *expected_toolbelt],
                    f"component_dependencies([{harness}])",
                )
                if harness in HARNESS_CLI_PACKAGES:
                    self.assertEqual(app.package_selection([harness])["mise"], [HARNESS_CLI_PACKAGES[harness]], harness)
                installed: list[str] = []
                with patch.object(app, "install_dependency", side_effect=installed.append), \
                        patch.object(app, "install_package_lists"), \
                        patch.object(app, "sync_component"), \
                        patch.object(app, "install_pi_extensions"), \
                        patch.object(app, "doctor", return_value={"issues": []}), \
                        patch.object(app, "print_next_steps"), \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.apply_install(
                        components=[harness],
                        dependencies=[],
                        skip_dependency_install=False,
                        deps_only=False,
                    )
                self.assertTrue(
                    set(AGENT_CHECKS) <= set(installed),
                    f"{harness} install missed agent-checks {AGENT_CHECKS}: {installed}",
                )
                self.assertTrue(
                    set(expected_toolbelt) <= set(installed),
                    f"{harness} install missed toolbelt: {installed}",
                )

    # Moved unchanged from test_toolkit_bootstrap.py when the toolkit moved to the package lists (#171, 8a).
    def test_yamllint_is_a_standalone_pinned_uv_tool(self) -> None:
        data = manifest()
        config = data["dependencies"]["yamllint"]
        ensure(config["pinned_version"] == "1.38.0" and config["managed_only"] is True and config["requires"] == ["uv"],
               f"yamllint pin: {config}")
        ensure(config["installers"] == {"default": {"method": "uv-tool", "package": "yamllint==1.38.0", "python": "3.13",
                                                    "exclude_newer": "2026-01-14T00:00:00Z"}},
               f"yamllint installer: {config['installers']}")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw), manifest=data, dry_run=False)
            for output, exact in (("yamllint 1.38.0\n", True), ("yamllint 1.37.1\n", False)):
                with patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=0, stdout=output, stderr="")):
                    ensure(app.dependency_command_check_passes(config) == exact, f"yamllint probe for {output!r}")

    # Criterion 4
    def test_nvim_component_marker_and_dependencies(self) -> None:
        data = manifest()
        nvim = data["components"]["nvim"]
        self.assertEqual(
            nvim.get("installed_marker"),
            "~/.local/state/loomatic/nvim.installed",
            f"nvim installed_marker: {nvim.get('installed_marker')!r}",
        )
        self.assertExactListMembers(
            nvim.get("dependencies", []),
            NVIM_DEPENDENCIES,
            "components.nvim.dependencies",
        )
        for dep in NVIM_DEPENDENCIES:
            self.assertIn(dep, data["dependencies"], f"nvim dependency {dep} missing from [dependencies]")
        self.assertEqual(nvim.get("packages"), NVIM_PACKAGES)

        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            for key in ("darwin", "linux"):
                app = BootstrapApp(repo_root=REPO, home=root / f"probe-{key}", manifest=data, dry_run=True)
                app.platform = platform_for(key)
                self.assertExactListMembers(
                    app.component_dependencies(["nvim"]),
                    NVIM_DEPENDENCIES,
                    f"component_dependencies(['nvim']) on {key}",
                )

            dry_home = root / "dry-home"
            dry_home.mkdir()
            dry_app = BootstrapApp(repo_root=REPO, home=dry_home, manifest=data, dry_run=True)
            with contextlib.redirect_stdout(io.StringIO()):
                dry_app.apply_install(components=["nvim"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertFalse((dry_home / ".local/state/loomatic/nvim.installed").exists())

            real_home = root / "real-home"
            real_home.mkdir()
            real_app = BootstrapApp(repo_root=REPO, home=real_home, manifest=data, dry_run=False)
            with contextlib.redirect_stdout(io.StringIO()):
                real_app.apply_install(components=["nvim"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertTrue(
                (real_home / ".local/state/loomatic/nvim.installed").is_file(),
                "syncing nvim did not write ~/.local/state/loomatic/nvim.installed",
            )

    # Criterion 5
    def test_ssh_component_installed_marker(self) -> None:
        data = manifest()
        ssh = data["components"]["ssh"]
        self.assertEqual(
            ssh.get("installed_marker"),
            "~/.local/state/loomatic/ssh.installed",
            f"ssh installed_marker: {ssh.get('installed_marker')!r}",
        )
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            dry_home = root / "dry-home"
            dry_home.mkdir()
            dry_app = BootstrapApp(repo_root=REPO, home=dry_home, manifest=data, dry_run=True)
            with contextlib.redirect_stdout(io.StringIO()):
                dry_app.apply_install(components=["ssh"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertFalse((dry_home / ".local/state/loomatic/ssh.installed").exists())

            real_home = root / "real-home"
            real_home.mkdir()
            real_app = BootstrapApp(repo_root=REPO, home=real_home, manifest=data, dry_run=False)
            with contextlib.redirect_stdout(io.StringIO()):
                real_app.apply_install(components=["ssh"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertTrue(
                (real_home / ".local/state/loomatic/ssh.installed").is_file(),
                "syncing ssh did not write ~/.local/state/loomatic/ssh.installed",
            )

    # Criterion 6
    def test_the_former_toolkit_alias_and_tools_select_the_toolkit_component(self) -> None:
        data = manifest()
        self.assertNotIn("toolkit", data["aliases"]["dependencies"])
        toolkit = data["components"].get("toolkit", {})
        self.assertEqual(toolkit.get("kind"), "dependencies")
        self.assertEqual(toolkit.get("adopts_dependencies"), TOOLKIT_FORMER)
        for platform, defaults in data["defaults"]["components"].items():
            self.assertNotIn("toolkit", defaults, f"toolkit is a default component on {platform}")
        for name in ("toolkit", *TOOLKIT_FORMER):
            self.assertNotIn(name, data["dependencies"])
            self.assertEqual(data.get("retired", {}).get("dependencies", {}).get(name), ["toolkit"], name)
        for name in ("base", "full"):
            self.assertNotIn(name, data["dependencies"])
            # base and full also named herdr, now the herdr component's, and the editor toolchain, now nvim's.
            self.assertEqual(data.get("retired", {}).get("dependencies", {}).get(name), ["herdr", "nvim", "toolkit"],
                             name)
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw).resolve(), manifest=data, dry_run=True)
            errors = io.StringIO()
            with contextlib.redirect_stderr(errors):
                self.assertEqual(app.resolve_dependencies("toolkit,bat"), [])
            self.assertEqual(app.retired_dependency_components, ["toolkit"])
            self.assertIn("--dependencies: 'toolkit' is no longer a dependency: the package lists install it with the "
                          "component toolkit", errors.getvalue())

    def test_the_former_editor_names_select_the_nvim_component(self) -> None:
        # The editor toolchain and ruff moved to nvim's package lists (#171, 8a): the former nvim alias and each former
        # dependency name select the nvim component, with one deprecation line each; none is a dependency any more.
        data = manifest()
        self.assertNotIn("nvim", data["aliases"]["dependencies"])
        for name in EDITOR_FORMER:
            self.assertNotIn(name, data["dependencies"])
            self.assertEqual(data.get("retired", {}).get("dependencies", {}).get(name), ["nvim"], name)
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw).resolve(), manifest=data, dry_run=True)
            errors = io.StringIO()
            with contextlib.redirect_stderr(errors):
                self.assertEqual(app.resolve_dependencies(",".join(EDITOR_FORMER)), [])
            self.assertEqual(app.retired_dependency_components, ["nvim"])
            notices = errors.getvalue().splitlines()
            self.assertEqual([line.split("'")[1] for line in notices], EDITOR_FORMER, notices)
            self.assertIn("--dependencies: 'neovim' is no longer a dependency: the package lists install it with the "
                          "component nvim", errors.getvalue())

    # Criterion 7
    def test_full_alias_keeps_pre_phase_b_contents_as_defaults_shrink(self) -> None:
        data = manifest()
        aliases = data["aliases"]["dependencies"]
        self.assertIn("full", aliases, "full alias is missing from [aliases.dependencies]")
        self.assertExactListMembers(aliases["full"], FULL_DEPENDENCIES, "aliases.dependencies.full")
        self.assertIn("playwright-cli", aliases["full"])
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=REPO, home=Path(raw).resolve(), manifest=data, dry_run=True)
            self.assertExactListMembers(app.resolve_dependencies("full"), FULL_DEPENDENCIES, "resolve full")
        # While defaults shrink and opt-in aliases/components take over, full keeps the whole pre-Phase-B set.
        darwin_defaults = data["defaults"]["dependencies"]["darwin"]
        self.assertExactListMembers(darwin_defaults, DEFAULT_DEPENDENCIES_DARWIN, "defaults.dependencies.darwin")
        full_set = set(aliases["full"])
        self.assertLess(set(darwin_defaults), full_set)
        # The toolkit's tools left full for the toolkit component, herdr for the herdr component and the editor
        # toolchain and ruff for the nvim component; full now also selects all three.
        self.assertEqual(data.get("retired", {}).get("dependencies", {}).get("full"), ["herdr", "nvim", "toolkit"])
        self.assertTrue(set(aliases.get("agent-checks", [])) <= full_set and bool(aliases.get("agent-checks")))
        nvim_deps = data["components"]["nvim"].get("dependencies", [])
        self.assertTrue(set(nvim_deps) <= full_set and bool(nvim_deps))

    # Criterion 8 (install --yes)
    def test_existing_install_keeps_recorded_nvim_only_on_install_yes(self) -> None:
        head = repo_head()
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            home.mkdir()
            write_install_record(home, commit=head, components=["zsh", "nvim"], dependencies=["git"])

            synced, deps, _ = self.dry_run_selection(home)
            self.assertIn("nvim", synced, "recorded nvim was dropped by install --yes")
            self.assertNotIn("ssh", synced, "unrecorded ssh was selected by install --yes")
            self.assertTrue(
                set(NVIM_DEPENDENCIES) <= set(deps),
                f"recorded nvim did not bring its dependencies on install --yes: {set(NVIM_DEPENDENCIES) - set(deps)}",
            )

            result = self.run_cli_install_skip_deps(home)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
            self.assertTrue((home / ".config/nvim/init.lua").is_file(), "nvim was not synced")
            self.assertTrue((home / ".local/state/loomatic/nvim.installed").is_file(), "nvim marker was not written")
            self.assertFalse((home / ".ssh/config").exists(), "unrecorded ssh was synced")
            self.assertFalse((home / ".local/state/loomatic/ssh.installed").exists(), "ssh marker written without ssh")
            record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
            self.assertIn("nvim", record["components"])
            self.assertNotIn("ssh", record["components"])
            self.assertNotIn("overlay", record)

    def test_existing_install_keeps_recorded_ssh_only_on_install_yes(self) -> None:
        head = repo_head()
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            home.mkdir()
            write_install_record(home, commit=head, components=["zsh", "ssh"], dependencies=["git"])

            synced, deps, output = self.dry_run_selection(home)
            self.assertIn("ssh", synced, "recorded ssh was dropped by install --yes")
            self.assertNotIn("nvim", synced, "unrecorded nvim was selected by install --yes")
            self.assertFalse(
                {"neovim", "ruff", "lazygit"} & set(deps),
                f"unrecorded nvim dependencies were selected: {set(deps)}",
            )
            self.assertFalse([entry for entry in NVIM_PACKAGE_ENTRIES if entry in output],
                             "nvim's language servers selected without nvim")

            result = self.run_cli_install_skip_deps(home)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
            self.assertTrue((home / ".ssh/config").is_file(), "ssh was not synced")
            self.assertTrue((home / ".local/state/loomatic/ssh.installed").is_file(), "ssh marker was not written")
            self.assertFalse((home / ".config/nvim").exists(), "unrecorded nvim was synced")
            self.assertFalse((home / ".local/state/loomatic/nvim.installed").exists(), "nvim marker written without nvim")
            record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
            self.assertIn("ssh", record["components"])
            self.assertNotIn("nvim", record["components"])
            self.assertNotIn("overlay", record)

    def test_existing_install_keeps_recorded_nvim_and_ssh_together_on_install_yes(self) -> None:
        head = repo_head()
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            home.mkdir()
            write_install_record(home, commit=head, components=["zsh", "nvim", "ssh"], dependencies=["git"])

            result = self.run_cli_install_skip_deps(home)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
            self.assertTrue((home / ".config/nvim/init.lua").is_file(), "nvim was not synced")
            self.assertTrue((home / ".ssh/config").is_file(), "ssh was not synced")
            self.assertTrue((home / ".local/state/loomatic/nvim.installed").is_file(), "nvim marker was not written")
            self.assertTrue((home / ".local/state/loomatic/ssh.installed").is_file(), "ssh marker was not written")
            record = json.loads((home / INSTALL_RECORD).read_text(encoding="utf-8"))
            self.assertIn("nvim", record["components"])
            self.assertIn("ssh", record["components"])
            self.assertNotIn("overlay", record)

    # Criterion 9
    def test_fresh_home_install_dry_run_selects_minimal_defaults_and_toolbelts(self) -> None:
        expected_toolbelts = set(AGENT_SEARCH) | set(AGENT_SHELL) | set(AGENT_CHECKS)
        for key, expected_core_deps in (
            ("darwin", DEFAULT_DEPENDENCIES_DARWIN),
            ("linux", DEFAULT_DEPENDENCIES_LINUX),
        ):
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve() / "home"
                home.mkdir()
                synced, deps, output = self.dry_run_selection(home, platform_key=key)

                self.assertEqual(list(home.iterdir()), [], f"dry-run on {key} wrote into the fresh home")
                self.assertNotIn("nvim", synced, f"fresh home on {key} selected nvim")
                self.assertNotIn("ssh", synced, f"fresh home on {key} selected ssh")
                self.assertExactListMembers(synced, DEFAULT_COMPONENTS_WITH_REX, f"fresh home components on {key}")

                dep_set = set(deps)
                forbidden = set(NVIM_DEPENDENCIES) - set(AGENT_SEARCH) - set(AGENT_SHELL)  # nvm
                self.assertFalse(
                    forbidden & dep_set,
                    f"fresh home on {key} selected excluded dependencies: {sorted(forbidden & dep_set)}",
                )
                # The default herdr (and, on Linux, rex) components' package step: the Herdr TUI and the Rex server.
                defaults_line = next((line for line in output.splitlines() if "mise install --locked" in line), "")
                self.assertEqual([entry for entry in ("github:herdrdev/herdr", "http:rex") if entry in defaults_line],
                                 DEFAULT_PACKAGE_ENTRIES[key], f"fresh home package entries on {key}: {defaults_line}")
                lsp_selected = [entry for entry in NVIM_PACKAGE_ENTRIES if entry in output]
                self.assertEqual(lsp_selected, [], f"fresh home on {key} selected language servers: {lsp_selected}")

                self.assertTrue(
                    set(expected_core_deps) <= dep_set,
                    f"fresh home on {key} missed core deps: {set(expected_core_deps) - dep_set}",
                )
                self.assertTrue(
                    expected_toolbelts <= dep_set,
                    f"fresh home on {key} missed toolbelt deps: {expected_toolbelts - dep_set}",
                )
                self.assertTrue(
                    set(HARNESS_CLIS.values()) <= dep_set,
                    f"fresh home on {key} missed harness CLIs: {set(HARNESS_CLIS.values()) - dep_set}",
                )
                missed = [entry for entry in HARNESS_CLI_PACKAGES.values() if entry not in output]
                self.assertEqual(missed, [], f"fresh home on {key} missed the harness CLIs' package-list entries")

    # Criterion 10 (overlay with nvim, ssh, toolkit)
    def test_overlay_selection_installs_nvim_ssh_and_the_former_toolkit_alias(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            overlay = root / "overlay"
            overlay.mkdir()
            (overlay / OVERLAY_MANIFEST).write_text(
                'format = 1\n[selection]\ncomponents = ["nvim", "ssh"]\ndependencies = ["toolkit"]\n',
                encoding="utf-8",
            )
            dry_home = root / "dry-home"
            dry_home.mkdir()
            try:
                plan = load_overlay(overlay, dry_home, env={}, catalog=SelectionCatalog.of(data))
            except BootstrapError as error:
                self.fail(f"overlay [selection] naming nvim, ssh and toolkit was rejected: {error}")
            # The former alias selects the toolkit component, which carries its tools now (kept apart from the
            # components the overlay lists: a command-line list leaves it out).
            self.assertEqual((plan.selection.components, plan.selection.retired_components),
                             (("nvim", "ssh"), ("toolkit",)))
            self.assertEqual(plan.selection.dependencies, ())
            self.assertEqual(len(plan.selection.deprecations), 1, plan.selection.deprecations)

            synced, deps, _ = self.dry_run_selection(dry_home, "--overlay", str(overlay))
            self.assertIn("nvim", synced)
            self.assertIn("ssh", synced)
            self.assertIn("toolkit", synced)
            self.assertTrue(
                set(NVIM_DEPENDENCIES) <= set(deps),
                f"overlay nvim component deps missing: {set(NVIM_DEPENDENCIES) - set(deps)}",
            )
            self.assertNotIn("playwright-cli", deps)

            real_home = root / "real-home"
            real_home.mkdir()
            result = self.run_cli_install_skip_deps(real_home, "--overlay", str(overlay))
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
            self.assertTrue((real_home / ".config/nvim/init.lua").is_file(), "overlay nvim was not installed")
            self.assertTrue((real_home / ".ssh/config").is_file(), "overlay ssh was not installed")
            self.assertTrue((real_home / ".local/state/loomatic/nvim.installed").is_file(), "nvim marker missing")
            self.assertTrue((real_home / ".local/state/loomatic/ssh.installed").is_file(), "ssh marker missing")
            record = json.loads((real_home / INSTALL_RECORD).read_text(encoding="utf-8"))
            self.assertIn("nvim", record["components"])
            self.assertIn("ssh", record["components"])
            self.assertEqual(record["overlay"], {"path": str(overlay)})

    # Criterion 10 (overlay with nvim, ssh, full)
    def test_overlay_selection_installs_nvim_ssh_and_full_alias(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            overlay = root / "overlay"
            overlay.mkdir()
            (overlay / OVERLAY_MANIFEST).write_text(
                'format = 1\n[selection]\ncomponents = ["nvim", "ssh"]\ndependencies = ["full"]\n',
                encoding="utf-8",
            )
            home = root / "home"
            home.mkdir()
            plan = load_overlay(overlay, home, env={}, catalog=SelectionCatalog.of(data))
            # full keeps its members and also selects the herdr and toolkit components, its former tools' carriers.
            self.assertEqual((plan.selection.components, plan.selection.retired_components),
                             (("nvim", "ssh"), ("herdr", "nvim", "toolkit")))
            self.assertExactListMembers(list(plan.selection.dependencies), FULL_DEPENDENCIES, "overlay full")

            # Confirm the overlay actually adds nvim, ssh, and the non-default full tools over minimal defaults.
            app = BootstrapApp(repo_root=REPO, home=home, manifest=data, dry_run=True)
            with contextlib.redirect_stdout(io.StringIO()):
                app.set_overlay(overlay, None)
                base_components = app.resolve_components(None)
                base_dependencies = app.resolve_dependencies(None)
                added_components, added_dependencies = app.add_overlay_selection(
                    base_components,
                    base_dependencies,
                    components_given=False,
                    dependencies_given=False,
                )
            self.assertNotIn("nvim", base_components)
            self.assertNotIn("ssh", base_components)
            self.assertIn("nvim", added_components)
            self.assertIn("ssh", added_components)
            self.assertIn("toolkit", added_components)
            newly_added_deps = set(added_dependencies) - set(base_dependencies)
            self.assertTrue(
                {"curl", "nvm", "playwright-cli"}
                <= newly_added_deps,
                f"full alias did not add expected non-default tools: {sorted(newly_added_deps)}",
            )

            synced, deps, _ = self.dry_run_selection(home, "--overlay", str(overlay))
            self.assertIn("nvim", synced)
            self.assertIn("ssh", synced)
            self.assertTrue(
                set(FULL_DEPENDENCIES) <= set(deps),
                f"overlay full deps missing: {set(FULL_DEPENDENCIES) - set(deps)}",
            )


if __name__ == "__main__":
    unittest.main()

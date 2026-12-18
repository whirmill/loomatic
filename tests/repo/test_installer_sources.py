#!/usr/bin/env python3
"""The real trees the installer installs from (moved from installer/tests by #228, stage 17): the installer's own
suites run on a fixture repository (installer/tests/fixture_tree.py), so what they asserted about the checkout's real
dotfiles, skills, contracts, tools and Pi packages is checked here, by pr-gate, on every pull request. Each class
names the suite it came from; the assertions are unchanged. Hermetic: temporary homes only."""
from __future__ import annotations

import ast
import contextlib
import importlib.util
import io
import json
import os
import pwd
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import ModuleType
from unittest import mock

import antigravity_config
import gate_python
import skill_selection
from bootstrap import CUSTOM_KINDS, BootstrapApp, load_manifest
from bootstrap_platforms.macos import MacOSPlatform
from go_build import go_modules_cached
from harness_config import HOOK_PYTHON
from pi_config import load_settings, merge_settings, source_roots

REPO = Path(__file__).resolve().parents[2]
WORKFLOWS = REPO / ".github/workflows"
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
BASELINE = load_settings(REPO / "dotfiles/pi/.pi/agent/settings.json")


def load_installer_suite(name: str) -> ModuleType:
    """An installer suite's module, for the checks moved out of it that install the checkout's real trees: loaded
    from its file under a private name, so installer/tests never enters sys.path (its modules share basenames with
    tests/repo's, as test_python_hygiene does)."""
    spec = importlib.util.spec_from_file_location(f"installer_suite_{name}", REPO / "installer/tests" / f"{name}.py")
    assert spec is not None and spec.loader is not None, name
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


_PIN = load_installer_suite("test_bootstrap_python_pin")
LOCAL_BIN, BootstrapPinBase = _PIN.LOCAL_BIN, _PIN.BootstrapPinBase
find_real_python_binary, repository_launcher = _PIN.find_real_python_binary, _PIN.repository_launcher


GO_PIN = str(tomllib.loads((REPO / "installer/mise.toml").read_text(encoding="utf-8"))["tools"]["go"])


def pinned_go_toolchain() -> tuple[Path, Path] | None:
    """The machine's Go at installer/mise.toml's pin (the go on PATH, as setup-go puts it, else mise's install under
    the user's real home) as (GOROOT, its module cache), read with the user's real home (the test kit's HOME is a
    temporary one); None when the machine has no Go of the pin."""
    real_home = Path(pwd.getpwuid(os.getuid()).pw_dir)
    candidates = [shutil.which("go"), str(real_home / f".local/share/mise/installs/go/{GO_PIN}/bin/go")]
    env = {**os.environ, "HOME": str(real_home), "GOTOOLCHAIN": "local"}
    for go in candidates:
        if not go or not os.access(go, os.X_OK):
            continue
        try:
            result = subprocess.run([go, "env", "GOROOT", "GOVERSION", "GOMODCACHE"], capture_output=True, text=True,
                                    env=env, timeout=60, check=False)
        except (OSError, subprocess.TimeoutExpired):
            continue
        lines = result.stdout.splitlines()
        if result.returncode == 0 and len(lines) == 3 and lines[1] == f"go{GO_PIN}":
            return Path(lines[0]), Path(lines[2])
    return None


def provide_pinned_go(home: Path, scratch: Path, toolchain: tuple[Path, Path]) -> dict[str, str]:
    """Put the machine's Go of the pin where the installer resolves it for a --home other than the user's
    (<home>/.local/share/mise/installs/go/<pin>, as nightly's verify job does) and return the environment its builds
    need: the machine's module cache (the configuration-only sync builds offline from it) and a build cache in scratch."""
    goroot, module_cache = toolchain
    installs = home / ".local/share/mise/installs/go"
    installs.mkdir(parents=True, exist_ok=True)
    (installs / GO_PIN).symlink_to(goroot)
    return {"GOMODCACHE": str(module_cache), "GOCACHE": str(scratch / "go-build")}


def active_lines(path: Path) -> list[str]:
    return [line.strip() for line in path.read_text(encoding="utf-8").splitlines()
            if line.strip() and not line.lstrip().startswith("#")]


class SshSourcesTests(unittest.TestCase):
    """From installer/tests/test_ssh_bootstrap.py: the real SSH baseline forces no SSH agent on any host."""

    TEMPLATE = "ssh/.ssh/config.macos.example"  # the macOS template earlier installs copied (Linux got an empty file)

    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        # Resolved: macOS temporary directories sit behind the /var link.
        self.home = Path(self._tmp.name).resolve() / "home"
        self.home.mkdir()

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def install(self, platform: object) -> tuple[BootstrapApp, str]:
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=load_manifest(REPO / "installer/manifest.toml"),
                           dry_run=False)
        app.platform = platform  # type: ignore[assignment]
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            app.apply_install(components=["ssh"], dependencies=[], skip_dependency_install=True, deps_only=False)
        return app, output.getvalue()

    def test_templates_force_no_agent_and_no_personal_alias(self) -> None:
        hosts = {"dotfiles/ssh/.ssh/config": {"*"}, "dotfiles/ssh/.ssh/config.local.example": {"example-ec2"}}
        for relative, expected in hosts.items():
            with self.subTest(relative):
                lines = active_lines(REPO / relative)
                self.assertFalse([line for line in lines if line.lower().startswith("identityagent")
                                  and line.split(None, 1)[1].strip('"').lower() != "none"], lines)
                self.assertFalse([line for line in lines if "1password" in line.lower()], lines)
                named = {host for line in lines if line.lower().startswith("host ") for host in line.split()[1:]}
                self.assertEqual(named, expected)
        self.assertFalse((REPO / self.TEMPLATE).exists())

    @unittest.skipUnless(shutil.which("ssh"), "needs OpenSSH")
    def test_installed_config_uses_no_agent_override(self) -> None:
        self.install(MacOSPlatform())
        config = self.home / ".ssh/config"
        text = config.read_text(encoding="utf-8").replace("~/.ssh/", f"{self.home / '.ssh'}/")
        config.write_text(text, encoding="utf-8")
        for host in ("github.com", "example.org"):
            with self.subTest(host=host):
                output = subprocess.run(["ssh", "-G", "-F", str(config), host], env=os.environ | {"HOME": str(self.home)},
                                        check=True, capture_output=True, text=True).stdout
                values = dict(line.split(" ", 1) for line in output.splitlines() if " " in line)
                self.assertNotIn("identityagent", values)
                self.assertEqual(values.get("hostname"), host)


class ManagedConfigSourcesTests(unittest.TestCase):
    """From installer/tests/test_install_selection.py (test_the_managed_configs_keep_their_guards): the opt-in Posting
    and Harlequin configs keep their secret and privacy guards. A security guard runs on the real files: the installer's
    unit installs from a fixture copy of them and no longer runs on a dotfiles change."""

    POSTING = "dotfiles/posting/.config/posting/config.yaml"
    HARLEQUIN = "dotfiles/harlequin/.config/harlequin/config.toml"

    def check_guards(self, repo: Path) -> None:
        posting = (repo / self.POSTING).read_text()
        for line in ("theme: dracula", "use_host_environment: false", "hide_secrets_in_value_preview: true"):
            self.assertIn(line, posting)
        text = (repo / self.HARLEQUIN).read_text()
        self.assertEqual(tomllib.loads(text), {"default_profile": "local", "profiles": {
            "local": {"adapter": "postgres", "host": "127.0.0.1", "theme": "dracula"}}})
        # The exact table above admits no user, password, passfile or conn_str key; no URL hides in a comment either.
        self.assertNotIn("://", text)

    def test_the_managed_configs_keep_their_guards(self) -> None:
        self.check_guards(REPO)

    def test_a_planted_leak_in_a_copy_of_the_real_configs_fails_the_guards(self) -> None:
        # The guard bites on the real files' content: each leak planted in a scratch copy of them fails it.
        plants = {
            "posting secret preview": (self.POSTING, "hide_secrets_in_value_preview: true",
                                       "hide_secrets_in_value_preview: false"),
            "posting host environment": (self.POSTING, "use_host_environment: false", "use_host_environment: true"),
            "harlequin password": (self.HARLEQUIN, 'host = "127.0.0.1"', 'host = "127.0.0.1"\npassword = "hunter2"'),
            "harlequin URL comment": (self.HARLEQUIN, 'host = "127.0.0.1"',
                                      'host = "127.0.0.1"\n# postgres://user:secret@db.example/app'),
        }
        with tempfile.TemporaryDirectory() as raw:
            copy = Path(raw)
            for relative in (self.POSTING, self.HARLEQUIN):
                (copy / relative).parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(REPO / relative, copy / relative)
            self.check_guards(copy)  # the unchanged copy passes
            for name, (relative, line, planted) in plants.items():
                original = (copy / relative).read_text()
                self.assertIn(line, original, name)
                (copy / relative).write_text(original.replace(line, planted, 1))
                with self.subTest(name), self.assertRaises(AssertionError):
                    self.check_guards(copy)
                (copy / relative).write_text(original)


class RetiredSurfacesTests(unittest.TestCase):
    """From installer/tests/test_bootstrap_manifest.py (test_retired_opencode_and_fff_mcp_surfaces_are_absent): the
    retired OpenCode trees stay gone and the fff.nvim editor integration stays (the manifest's part stayed there)."""

    def test_retired_opencode_trees_are_absent_and_fff_nvim_stays(self) -> None:
        self.assertFalse((REPO / "opencode").exists(), "retired OpenCode source tree remains")
        self.assertFalse((REPO / ".agents/skills/customize-opencode").exists(),
                         "retired OpenCode customization skill remains")
        editor = (REPO / "dotfiles/nvim/.config/nvim/lua/loomatic/plugins/editor.lua").read_text(encoding="utf-8")
        self.assertIn("dmtrKovalenko/fff.nvim", editor, "fff.nvim editor integration was removed")


class SyncEntrySourcesTests(unittest.TestCase):
    """From installer/tests/test_sync_entry.py: the checkout around installer/sync.py (the retired forwarding stubs,
    the Node probes' imports of the Pi test kit, the forge policy's post-merge command)."""

    # The files that may still name the removed stubs (#171 review): the docs' history of their retirement and the
    # frozen hook lines earlier installs wrote (fixtures the first sync must replace). Anything else is a live
    # reference: a command that no longer exists.
    RETIRED_STUB = re.compile(r"scripts/(bootstrap|render_contracts)\.py")
    STUB_HISTORY = {
        "docs/bootstrap.md": "one-release forwarding stubs|removed `scripts/bootstrap.py` stub",
        "installer/tests/hook_fixtures.py": "",
        "installer/internal/hconfig/hookfixtures_test.go": "",  # the Go port of hook_fixtures.py
        "installer/internal/hconfig/python_hygiene_upgrade_test.go": "",  # the Go port of test_python_hygiene.py
        "installer/tests/test_python_hygiene.py": "",
        "installer/tests/test_sync_entry.py": "",
        "tests/repo/compare_staged_homes.py": "",
        "tests/repo/test_installer_sources.py": "",  # this table
    }

    def test_nothing_runs_the_removed_forwarding_stubs(self) -> None:
        found = subprocess.run(["git", "grep", "-n", "-E", self.RETIRED_STUB.pattern], cwd=REPO, capture_output=True,
                               text=True, check=False)
        self.assertIn(found.returncode, (0, 1), found.stderr)
        live = []
        for line in found.stdout.splitlines():
            path, _, text = line.partition(":")
            history = self.STUB_HISTORY.get(path)
            if history is None or (history and not re.search(history, text.partition(":")[2])):
                live.append(line)
        self.assertEqual(live, [], "a live reference to a removed forwarding stub: name installer/sync.py")

    def test_the_pi_sdk_probes_import_files_that_exist(self) -> None:
        # The Node probes left scripts/ for installer/checks (#174): each relative import (the Pi test kit's
        # pi_sdk.mjs and lane_markers.mjs) still names a file, and each repository root they derive is the checkout.
        probes = sorted((REPO / "installer/checks").glob("check_*.mjs"))
        # Seven when they moved (#174); check_vast_llm.mjs and check_colab_llm.mjs are one probe since #227.
        self.assertGreaterEqual(len(probes), 6, probes)
        for probe in probes:
            with self.subTest(probe=probe.name):
                text = probe.read_text()
                imports = re.findall(r"""from\s+['"](\.{1,2}/[^'"]+)['"]""", text)
                self.assertTrue(imports, "no relative import")
                for relative in imports:
                    self.assertTrue((probe.parent / relative).resolve().is_file(), relative)
                for relative in re.findall(r"""new URL\(\s*['"](\.{1,2}/[^'"]*)['"]\s*,\s*import\.meta\.url""", text):
                    self.assertEqual((probe.parent / relative).resolve(), REPO, relative)
                for relative in re.findall(r"""fileURLToPath\(import\.meta\.url\)\),\s*['"](\.\.[^'"]*)['"]\)""", text):
                    self.assertEqual((probe.parent / relative).resolve(), REPO, relative)

    def test_the_policy_post_merge_is_the_configuration_only_sync(self) -> None:
        # From 8.1 (#171) forge-task finish runs the configuration-only sync: the recorded-Python prefix stays. The
        # command is the one installer/tests/test_sync_entry.py runs (its POST_MERGE).
        suite = ast.parse((REPO / "installer/tests/test_sync_entry.py").read_text())
        [expected] = [ast.literal_eval(node.value) for node in suite.body if isinstance(node, ast.Assign)
                      and [getattr(target, "id", None) for target in node.targets] == ["POST_MERGE"]]
        command = tomllib.loads((REPO / ".agents/forge.toml").read_text())["post_merge"]["command"]
        self.assertEqual(command, expected)


class PythonPinSourcesTests(unittest.TestCase):
    """From installer/tests/test_bootstrap_python_pin.py (PinContractTests): every workflow reads the pin."""

    def test_ci_workflows_read_python_version_pin_instead_of_hardcoding(self) -> None:
        # Whichever workflows exist: each `uv python install` and `uv sync` step reads the pin.
        workflows = sorted(path for pattern in ("*.yml", "*.yaml") for path in WORKFLOWS.glob(pattern))
        self.assertTrue(workflows, f"Expected at least one workflow in {WORKFLOWS}")
        install_lines: list[tuple[str, int, str]] = []
        sync_lines: list[tuple[str, int, str]] = []
        for workflow in workflows:
            for lineno, raw in enumerate(workflow.read_text(encoding="utf-8").splitlines(), start=1):
                stripped = raw.strip()
                if stripped.startswith("#"):
                    continue
                code = stripped.split("#", 1)[0]
                if re.search(r"\buv\s+python\s+install\b", code):
                    install_lines.append((workflow.name, lineno, code))
                if re.search(r"\buv\s+sync\b", code):
                    sync_lines.append((workflow.name, lineno, code))
        self.assertTrue(install_lines, f"Expected at least one `uv python install` step in {WORKFLOWS}")
        for name, lineno, code in install_lines:
            self.assertIsNone(
                re.search(r"\b3\.\d+(?:\.\d+)?\b", code),
                f"{name}:{lineno} still hardcodes a Python version in `uv python install`: {code!r}",
            )
        for name, lineno, code in sync_lines:
            self.assertIsNone(
                re.search(r"(?:--python|-p)(?:=|\s+)3\.\d+(?:\.\d+)?\b", code),
                f"{name}:{lineno} still hardcodes a Python version in `uv sync`: {code!r}",
            )


class ManifestLauncherTests(BootstrapPinBase):
    """From installer/tests/test_bootstrap_python_pin.py. The checkout's own tree, read from its manifest: every launcher it installs into ~/.local/bin runs on the
    hooks' Python."""

    def manifest_launchers(self) -> tuple[list[str], dict[str, Path | None], list[str]]:
        """The components installing a launcher into ~/.local/bin on this platform, each launcher's name with its
        repository source (None for a custom kind's, whose source the manifest does not name), and the names of the
        Go commands go sync roots build there (binaries: no launcher, no shebang)."""
        manifest = load_manifest(REPO / skill_selection.MANIFEST)
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=manifest, dry_run=True)
        components: list[str] = []
        launchers: dict[str, Path | None] = {}
        go_commands: list[str] = []
        for name, config in manifest["components"].items():
            # A go sync root, of any kind (a dependencies or custom component's too, #308): a Go command.
            go_roots = [root["target"] for root in app.sync_roots_for_platform(config)
                        if root.get("type") == "go" and root["target"].startswith(LOCAL_BIN)]
            go_commands.extend(target[len(LOCAL_BIN):] for target in go_roots)
            if config.get("kind") == "sync":
                roots = [root for root in app.sync_roots_for_platform(config)
                         if root["target"].startswith(LOCAL_BIN) and root.get("type") != "go"]
                for root in roots:
                    self.assertEqual(root.get("type"), "file", f"{name}: a launcher root that is no file: {root}")
                    launchers[root["target"][len(LOCAL_BIN):]] = REPO / root["source"]
            elif config.get("kind") in CUSTOM_KINDS:
                roots = [target for target in config.get("targets", [])
                         if target.startswith(LOCAL_BIN) and target not in go_roots]
                launchers.update((target[len(LOCAL_BIN):], None) for target in roots)
            else:
                roots = []  # dependencies: downloaded releases, not repository launchers
            if roots or go_roots:
                components.append(name)
        return components, launchers, go_commands

    def go_environment(self, go_commands: list[str]) -> dict[str, str]:
        """With Go commands to build, the pinned Go and its caches for the test home (provide_pinned_go); the test is
        skipped on a machine without a Go of the pin, and fails when the module cache lacks a module go.sum pins."""
        if not go_commands:
            return {}
        toolchain = pinned_go_toolchain()
        if toolchain is None:
            self.skipTest(f"the manifest builds Go commands ({', '.join(go_commands)}) and this machine has no Go "
                          f"{GO_PIN} (installer/mise.toml) on PATH or under mise to stand in for the pinned one")
        env = provide_pinned_go(self.home, self.base, toolchain)
        go = self.home / f".local/share/mise/installs/go/{GO_PIN}/bin/go"
        self.assertTrue(go_modules_cached(go, REPO, {**os.environ, **env}),
                        f"the Go modules go.sum pins are not all in {env['GOMODCACHE']}: run go mod download first")
        return env

    def test_the_pinned_go_reaches_a_test_home_with_its_module_cache(self) -> None:
        # What the launcher test gives the install once the manifest builds a Go command: the installer of a test home
        # finds the pinned Go and builds offline from the machine's module cache.
        toolchain = pinned_go_toolchain()
        if toolchain is None:
            self.skipTest(f"this machine has no Go {GO_PIN} (installer/mise.toml) on PATH or under mise")
        env = {**os.environ, **provide_pinned_go(self.home, self.base, toolchain)}
        with mock.patch.dict(os.environ, env, clear=True):
            app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=True)
            go = app.mise_go()
        self.assertTrue(go.is_file() and os.access(go, os.X_OK), f"no pinned Go at {go}")
        self.assertTrue(go_modules_cached(go, REPO, env), f"the modules go.sum pins are not in {env['GOMODCACHE']}")

    def test_every_launcher_the_manifest_installs_into_local_bin_runs_on_hook_python(self) -> None:
        components, launchers, go_commands = self.manifest_launchers()
        # discord-bot is a Go command since the switchover (#305), and the helpers' since theirs (#308; rex-app-settings
        # on macOS only), never a Python launcher again.
        helpers = ["via-egress", "wt-hydrate", "focused-checks", "browser-session"]
        if sys.platform == "darwin":
            helpers.append("rex-app-settings")
        for command in ("discord-bot", *helpers):
            self.assertIn(command, go_commands)
            self.assertNotIn(command, launchers)
        # The install is configuration only: a dependencies component builds its Go commands where the home has it
        # (agent-shell's focused-checks, browser-debug's browser-session): its marker says so.
        manifest = load_manifest(REPO / skill_selection.MANIFEST)
        for name in components:
            if manifest["components"][name]["kind"] == "dependencies":
                marker = self.home / f".local/state/loomatic/{name}.installed"
                marker.parent.mkdir(parents=True, exist_ok=True)
                marker.write_text(f"{name} installed by loomatic bootstrap\n", encoding="utf-8")
        result = self.run_bootstrap_install(checkout=True, components=",".join(components),
                                            extra_env=self.go_environment(go_commands))
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])

        link = self.assert_hook_python_not_dangling()
        expected_shebang = f"#!{link}"
        link_target_shebang = f"#!{os.readlink(link)}"
        # With a real binary of the pin behind the link, each installed Python launcher is also run directly, with a
        # failing decoy `python3` first on PATH (as LauncherShebangTests does for the fixture's).
        decoy_env: dict[str, str] | None = None
        if find_real_python_binary(self.pin) is not None:
            decoy_bin = self.base / "decoy-bin"
            decoy_bin.mkdir()
            (decoy_bin / "python3").write_text("#!/bin/sh\necho 'decoy python3 must not run' >&2\nexit 99\n",
                                               encoding="utf-8")
            (decoy_bin / "python3").chmod(0o755)
            decoy_env = {**self.install_env(with_uv=False), "PATH": gate_python.system_path(decoy_bin)}
        python_launchers: list[str] = []
        for bin_name, source in sorted(launchers.items()):
            with self.subTest(launcher=bin_name):
                installed = self.home / ".local/bin" / bin_name
                self.assertTrue(installed.is_file() and not installed.is_symlink(),
                                f"Expected installed regular file at {installed}")
                self.assertTrue(os.access(installed, os.X_OK), f"Installed launcher {installed} is not executable")
                installed_lines = installed.read_text(encoding="utf-8").splitlines()
                if "python" not in installed_lines[0]:
                    # A shell launcher keeps its shebang and every other byte of its repository copy, and when it
                    # runs Python, it names the hooks' Python (never bare `python3` alone).
                    if source is not None:
                        self.assertEqual(installed.read_bytes(), source.read_bytes(),
                                         f"Installed shell launcher {bin_name} differs from {source}")
                    code = "\n".join(line for line in installed_lines[1:] if not line.lstrip().startswith("#"))
                    if "python" in code:
                        self.assertIn(HOOK_PYTHON, code, f"Installed {bin_name} must run on HOOK_PYTHON")
                    continue
                python_launchers.append(bin_name)
                self.assertEqual(
                    installed_lines[0],
                    expected_shebang,
                    f"Installed {bin_name} shebang must be the HOOK_PYTHON link {expected_shebang!r}, "
                    f"got {installed_lines[0]!r}",
                )
                self.assertNotEqual(installed_lines[0], link_target_shebang,
                                    f"Installed {bin_name} must point at HOOK_PYTHON link, not its resolved target")
                repo_path = source or repository_launcher(bin_name, installed_lines[1:])
                self.assertIsNotNone(repo_path, f"No repository copy of installed {bin_name} with the same body")
                assert repo_path is not None
                repo_lines = repo_path.read_text(encoding="utf-8").splitlines()
                self.assertEqual(repo_lines[0], "#!/usr/bin/env python3",
                                 f"Repository copy {repo_path} must keep `#!/usr/bin/env python3`")
                self.assertEqual(installed_lines[1:], repo_lines[1:],
                                 f"Installed {bin_name} body differs from repository copy {repo_path}")
                # The repository copy still runs directly from the checkout.
                repo_run = subprocess.run([str(repo_path), "--help"], capture_output=True, text=True, timeout=30,
                                          env=self.install_env(with_uv=False), cwd=self.base)
                self.assertEqual(repo_run.returncode, 0, repo_run.stderr)
                if decoy_env is not None:
                    # The installed copy runs directly on the pinned Python, never on PATH's `python3`.
                    installed_run = subprocess.run([str(installed), "--help"], capture_output=True, text=True,
                                                   timeout=30, env=decoy_env, cwd=self.base)
                    self.assertEqual(installed_run.returncode, 0,
                                     f"installed {bin_name} --help failed: {installed_run.stderr}")
                    self.assertNotIn("decoy python3 must not run", installed_run.stderr)
        self.assertTrue(python_launchers, f"No Python launcher among {sorted(launchers)}")
        # A Go command is a binary built with the pinned Go: an executable regular file, never read as text.
        for bin_name in go_commands:
            with self.subTest(go_command=bin_name):
                installed = self.home / ".local/bin" / bin_name
                self.assertTrue(installed.is_file() and not installed.is_symlink() and os.access(installed, os.X_OK),
                                f"Expected an installed executable Go command at {installed}")
                self.assertNotEqual(installed.read_bytes()[:2], b"#!", f"{installed} is a script, not a Go binary")


class AntigravitySourcesTests(unittest.TestCase):
    """From installer/tests/test_antigravity_bootstrap.py: the managed shell env and the baseline turn agy's self-update
    off."""

    BASELINE = json.loads((REPO / antigravity_config.SETTINGS_SOURCE).read_text())

    def test_self_update_opt_out_is_exported_by_the_managed_shell_env(self) -> None:
        # antigravity.google/docs/cli/troubleshooting: set AGY_CLI_DISABLE_AUTO_UPDATE=true in the
        # shell profile; agy has no settings.json key for it.
        env = (REPO / "dotfiles/zsh/.config/zsh/env.zsh").read_text()
        self.assertIn("\nexport AGY_CLI_DISABLE_AUTO_UPDATE=true\n", env)
        self.assertNotIn("autoUpdate", json.dumps(self.BASELINE))


class RexShimSourcesTests(unittest.TestCase):
    """From installer/tests/test_check_rex_runtime.py (test_the_shim_without_rex_app_is_a_missing_rex_cli): the managed
    shim ends with its own exit 127 when it finds no Rex CLI, as that test's stand-in does."""

    def test_the_shim_exits_127_without_a_rex_cli(self) -> None:
        self.assertIn("\nexit 127\n", (REPO / "tools/helpers/bin/rex").read_text())


class OrchestrationSkillSourcesTests(unittest.TestCase):
    """From installer/tests/test_orchestration.py: the orchestration skill names its CLI and token anchors once."""

    SKILL = REPO / "skills/orchestration/SKILL.md"

    def test_scope_questions_results_and_cleanup_are_explicit(self) -> None:
        text = " ".join(self.SKILL.read_text().split())
        # CLI/token anchors only (size budget lives in test_skill_sizes.py; procedures live in lane).
        for marker in ("HERDR_ENV", "REX_BLOCK", "`lane start", "`lane brief", "`lane send",
                       "`lane wait`", "`lane close", "`RESULT: done` or `RESULT: BLOCKED <reason>`"):
            self.assertIn(marker, text)
        # Stated once, in the root contract (test_root_contracts.py checks it there): English with lanes,
        # the profile's language with the user, declined is not approval.
        for contract_rule in ("is in English", "Answer the user in", "Declined or deferred"):
            self.assertNotIn(contract_rule, text)


class FinishPrSourcesTests(unittest.TestCase):
    """From installer/tests/test_skill_selection.py: finish-pr is user-invoked only, in every harness."""

    def test_finish_pr_is_user_invoked_in_every_harness(self) -> None:
        # Merge authority comes only from an explicit invocation, never from model routing (sole owner of this check).
        frontmatter = (REPO / "skills/finish-pr/SKILL.md").read_text().split("---")[1]
        self.assertIn("\ndisable-model-invocation: true\n", frontmatter)
        self.assertIn("allow_implicit_invocation: false", (REPO / "skills/finish-pr/agents/openai.yaml").read_text())
        self.assertIn("finish-pr", skill_selection.load(REPO).skills)  # every harness installs the shared selection


class PiSourcesTests(unittest.TestCase):
    """From installer/tests/test_pi_bootstrap.py: the shared skill selection, the Pi baseline's models and packages and
    Pi's pin."""

    def test_whitelist_and_pins(self) -> None:
        selection = skill_selection.load(REPO)
        self.assertEqual(set(selection.skills), {"implementation", "exploration", "review", "security-audit", "git-publish-workflow", "forge-pr-workflow", "finish-pr", "modern-python", "database-workflow", "frontend-design", "incident-triage"})
        self.assertEqual({name: component for name, (component, _) in selection.optional.items()},
                         {"discord": "discord", "browser-debug": "browser-debug", "semgrep": "semgrep",
                          "api-probes": "posting"})
        # The default is the Google AI Ultra plan's built-in subscription provider (a sign-in, no synced key).
        self.assertEqual(BASELINE["defaultProvider"], "google-ai-ultra")
        self.assertEqual(BASELINE["defaultModel"], "gemini-4-neon")
        self.assertIn("google-ai-ultra/gemini-4-neon", BASELINE["enabledModels"])
        self.assertEqual(BASELINE["modelThinkingLevels"]["google-ai-ultra/gemini-4-neon"], "high")
        self.assertEqual(BASELINE["defaultThinkingLevel"], "high")
        # Pi draws the real (blinking) terminal cursor instead of its reverse-video one.
        self.assertIs(BASELINE["showHardwareCursor"], True)
        self.assertIs(merge_settings({}, BASELINE)["showHardwareCursor"], True)
        # Pi's one-time Radius intro stays marked shown, so an unattended lane never meets it.
        self.assertIs(BASELINE["radiusIntroShown"], True)
        self.assertIs(merge_settings({"radiusIntroShown": False}, BASELINE)["radiusIntroShown"], True)
        self.assertIn("openai-codex/gpt-6-luna", BASELINE["enabledModels"])
        for model in ("google-ai-ultra/gemini-4-hydrogen", "google-ai-ultra/gemini-4-carbon"):
            self.assertIn(model, BASELINE["enabledModels"])
            self.assertEqual(BASELINE["modelThinkingLevels"][model], "high")
        self.assertFalse([model for model in BASELINE["enabledModels"] if model.startswith("zai/") or model == "openai/gpt-6-luna"])
        self.assertIn("./packages/pi-render", BASELINE["packages"])
        self.assertIn("./packages/pi-loomatic-core", BASELINE["packages"])
        for retired in ("./packages/herdr-lane-wait", "./packages/pi-rex-status"):
            self.assertNotIn(retired, BASELINE["packages"])
        self.assertEqual(BASELINE["modelThinkingLevels"]["openai-codex/gpt-6-luna"], "high")
        for platform in ("darwin", "linux", "default"):
            self.assertIn("pi", MANIFEST["defaults"]["components"][platform])
        # Pi's exact pin is installer/mise.toml's npm: key (#171, 8a), on mise's node, with the pi component.
        tools = tomllib.loads((REPO / "installer/mise.toml").read_text())["tools"]
        self.assertEqual(tools["npm:@earendil-works/pi-coding-agent"]["version"], "1.9.1")
        self.assertEqual(MANIFEST["components"]["pi"]["packages"]["mise"],
                         ["node", "npm:@earendil-works/pi-coding-agent", "aqua:max-sixty/worktrunk"])
        self.assertEqual(MANIFEST["retired"]["dependencies"]["pi-coding-agent"], ["pi"])

    def test_project_resources_are_not_synced_globally(self) -> None:
        resources = REPO / "skills/project-resources"
        skills = sorted(path.parent.name for path in resources.glob("*/SKILL.md"))
        self.assertEqual(skills, ["azure-devops-pipeline-triage", "sentry-triage"])
        for name in skills:
            head = (resources / name / "SKILL.md").read_text().split("---")[1]
            self.assertIn(f"name: {name}\n", head)
            self.assertIn("description: ", head)
        whitelist = skill_selection.load(REPO).every()
        self.assertFalse(set(skills) & set(whitelist))
        with tempfile.TemporaryDirectory() as raw:
            for source, _, _ in source_roots(REPO, Path(raw)):
                self.assertFalse(source.resolve().is_relative_to(resources.resolve()), source)


class ImportPathTests(unittest.TestCase):
    """Importing this module leaves installer/tests off sys.path: a test worker that imports it afterwards resolves
    a module name shared by both directories (test_python_hygiene, ...) to its own, never the installer's."""

    def test_importing_the_module_adds_no_installer_test_directory_to_the_path(self) -> None:
        probe = ("import sys; from pathlib import Path; before = list(sys.path); import test_installer_sources; "
                 "print('\\n'.join(entry for entry in sys.path if entry not in before))")
        result = subprocess.run([sys.executable, "-c", probe], cwd=Path(__file__).resolve().parent,
                                env=os.environ | {"PYTHONDONTWRITEBYTECODE": "1"}, capture_output=True, text=True,
                                check=True)
        added = [Path(entry).resolve() for entry in result.stdout.splitlines() if entry]
        self.assertNotIn((REPO / "installer/tests").resolve(), added)


if __name__ == "__main__":
    unittest.main()

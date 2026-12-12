#!/usr/bin/env python3
"""Global npm installs go to ~/.local through --prefix when the system prefix is not writable, never ~/.npmrc."""
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import tomllib
import unittest
from copy import deepcopy
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
from bootstrap import BootstrapApp  # noqa: E402
from bootstrap_journal import BootstrapError  # noqa: E402
from bootstrap_manifest import validate_manifest  # noqa: E402
from gate_python import system_path  # noqa: E402

MANIFEST = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())


class NpmPrefixTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name)
        self.home = self.base / "home"
        self.home.mkdir()
        self.prefix = self.base / "usr"
        (self.prefix / "lib/node_modules").mkdir(parents=True)
        self.npm = self.base / "npm"
        self.npm.write_text(f'#!/bin/sh\n[ "$1 $2" = "prefix -g" ] && echo "{self.prefix}"\n')
        self.npm.chmod(0o755)
        self.app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=MANIFEST, dry_run=True)
        self.app.platform.key = "linux"

    def tearDown(self) -> None:
        (self.prefix / "lib/node_modules").chmod(0o755)
        self.tmp.cleanup()

    def test_a_root_owned_prefix_installs_into_local(self) -> None:
        (self.prefix / "lib/node_modules").chmod(0o555)
        if os.access(self.prefix / "lib/node_modules", os.W_OK):
            self.skipTest("running as root: every directory is writable")
        self.assertEqual(self.app.npm_prefix_args(str(self.npm)), ["--prefix", str(self.home / ".local")])
        with patch("shutil.which", side_effect=lambda name: str(self.npm) if name == "npm" else None), \
                patch.object(self.app.runner, "log") as log:
            self.app.install_npm_global(["typescript"])
        logged = [str(call.args[0]) for call in log.call_args_list]
        self.assertIn(f"$ {self.npm} install -g --prefix {self.home / '.local'} typescript", logged)

    def test_a_writable_prefix_or_nvm_are_left_alone(self) -> None:
        local = ["--prefix", str(self.home / ".local")]
        for platform in ("linux", "darwin"):
            self.app.platform.key = platform
            self.assertEqual(self.app.npm_prefix_args(str(self.npm)), [], platform)  # writable (nvm, ~/.npmrc prefix)
            self.assertEqual(self.app.npm_prefix_args(str(self.base / "missing-npm")), [], platform)
        (self.prefix / "lib/node_modules").chmod(0o555)
        if not os.access(self.prefix / "lib/node_modules", os.W_OK):
            self.assertEqual(self.app.npm_prefix_args(str(self.npm)), local)  # macOS too, as on Linux

    def test_a_homebrew_prefix_on_macos_installs_into_local(self) -> None:
        # Homebrew node links globals into the brew bin, where formulae such as
        # pi-coding-agent own /opt/homebrew/bin/pi: never write there.
        (self.prefix / "bin").mkdir()
        (self.prefix / "bin/brew").write_text("#!/bin/sh\n")
        self.app.platform.key = "darwin"
        self.assertEqual(self.app.npm_prefix_args(str(self.npm)), ["--prefix", str(self.home / ".local")])
        with patch("shutil.which", side_effect=lambda name: str(self.npm) if name == "npm" else None), \
                patch.object(self.app.runner, "log") as log:
            self.app.install_npm_global(["@earendil-works/pi-coding-agent@1.9.1"])
        logged = [str(call.args[0]) for call in log.call_args_list]
        self.assertTrue(any(line.startswith(f"$ {self.npm} install -g --prefix {self.home / '.local'} ") for line in logged), logged)
        self.app.platform.key = "linux"  # a writable Linux prefix with a brew binary stays as it is
        self.assertEqual(self.app.npm_prefix_args(str(self.npm)), [])

    def test_npm_prefix_is_a_bounded_probe(self) -> None:
        # No stdin (a read would wait on the caller's terminal) and a bound: a timeout keeps npm's own prefix.
        hung = self.base / "hung-npm"
        hung.write_text('#!/bin/sh\nread line\nsleep 5\necho /usr\n')
        hung.chmod(0o755)
        with patch.dict("os.environ", {"LOOMATIC_PROBE_TIMEOUT": "0.5"}), patch.object(self.app.runner, "log") as log:
            self.assertEqual(self.app.npm_prefix_args(str(hung)), [])
        logged = " ".join(str(call.args[0]) for call in log.call_args_list)
        self.assertIn(f"Probe timed out after 0.5s and counts as not present: {hung} prefix -g", logged)


PI = MANIFEST["dependencies"]["pi-coding-agent"]
PACKAGE = "@earendil-works/pi-coding-agent"
# A fake npm that lays packages out as `npm install -g --prefix P` does and, like
# bin-links, refuses to replace a bin it did not link.
FAKE_NPM = r"""#!/bin/sh
echo "$*" >> "$NPM_LOG"
case "$1 $2" in
  "prefix -g") echo "$NPM_GLOBAL_PREFIX"; exit 0 ;;
  "root -g") echo "${4:-$NPM_GLOBAL_PREFIX}/lib/node_modules"; exit 0 ;;
esac
[ "$1 $2" = "install -g" ] || exit 1
prefix="$NPM_GLOBAL_PREFIX"
[ "$3" = "--prefix" ] && prefix="$4"
package="$prefix/lib/node_modules/@earendil-works/pi-coding-agent"
mkdir -p "$package/dist/bundle" "$prefix/bin"
printf '#!/bin/sh\necho 1.9.1\n' > "$package/dist/bundle/cli.js"
chmod 755 "$package/dist/bundle/cli.js"
if [ -e "$prefix/bin/pi" ] && [ ! -L "$prefix/bin/pi" ]; then echo "EEXIST: $prefix/bin/pi" >&2; exit 1; fi
ln -sfn ../lib/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js "$prefix/bin/pi"
"""
FAKE_NODE = '#!/bin/sh\nif [ "$1" = --version ]; then echo v24.11.0; else exec /bin/sh "$@"; fi\n'
NODE_PIN = PI["node_version"]
BEFORE = PI["installers"]["default"]["before"]
PINNED_NODE = FAKE_NODE.replace("v24.11.0", f"v{NODE_PIN}")


def executable(path: Path, text: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)
    return path


class ManagedNpmTests(unittest.TestCase):
    """managed_only npm-global (Pi): always --prefix ~/.local, only that copy satisfies the pin."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.local = self.home / ".local"
        self.tools = self.base / "tools/bin"  # the PATH npm and node
        self.brew = self.base / "brew/bin"
        self.log = self.base / "npm.log"
        executable(self.tools / "npm", FAKE_NPM)
        executable(self.tools / "node", FAKE_NODE)
        # Pi's pinned nvm Node and its npm: the only ones that install and run the managed Pi.
        self.pinned = self.home / f".nvm/versions/node/v{NODE_PIN}/bin"
        executable(self.pinned / "npm", FAKE_NPM)
        executable(self.pinned / "node", PINNED_NODE)
        # The Homebrew formula's pi at the exact pin, which must stay installed but unused.
        executable(self.brew / "pi", "#!/bin/sh\necho 1.9.1\n")
        self.env = {"PATH": system_path(self.local / 'bin', self.tools, self.brew),
                    "NPM_LOG": str(self.log), "NPM_GLOBAL_PREFIX": str(self.base / "nvm-like")}
        self.cli = self.local / "lib/node_modules" / PACKAGE / "dist/bundle/cli.js"

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def app(self, platform: str) -> BootstrapApp:
        app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=MANIFEST, dry_run=False)
        app.platform.key = platform
        return app

    def install(self, app: BootstrapApp) -> None:
        # nvm (the prerequisite) is present at the manifest's pin: its install script must never be fetched.
        nvm_pin = MANIFEST["dependencies"]["nvm"]["installers"]["default"]["version"].removeprefix("v")
        executable(self.home / ".nvm/nvm.sh", f"nvm() {{ printf '%s\\n' {nvm_pin}; }}\n")
        with patch.dict("os.environ", self.env), patch("bootstrap_downloads.fetch", side_effect=AssertionError("download")):
            app.install_dependency("pi-coding-agent")
            app.invalidate_dependency_probe("pi-coding-agent")
            self.report = app.pin_report("pi-coding-agent")

    def installs(self) -> list[str]:
        return [line for line in self.log.read_text().splitlines() if line.startswith("install")] if self.log.exists() else []

    def test_managed_root_and_validator(self) -> None:
        app = self.app("linux")
        self.assertEqual(app.managed_command_root(PI), self.local / "lib/node_modules" / PACKAGE)
        self.assertTrue(PI["managed_only"])
        for mutate in (
            lambda config: config["installers"]["default"].__setitem__("packages", [config["installers"]["default"].pop("package")]),
            lambda config: config["installers"].__setitem__("darwin", {"method": "package", "package": "pi-coding-agent"}),
            lambda config: config["installers"]["default"].__setitem__("method", "python-user"),
        ):
            invalid = deepcopy(MANIFEST)
            mutate(invalid["dependencies"]["pi-coding-agent"])
            self.assertTrue([issue for issue in validate_manifest(invalid) if "managed_only" in issue], mutate)

    def test_every_platform_installs_into_local_and_shadows_others(self) -> None:
        for platform in ("darwin", "linux"):
            with self.subTest(platform=platform):
                self.tearDown(); self.setUp()
                # A hand-placed pi in ~/.local/bin at the exact pin is not the managed copy either.
                foreign = executable(self.local / "bin/pi", "#!/bin/sh\necho 1.9.1\n")
                app = self.app(platform)
                with patch.dict("os.environ", self.env):
                    before = app.pin_report("pi-coding-agent")
                self.assertTrue(before["unmanaged"] and not before["exact"], before)
                self.install(app)
                # The npm global prefix (writable, nvm-like) is never used: always ~/.local.
                self.assertEqual(self.installs(), [f"install -g --prefix {self.local} --before {BEFORE} {PACKAGE}@1.9.1"])
                # Pi always runs on the pinned nvm Node, never the PATH or a project's: the shim pins it.
                text = foreign.read_text()
                self.assertFalse(foreign.is_symlink())
                self.assertIn(f"exec {self.pinned / 'node'} {self.cli}", text)
                self.assertTrue(self.report["node"]["exact"], self.report)
                self.assertIn("export PI_SKIP_VERSION_CHECK=1\n", text)
                self.assertTrue(self.report["exact"], self.report)
                self.assertEqual(self.report["shadowed"], [str(self.brew / "pi")])
                self.assertTrue((self.brew / "pi").is_file())
                backups = list(app.backup_dir.rglob("pi"))
                self.assertEqual([path.read_text() for path in backups], ["#!/bin/sh\necho 1.9.1\n"])
                self.assertFalse((self.base / "nvm-like/bin/pi").exists())
                self.install(app)  # the managed pin is left alone
                self.assertEqual(len(self.installs()), 1)

    def test_a_bare_npm_link_is_replaced_by_the_shim(self) -> None:
        # An earlier managed install left npm's own link: right package, but the PATH (project) Node runs it.
        executable(self.cli, "#!/bin/sh\necho 1.9.1\n")
        link = self.local / "bin/pi"
        link.parent.mkdir(parents=True, exist_ok=True)
        link.symlink_to(self.cli)
        app = self.app("linux")
        with patch.dict("os.environ", self.env):
            self.assertFalse(app.pin_report("pi-coding-agent")["exact"])
        self.install(app)
        self.assertEqual(len(self.installs()), 1)
        self.assertFalse(link.is_symlink())
        self.assertIn(f"exec {self.pinned / 'node'} {self.cli}", link.read_text())
        self.assertTrue(self.report["exact"], self.report)
        self.assertFalse(app.backup_dir.exists() and list(app.backup_dir.rglob("pi")))

    def test_a_managed_shim_is_rewritten_not_backed_up(self) -> None:
        # An earlier nvm-only run pinned nvm's Node; a stale (1.5.0) package sits behind it.
        executable(self.cli, "#!/bin/sh\necho 1.5.0\n")
        shim = executable(self.local / "bin/pi", f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec {self.tools / "node"} {self.cli} "$@"\n')
        app = self.app("darwin")
        self.install(app)
        self.assertEqual(len(self.installs()), 1)
        self.assertFalse(shim.is_symlink())
        self.assertIn(f"exec {self.pinned / 'node'} {self.cli}", shim.read_text())
        self.assertTrue(shim.read_text().startswith("#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\n"))
        self.assertTrue(self.report["exact"], self.report)
        self.assertFalse(app.backup_dir.exists() and list(app.backup_dir.rglob("pi")))

    def test_a_shim_on_another_node_is_not_the_pin(self) -> None:
        # The right Pi on the PATH Node (a shim from before the exact pin, e.g. on /usr/bin/node): reinstalled onto the pin.
        executable(self.cli, "#!/bin/sh\necho 1.9.1\n")
        shim = executable(self.local / "bin/pi", f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec {self.tools / "node"} {self.cli} "$@"\n')
        app = self.app("linux")
        with patch.dict("os.environ", self.env):
            before = app.pin_report("pi-coding-agent")
        self.assertFalse(before["exact"], before)
        self.assertEqual(before["node"], {"pinned": NODE_PIN, "path": str(self.tools / "node"), "version": "24.11.0",
                                          "exact": False})
        self.install(app)
        self.assertEqual(len(self.installs()), 1)
        self.assertIn(f"exec {self.pinned / 'node'} {self.cli}", shim.read_text())
        self.assertTrue(self.report["exact"] and self.report["node"]["exact"], self.report)

    def test_a_missing_pinned_node_is_installed_with_nvm(self) -> None:
        for path in self.pinned.iterdir():
            path.unlink()
        app = self.app("linux")
        commands: list[str] = []
        real_run = app.runner.run

        def run(command: list[str], **kwargs: object) -> object:
            if command[:2] == ["bash", "-lc"]:
                commands.append(command[2])
                executable(self.pinned / "npm", FAKE_NPM)  # what `nvm install <pin>` lays out
                executable(self.pinned / "node", PINNED_NODE)
                return subprocess.CompletedProcess(command, 0, "", "")
            return real_run(command, **kwargs)

        app.runner.run = run
        self.install(app)
        self.assertEqual(len(commands), 1)
        self.assertTrue(commands[0].endswith(f"&& nvm install {NODE_PIN}"), commands)
        # That Node's own npm installs Pi, never the PATH npm.
        self.assertEqual(self.installs(), [f"install -g --prefix {self.local} --before {BEFORE} {PACKAGE}@1.9.1"])
        self.assertIn(f"exec {self.pinned / 'node'} {self.cli}", (self.local / "bin/pi").read_text())
        self.assertTrue(self.report["exact"], self.report)

    def test_timed_out_path_probes_raise_instead_of_writing_a_shim(self) -> None:
        """npm root -g (shim repair) and nvm which current (nvm-only installs) are bounded probes: a timeout
        names the probe in a BootstrapError and leaves the shim as it was."""
        slow_npm = FAKE_NPM.replace('"root -g") echo', '"root -g") sleep 5; echo')
        executable(self.tools / "npm", slow_npm)
        browser = executable(self.local / "bin/playwright-cli", "#!/usr/bin/env bash\n# Managed browser CLI shim by "
                             "loomatic bootstrap.\nexec /old/node /old/cli.js \"$@\"\n")
        pi = executable(self.local / "bin/pi", "#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\n"
                        "exec /old/node /old/cli.js \"$@\"\n")
        shims = {path: path.read_text() for path in (browser, pi)}
        (self.base / "nvm-like").mkdir()  # a writable global prefix: npm installs there, not in ~/.local
        env = {**self.env, "LOOMATIC_PROBE_TIMEOUT": "0.5"}
        for packages in (["@playwright/cli@1.0.0"], [f"{PACKAGE}@1.9.1"]):
            with self.subTest(packages=packages), patch.dict("os.environ", env), \
                    self.assertRaisesRegex(BootstrapError, r"npm root -g timed out after 0.5s \(LOOMATIC_PROBE_TIMEOUT"):
                self.app("linux").install_npm_global(packages)
        self.assertEqual({path: path.read_text() for path in shims}, shims)
        # Without npm, nvm installs and `nvm which current` names the Node for the shim.
        executable(self.home / ".nvm/nvm.sh", "")
        for packages, managed in ((["@playwright/cli@1.0.0"], None), ([f"{PACKAGE}@1.9.1"], None),
                                  ([f"{PACKAGE}@1.9.1"], {**PI, "node_version": None})):
            app = self.app("linux")
            real_run = app.runner.run
            calls: list[dict[str, object]] = []

            def run(command: list[str], **kwargs: object) -> object:
                if command[:2] == ["bash", "-lc"] and command[2].endswith("nvm which current"):
                    calls.append(kwargs)
                    return real_run(["sh", "-c", "sleep 5; echo /late/node"], **kwargs)
                if command[:2] == ["bash", "-lc"]:
                    return subprocess.CompletedProcess(command, 0, "", "")  # the nvm installer, never run here
                return real_run(command, **kwargs)

            app.runner.run = run
            with self.subTest(packages=packages, managed=bool(managed)), \
                    patch("shutil.which", return_value=None), patch.dict("os.environ", env), \
                    patch.object(app, "prepare_managed_npm_commands"), \
                    self.assertRaisesRegex(BootstrapError, "nvm which current timed out after 0.5s"):
                app.install_npm_global(packages, managed=managed)
            self.assertTrue(calls and calls[0].get("probe"), calls)
        self.assertEqual({path: path.read_text() for path in shims}, shims)

    def test_a_timed_out_node_probe_falls_back_to_nvm(self) -> None:
        executable(self.tools / "node", '#!/bin/sh\nsleep 5\n')
        executable(self.home / ".nvm/nvm.sh", "")
        app = self.app("linux")
        installs: list[str] = []

        def run(command: list[str], **kwargs: object) -> object:
            if command[:2] == ["bash", "-lc"]:
                installs.append(command[2])
                return subprocess.CompletedProcess(command, 0, "/nvm/bin/node\n", "")
            return real_run(command, **kwargs)

        real_run = app.runner.run
        app.runner.run = run
        with patch.dict("os.environ", {**self.env, "LOOMATIC_PROBE_TIMEOUT": "0.5"}), \
                patch.object(app, "write_pi_cli_shim") as shim:
            app.install_npm_global([f"{PACKAGE}@1.9.1"])
        # The PATH npm is not used with a Node that does not answer: nvm's installs Pi.
        self.assertTrue(installs[0].endswith(f"nvm install --lts && npm install -g {PACKAGE}@1.9.1"), installs)
        self.assertFalse([line for line in self.installs()])
        shim.assert_called_once()

    def test_the_cutoff_and_node_pin_are_validated(self) -> None:
        for mutate, needle in (
            (lambda config: config["installers"]["default"].pop("before"), "must set before"),
            (lambda config: config["installers"]["default"].__setitem__("before", "2026-11-21"), "before must be"),
            (lambda config: config.__setitem__("node_version", "24"), "node_version"),
        ):
            invalid = deepcopy(MANIFEST)
            mutate(invalid["dependencies"]["pi-coding-agent"])
            self.assertTrue([issue for issue in validate_manifest(invalid) if needle in issue], needle)
        invalid = deepcopy(MANIFEST)
        invalid["dependencies"]["playwright-cli"]["node_version"] = NODE_PIN
        self.assertTrue([issue for issue in validate_manifest(invalid) if "only Pi" in issue])


if __name__ == "__main__":
    unittest.main()

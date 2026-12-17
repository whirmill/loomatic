"""Install profiles (stage 8f, #171): installer/profiles, `install --profile access-only` on a fixture home, the
profile in the install record; and antigen as a manual prerequisite (F5), checked for the real antigen.

Hermetic: temporary homes, a PATH of fakes that record any package-tool call (sudo among them) before the system
directories, no network; the commands run from this checkout.
"""
from __future__ import annotations

import importlib
import json
import os
import re
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest import mock

from bootstrap_app.core import load_manifest
from gate_python import system_path
from fixture_tree import fixture_repo

ROOT = fixture_repo()  # never the checkout's trees (#228)
SYNC = ROOT / "installer/sync.py"

MANIFEST = load_manifest(ROOT / "installer/manifest.toml")
RECORD = ".local/state/loomatic/installed.json"
# The package tools no access-only install may run; each fake records its call.
PACKAGE_TOOLS = ("uv", "brew", "mise", "npm", "curl", "wget", "sudo", "pacman", "apt-get", "dnf")
FAKE_TOOL = "#!/bin/sh\nprintf '%s\\n' \"{name} $*\" >> '{calls}'\nexit 0\n"
NO_NETWORK = {name: "http://127.0.0.1:9" for name in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
                                                      "all_proxy", "ALL_PROXY")}
ZSH_FILES = {".zprofile": "dotfiles/zsh/.zprofile", ".zshenv": "dotfiles/zsh/.zshenv", ".zshrc": "dotfiles/zsh/.zshrc",
             ".p10k.zsh": "dotfiles/zsh/.p10k.zsh", ".bash_profile": "dotfiles/bash/.bash_profile"}
# Antigen at its pinned v2.3.0 commit: the repository root's antigen.zsh is this 84-byte loader of bin/antigen.zsh.
ANTIGEN_LOADER = "_ANTIGEN_INSTALL_DIR=${${(%):-%x}:A:h}\nsource $_ANTIGEN_INSTALL_DIR/bin/antigen.zsh\n"
ANTIGEN_COMMIT = "235311dbd282bd18dce1e965b3e9ffb13af04da2"
ANTIGEN_SHA256 = "0f4e32690e75ec2839dacfc2f63447a2a1fe80767f24a1210fa318ff2ae5035e"
# What the real bin/antigen.zsh starts its antigen function with (a fixture, not antigen itself).
ANTIGEN_REAL = "# Antigen: A simple plugin manager for zsh\nantigen () {\n  local cmd=\"$1\"\n}\n"


def snapshot(root: Path) -> dict[str, tuple[int, bytes | str]]:
    """Every entry under root: (mode, content or link target)."""
    found: dict[str, tuple[int, bytes | str]] = {}
    for path in sorted(root.rglob("*")):
        info = path.lstat()
        content: bytes | str = os.readlink(path) if path.is_symlink() else path.read_bytes() if path.is_file() else b""
        found[str(path.relative_to(root))] = (info.st_mode, content)
    return found


def engine(test: unittest.TestCase, module: str):
    """An engine module, or a failed assertion naming why it does not load (a tree without it)."""
    try:
        return importlib.import_module(module)
    except ImportError as error:
        test.fail(f"{module}: {error}")


class InstallerHome(unittest.TestCase):
    """A temporary root holding the home, the fakes and their call log."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="profiles-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.calls = self.root / "calls.log"
        fakes = self.root / "fakes"
        fakes.mkdir()
        for name in PACKAGE_TOOLS:
            (fakes / name).write_text(FAKE_TOOL.format(name=name, calls=self.calls))
            (fakes / name).chmod(0o755)
        self.path = system_path(fakes)

    def install(self, *args: str) -> subprocess.CompletedProcess[str]:
        mise = {"MISE_DATA_DIR": str(self.home / ".local/share/mise"), "MISE_CACHE_DIR": str(self.home / ".cache/mise"),
                "MISE_STATE_DIR": str(self.home / ".local/state/mise"),
                "MISE_CONFIG_DIR": str(self.home / ".config/mise")}
        env = {"HOME": str(self.home), "PATH": self.path, "LANG": "C.UTF-8", "PYTHONDONTWRITEBYTECODE": "1",
               "LOOMATIC_REX_AGENT_SETUP": "0", "LOOMATIC_HERDR_AGENT_SETUP": "0", "UV_PYTHON_DOWNLOADS": "never",
               **mise, **NO_NETWORK}
        return subprocess.run([sys.executable, str(SYNC), "install", *args], cwd=ROOT, env=env, capture_output=True,
                              text=True, timeout=300)

    def package_calls(self) -> str:
        return self.calls.read_text() if self.calls.exists() else ""

    def record(self) -> dict:
        return json.loads((self.home / RECORD).read_text())


class AccessOnlyProfileTests(InstallerHome):
    def checkout_status(self) -> str:
        return subprocess.run(["git", "status", "--porcelain", "--ignored", "--untracked-files=all"], cwd=ROOT,
                              capture_output=True, text=True, check=True).stdout

    def test_access_only_syncs_the_zsh_configuration_and_bash_login_with_no_package_effect(self) -> None:
        before = self.checkout_status()
        done = self.install("--yes", "--profile", "access-only")
        output = done.stdout + done.stderr
        self.assertEqual(done.returncode, 0, output[-4000:])
        for relative, source in ZSH_FILES.items():
            self.assertEqual((self.home / relative).read_bytes(), (ROOT / source).read_bytes(), relative)
        # Nothing else: no harness, lane, mux tool, git or ssh configuration, no service.
        self.assertFalse((self.home / ".gitconfig").exists())
        self.assertFalse((self.home / ".ssh").exists())
        self.assertFalse((self.home / ".claude").exists() or (self.home / ".codex").exists()
                         or (self.home / ".pi").exists())
        self.assertFalse((self.home / ".config/mux").exists() or (self.home / ".config/systemd").exists())
        bins = sorted(path.name for path in (self.home / ".local/bin").iterdir()) if (self.home / ".local/bin").exists() else []
        self.assertEqual(bins, [], "no command goes into ~/.local/bin")
        # No package tool ran (no sudo, package manager, fetch or uv), and nothing was written outside the home: the
        # temporary root holds only the home and the fakes, the checkout is as it was.
        self.assertEqual(self.package_calls(), "")
        self.assertEqual(sorted(path.name for path in self.root.iterdir()), ["fakes", "home"])
        self.assertEqual(self.checkout_status(), before)
        record = self.record()
        self.assertEqual(record["profile"], "access-only")
        self.assertEqual(record["components"], ["bash-login", "zsh"])
        self.assertEqual(record["dependencies"], [])
        self.assertIn("[bootstrap] Profile access-only: no package step runs", done.stdout)
        self.assertNotIn("chsh", done.stdout)
        self.assertIn("Log in again: ~/.bash_profile starts zsh for interactive login shells", done.stdout)

    def test_a_repeat_run_is_idempotent_and_keeps_the_recorded_profile(self) -> None:
        first = self.install("--yes", "--profile", "access-only")
        self.assertEqual(first.returncode, 0, (first.stdout + first.stderr)[-4000:])
        before = snapshot(self.home)
        again = self.install("--yes")  # no --profile: the record's
        self.assertEqual(again.returncode, 0, (again.stdout + again.stderr)[-4000:])
        self.assertIn("[bootstrap] Profile: access-only (the install record names it; --profile full leaves it)",
                      again.stdout)
        self.assertEqual(snapshot(self.home), before, "a repeat run leaves the home byte-identical")
        self.assertEqual(self.package_calls(), "")
        # The configuration-only sync (the post-merge's command) keeps it too.
        sync = self.install("--yes", "--skip-dependency-install")
        self.assertEqual(sync.returncode, 0, (sync.stdout + sync.stderr)[-4000:])
        self.assertEqual(snapshot(self.home), before)
        self.assertFalse((self.home / ".gitconfig").exists())

    def test_an_upgraded_home_records_only_what_the_profile_syncs(self) -> None:
        # A home a full install recorded, then moved to access-only (umbrel, #239): the record lists the profile's
        # components, not the former full selection's, and no dependency (the profile installs none).
        record = self.home / RECORD
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "profile": "full", "dependencies": ["git"],
                                      "components": ["agent-shell", "bash-login", "herdr", "mux", "pi", "rex",
                                                     "zsh"]}))
        done = self.install("--yes", "--profile", "access-only", "--components", "zsh")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        # bash-login, recorded before, is one of the profile's: it stays recorded beside the zsh this run synced.
        self.assertEqual((self.record()["profile"], self.record()["components"], self.record()["dependencies"]),
                         ("access-only", ["bash-login", "zsh"], []))
        again = self.install("--yes", "--skip-dependency-install")
        self.assertEqual(again.returncode, 0, (again.stdout + again.stderr)[-4000:])
        self.assertEqual(self.record()["components"], ["bash-login", "zsh"])

    def test_a_stale_access_only_record_is_rewritten_then_left_alone(self) -> None:
        # umbrel's state (#239): the record already names access-only and this checkout, with a former full
        # install's components and dependencies beside it. The next install rewrites it to what the profile syncs;
        # the one after leaves it byte-identical.
        record = self.home / RECORD
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "profile": "access-only", "repo": str(ROOT), "time": "earlier",
                                      "dependencies": ["git"],
                                      "components": ["agent-shell", "bash-login", "herdr", "mux", "pi", "rex",
                                                     "zsh"]}))
        done = self.install("--yes")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        self.assertEqual((self.record()["components"], self.record()["dependencies"]), (["bash-login", "zsh"], []))
        written = record.read_bytes()
        again = self.install("--yes")
        self.assertEqual(again.returncode, 0, (again.stdout + again.stderr)[-4000:])
        self.assertEqual(record.read_bytes(), written)

    def test_a_pre_existing_bash_profile_is_kept_in_the_run_backup_and_restores_from_it(self) -> None:
        # The machine's own ~/.bash_profile (its login lines) is never lost: the install replaces it with the managed
        # one and keeps the original, bytes and mode, in this run's backup, from which copying it back restores it;
        # a repeat run backs nothing else up and keeps that backup.
        original = b"# machine-local login lines\nexport LOOMATIC_TEST_LOGIN=1\n"
        bash_profile = self.home / ".bash_profile"
        bash_profile.write_bytes(original)
        bash_profile.chmod(0o640)
        done = self.install("--yes", "--profile", "access-only")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        self.assertEqual(bash_profile.read_bytes(), (ROOT / "dotfiles/bash/.bash_profile").read_bytes())
        backups = self.home / ".local/state/loomatic/backups"
        runs = sorted(backups.iterdir()) if backups.is_dir() else []
        self.assertEqual(len(runs), 1, runs)
        kept = runs[0] / ".bash_profile"
        self.assertTrue(kept.is_file() and not kept.is_symlink(), sorted(str(p) for p in runs[0].rglob("*")))
        self.assertEqual((kept.read_bytes(), kept.stat().st_mode & 0o777), (original, 0o640))
        again = self.install("--yes")
        self.assertEqual(again.returncode, 0, (again.stdout + again.stderr)[-4000:])
        self.assertEqual(sorted(backups.iterdir()), runs, "a repeat run backs nothing up and keeps the backup")
        self.assertEqual(kept.read_bytes(), original)
        # Restoring is copying it back (docs/bootstrap.md, Install behavior: laid out like the home).
        bash_profile.write_bytes(kept.read_bytes())
        bash_profile.chmod(kept.stat().st_mode & 0o777)
        self.assertEqual((bash_profile.read_bytes(), bash_profile.stat().st_mode & 0o777), (original, 0o640))

    def test_missing_manual_steps_are_named_with_their_documented_step(self) -> None:
        local_bin = self.home / ".local/bin"
        local_bin.mkdir(parents=True)
        (local_bin / "herdr").write_text("#!/bin/sh\nexit 0\n")
        (local_bin / "herdr").chmod(0o755)
        done = self.install("--yes", "--profile", "access-only")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        step = 'docs/bootstrap.md, "access-only (a no-root Linux host)", step 3'
        self.assertNotIn("Manual step: the Herdr TUI", done.stdout)
        if not any((Path(entry) / "rex").exists() for entry in self.path.split(os.pathsep)):
            self.assertIn(f"[bootstrap] Manual step: the Rex Linux server is not installed (rex in ~/.local/bin or on "
                          f"PATH); see {step}", done.stdout)
        self.assertIn("[bootstrap] Manual step: antigen (~/.antigen/antigen.zsh) is missing", done.stdout)

    def test_the_profile_refuses_what_it_does_not_sync_before_writing_anything(self) -> None:
        overlay = self.root / "overlay"
        overlay.mkdir()
        for args, message in ((("--components", "zsh,git"), "syncs only zsh, bash-login, not git"),
                              (("--dependencies", "git"), "--dependencies is not available"),
                              (("--deps-only",), "--deps-only is not available"),
                              (("--mux-backend", "rex"), "--mux-backend is not available"),
                              (("--components", "zsh", "--pin-selection"), "--pin-selection is not available"),
                              (("--overlay", str(overlay)), "--overlay is not available")):
            with self.subTest(args=args):
                done = self.install("--yes", "--profile", "access-only", *args)
                self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
                self.assertIn(message, done.stderr)
                self.assertEqual(list(self.home.iterdir()), [])
        self.assertEqual(self.package_calls(), "")
        unknown = self.install("--yes", "--profile", "nope")
        self.assertEqual(unknown.returncode, 1)
        self.assertIn("unknown profile 'nope' (profiles: access-only, full;", unknown.stderr)
        # An empty name (a wrapper's unset variable) is refused as well, never read as no --profile: on a fresh
        # home it would otherwise run a full install, on an access-only one reapply the record.
        empty = self.install("--yes", "--profile", "")
        self.assertEqual(empty.returncode, 1, empty.stdout + empty.stderr)
        self.assertIn("unknown profile '' (profiles: access-only, full;", empty.stderr)
        self.assertNotIn("recorded in", empty.stderr)
        self.assertEqual(list(self.home.iterdir()), [])
        self.assertEqual(self.package_calls(), "")

    def test_a_components_subset_of_the_profile_is_allowed(self) -> None:
        done = self.install("--yes", "--profile", "access-only", "--components", "zsh")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        self.assertTrue((self.home / ".zshrc").is_file())
        self.assertFalse((self.home / ".bash_profile").exists())
        self.assertEqual(self.record()["profile"], "access-only")

    def test_dependency_install_is_refused_on_an_access_only_home(self) -> None:
        self.assertEqual(self.install("--yes", "--profile", "access-only").returncode, 0)
        env = {"HOME": str(self.home), "PATH": self.path, "PYTHONDONTWRITEBYTECODE": "1", **NO_NETWORK}
        done = subprocess.run([sys.executable, str(SYNC), "deps", "install", "--yes", "--dependencies", "git"], cwd=ROOT,
                              env=env, capture_output=True, text=True, timeout=120)
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("the access-only profile installs no dependency", done.stderr)
        self.assertEqual(self.package_calls(), "")


class ProfileFileTests(unittest.TestCase):
    def setUp(self) -> None:
        self.profiles = engine(self, "bootstrap_app.profiles")

    def test_the_shipped_profiles_load_and_full_is_the_built_in_default(self) -> None:
        self.assertEqual(self.profiles.profile_names(ROOT), ["access-only", "full"])
        full = self.profiles.load_profile(ROOT, "full", MANIFEST)
        self.assertEqual((full.components, full.package_steps, full.manual),
                         (self.profiles.FULL.components, self.profiles.FULL.package_steps, self.profiles.FULL.manual))
        access = self.profiles.load_profile(ROOT, "access-only", MANIFEST)
        self.assertEqual(access.components, ("zsh", "bash-login"))
        self.assertFalse(access.package_steps)
        # Rex only (#239, one backend per machine): its backend, a manual step; no Herdr TUI.
        self.assertEqual([step.commands for step in access.manual], [("zsh",), ("rex",)])
        self.assertEqual((access.mux_backend, full.mux_backend), ("rex", None))
        # The bash-login component is opt-in: never a default of the full profile.
        for platform, names in MANIFEST["defaults"]["components"].items():
            self.assertNotIn("bash-login", names, platform)

    def test_profile_files_are_machine_neutral(self) -> None:
        # G7: no home path, account, host or address; the manual steps point at the documentation.
        for path in sorted((ROOT / "installer/profiles").glob("*.toml")):
            text = path.read_text(encoding="utf-8")
            self.assertIsNone(re.search(r"/home/|/Users/|@|https?://|\b\d{1,3}(\.\d{1,3}){3}\b", text), path.name)
            for step in tomllib.loads(text).get("manual", []):
                self.assertTrue(step["step"].startswith("docs/bootstrap.md, "), step)

    def test_invalid_profiles_are_refused(self) -> None:
        parse = self.profiles.parse_profile
        valid = {"description": "d", "components": ["zsh"], "package_steps": False}
        for data, message in (({**valid, "extra": 1}, "unknown keys extra"),
                              ({**valid, "description": ""}, "description must be"),
                              ({**valid, "package_steps": "no"}, "package_steps must be"),
                              ({**valid, "components": []}, "components must be a non-empty list"),
                              ({**valid, "components": ["zsh", "zsh"]}, "components must be a non-empty list"),
                              ({**valid, "components": ["nope"]}, "unknown components nope"),
                              ({**valid, "components": ["bash"]}, "install packages only"),
                              ({"description": "d", "package_steps": False}, "lists its components"),
                              ({**valid, "manual": [{"name": "x", "commands": ["/bin/x"], "step": "s"}]}, "no path"),
                              ({**valid, "manual": [{"name": "x", "commands": ["x"]}]}, "exactly name, commands and step")):
            with self.subTest(data=data), self.assertRaisesRegex(ValueError, re.escape(message)):
                parse("p", data, MANIFEST, "installer/profiles/p.toml")


class AntigenManualStepTests(InstallerHome):
    """Antigen is a manual prerequisite (F5): no run fetches it, and every run checks that ~/.antigen/antigen.zsh is
    the real antigen, not the repository root's 84-byte loader the former pin installed, naming the command if not."""

    def place(self, text: str) -> Path:
        target = self.home / ".antigen/antigen.zsh"
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text)
        return target

    def manual_lines(self, stdout: str) -> list[str]:
        return [line for line in stdout.splitlines() if line.startswith("[bootstrap] Manual step: antigen ")]

    def test_the_loader_is_not_antigen_on_explicit_and_configuration_only_runs(self) -> None:
        target = self.place(ANTIGEN_LOADER)
        for extra in (("--dependencies", "none"), ("--skip-dependency-install",)):
            with self.subTest(extra=extra):
                done = self.install("--yes", "--components", "zsh", *extra)
                self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
                named = self.manual_lines(done.stdout)
                self.assertEqual(len(named), 1, done.stdout[-4000:])
                self.assertIn("is only a loader or not antigen", named[0])
                self.assertIn(f"/{ANTIGEN_COMMIT}/bin/antigen.zsh", named[0])
                self.assertIn(ANTIGEN_SHA256, named[0])
                self.assertEqual(target.read_text(), ANTIGEN_LOADER, "the installer never replaces it itself")
                self.assertNotIn("antigen", self.package_calls())

    def test_the_real_antigen_is_accepted(self) -> None:
        self.place(ANTIGEN_REAL)
        done = self.install("--yes", "--components", "zsh", "--skip-dependency-install")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        self.assertEqual(self.manual_lines(done.stdout), [])

    def test_the_antigen_check_reads_a_bounded_prefix_and_accepts_any_spacing_of_the_function(self) -> None:
        local = engine(self, "bootstrap_app.local")
        target = self.home / ".antigen/antigen.zsh"
        target.parent.mkdir(parents=True)
        for text, real in (("antigen () {\n}\n", True), ("antigen() {\n}\n", True), ("antigen  ()\t{\n}\n", True),
                           ("antigen()\n{\n}\n", True), (ANTIGEN_LOADER, False), ("# antigen () {\n", False),
                           ("_antigen () {\n}\n", False), ("", False)):
            with self.subTest(text=text):
                target.write_text(text)
                self.assertIs(local.is_real_antigen(target), real)
        # Over the bound it is refused, read only up to one byte past it, even when its reported size is small (a
        # /proc file reports 0, a growing file grows after the stat): the size is never trusted.
        target.write_bytes(ANTIGEN_REAL.encode() + b"#" * local.ANTIGEN_MAX_BYTES)
        self.assertFalse(local.is_real_antigen(target))
        real_stat, real_fstat = Path.stat, os.fstat

        def small(info: os.stat_result) -> os.stat_result:
            return os.stat_result((*info[:6], 0, *info[7:10]))

        with mock.patch.object(Path, "stat", lambda path, *a, **k: small(real_stat(path, *a, **k))), \
                mock.patch("os.fstat", lambda fd: small(real_fstat(fd))):
            self.assertFalse(local.is_real_antigen(target))
        # A directory, a FIFO (never opened to block) or a missing path is not antigen.
        target.unlink()
        self.assertFalse(local.is_real_antigen(target))
        os.mkfifo(target)
        self.assertFalse(local.is_real_antigen(target))
        target.unlink()
        target.mkdir()
        self.assertFalse(local.is_real_antigen(target))

    def test_the_named_command_installs_bin_antigen_at_its_pin_with_its_sha256(self) -> None:
        # docs/bootstrap.md carries the same command (tests/repo/test_bootstrap_docs.py).
        antigen_command = engine(self, "bootstrap_app.local").__dict__.get("antigen_command")
        self.assertIsNotNone(antigen_command, "bootstrap_app.local names no antigen_command")
        self.assertEqual(antigen_command("linux"),
                         antigen_command("darwin").replace("shasum -a 256 -c -", "sha256sum -c -"))
        self.assertIn(f" https://raw.githubusercontent.com/zsh-users/antigen/{ANTIGEN_COMMIT}/bin/antigen.zsh && ",
                      antigen_command("linux"))
        self.assertIn(f'echo "{ANTIGEN_SHA256}  $HOME/.antigen/antigen.zsh.new" | sha256sum -c - && ',
                      antigen_command("linux"))
        self.assertNotIn("antigen", MANIFEST["dependencies"])
        self.assertEqual(MANIFEST["retired"]["dependencies"]["antigen"], [])

if __name__ == "__main__":
    unittest.main()

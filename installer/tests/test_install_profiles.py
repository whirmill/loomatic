"""Install profiles (stage 8f, #171): installer/profiles, `install --profile access-only` on a fixture home, the
profile in the install record; and antidote: on access-only a manual prerequisite (F5's antigen until #256), checked
for its pinned checkout; on the full profile mise's install, checked through its ~/.local/share/antidote link (#262).

Hermetic: temporary homes, a PATH of fakes that record any package-tool call (sudo among them) before the system
directories, no network; the commands run from this checkout.
"""
from __future__ import annotations

import importlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

from bootstrap_app.core import load_manifest
from gate_python import system_path
from fixture_tree import fixture_repo

ROOT = fixture_repo()  # never the checkout's trees (#228)
SYNC = ROOT / "installer/sync.py"

MANIFEST = load_manifest(ROOT / "installer/manifest.toml")
RECORD = ".local/state/loomatic/installed.json"
# A former full install's recorded dependencies (before the dependency engine retired, #239): git, the agent toolbelt
# agent-shell adopts (adopts_dependencies) and semgrep, which the semgrep component adopts. Under access-only none of
# them may bring its adopting component back into the record.
FORMER_DEPENDENCIES = ["git", *MANIFEST["components"]["agent-shell"]["adopts_dependencies"], "semgrep"]
# The package tools no access-only install may run; each fake records its call.
PACKAGE_TOOLS = ("uv", "brew", "mise", "npm", "curl", "wget", "sudo", "pacman", "apt-get", "dnf")
FAKE_TOOL = "#!/bin/sh\nprintf '%s\\n' \"{name} $*\" >> '{calls}'\nexit 0\n"
NO_NETWORK = {name: "http://127.0.0.1:9" for name in ("http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
                                                      "all_proxy", "ALL_PROXY")}
ZSH_FILES = {".zprofile": "dotfiles/zsh/.zprofile", ".zshenv": "dotfiles/zsh/.zshenv", ".zshrc": "dotfiles/zsh/.zshrc",
             ".p10k.zsh": "dotfiles/zsh/.p10k.zsh", ".zsh_plugins.txt": "dotfiles/zsh/.zsh_plugins.txt",
             ".bash_profile": "dotfiles/bash/.bash_profile"}
# antidote v2.4.0's commit (docs/package-sources.md, antidote) and the one before it, v2.3.0's.
ANTIDOTE_COMMIT = "db7fc72fe4def06248893584f43857c0858a7a3e"
ANTIDOTE_FORMER = "9bb69ab99c6f05d6e6ae237f7ce222eeeb5b4a14"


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
        self.assertFalse((self.home / ".config/mux").exists() or (self.home / ".config/loomux").exists()
                         or (self.home / ".config/systemd").exists())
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
        self.assertNotIn("dependencies", record)  # the record keeps no dependencies (#239)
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
        # components, not the former full selection's (nor those its former dependencies adopt: agent-shell, semgrep),
        # and no dependency (the profile installs none).
        record = self.home / RECORD
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "profile": "full", "dependencies": FORMER_DEPENDENCIES,
                                      "components": ["bash-login", "herdr", "mux", "pi", "rex", "zsh"]}))
        done = self.install("--yes", "--profile", "access-only", "--components", "zsh")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        # bash-login, recorded before, is one of the profile's: it stays recorded beside the zsh this run synced; the
        # record keeps no dependencies (the dependency engine retired, #239).
        self.assertEqual((self.record()["profile"], self.record()["components"], "dependencies" in self.record()),
                         ("access-only", ["bash-login", "zsh"], False))
        again = self.install("--yes", "--skip-dependency-install")
        self.assertEqual(again.returncode, 0, (again.stdout + again.stderr)[-4000:])
        self.assertEqual(self.record()["components"], ["bash-login", "zsh"])

    def test_a_stale_access_only_record_is_rewritten_then_left_alone(self) -> None:
        # umbrel's state (#239): the record already names access-only and this checkout, with a former full
        # install's components beside it (and its dependencies, from before the dependency engine retired, or none,
        # once a sync migrated them away). The next install rewrites it to what the profile syncs; the one after
        # leaves it byte-identical.
        record = self.home / RECORD
        record.parent.mkdir(parents=True)
        stale = {"format": 1, "profile": "access-only", "repo": str(ROOT), "time": "earlier",
                 "components": ["bash-login", "herdr", "mux", "pi", "rex", "zsh"]}
        for seeded in (stale, {**stale, "dependencies": FORMER_DEPENDENCIES}):
            with self.subTest(dependencies="dependencies" in seeded):
                record.write_text(json.dumps(seeded))
                done = self.install("--yes")
                self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
                self.assertEqual((self.record()["components"], "dependencies" in self.record()),
                                 (["bash-login", "zsh"], False))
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
        step = 'docs/package-sources.md, "access-only (a no-root Linux host)", step 3'
        self.assertNotIn("Manual step: the Herdr TUI", done.stdout)
        if not any((Path(entry) / "rex").exists() for entry in self.path.split(os.pathsep)):
            self.assertIn(f"[bootstrap] Manual step: the Rex Linux server is not installed (rex in ~/.local/bin or on "
                          f"PATH); see {step}", done.stdout)
        self.assertIn("[bootstrap] Manual step: antidote (~/.antidote) is missing", done.stdout)

    def test_the_profile_refuses_what_it_does_not_sync_before_writing_anything(self) -> None:
        overlay = self.root / "overlay"
        overlay.mkdir()
        for args, message in ((("--components", "zsh,git"), "syncs only zsh, bash-login, not git"),
                              (("--dependencies", "git"), "--dependencies is not available"),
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
                self.assertTrue(step["step"].startswith("docs/package-sources.md, "), step)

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


class AntidoteManualStepTests(InstallerHome):
    """On the access-only profile antidote is a manual prerequisite (as antigen was, F5): no run fetches it, and every
    run checks that ~/.antidote holds antidote.zsh with its git HEAD detached at the pinned commit, naming the command
    if not (#262: the full profile's antidote is mise's, MiseAntidoteCheckTests)."""

    def place(self, head: str | None) -> Path:
        """~/.antidote with antidote.zsh and, unless head is None, a .git/HEAD holding head."""
        root = self.home / ".antidote"
        (root / ".git").mkdir(parents=True, exist_ok=True)
        (root / "antidote.zsh").write_text("# antidote\n")
        if head is not None:
            (root / ".git/HEAD").write_text(head)
        return root

    def manual_lines(self, stdout: str) -> list[str]:
        return [line for line in stdout.splitlines() if line.startswith("[bootstrap] Manual step: antidote ")]

    def test_another_checkout_is_named_on_explicit_and_configuration_only_runs(self) -> None:
        for head in (f"{ANTIDOTE_FORMER}\n", "ref: refs/heads/main\n"):
            root = self.place(head)
            for extra in ((), ("--skip-dependency-install",)):
                with self.subTest(head=head, extra=extra):
                    done = self.install("--yes", "--profile", "access-only", "--components", "zsh", *extra)
                    self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
                    named = self.manual_lines(done.stdout)
                    self.assertEqual(len(named), 1, done.stdout[-4000:])
                    self.assertIn(f"is not checked out at v2.4.0 ({ANTIDOTE_COMMIT})", named[0])
                    self.assertIn(f"checkout -q --detach {ANTIDOTE_COMMIT}", named[0])
                    self.assertEqual((root / ".git/HEAD").read_text(), head, "the installer never moves it itself")
                    self.assertNotIn("antidote", self.package_calls())

    def test_the_pinned_checkout_is_accepted(self) -> None:
        self.place(f"{ANTIDOTE_COMMIT}\n")
        done = self.install("--yes", "--profile", "access-only", "--components", "zsh")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        self.assertEqual(self.manual_lines(done.stdout), [])

    def test_access_only_checks_the_checkout_whatever_the_mise_link(self) -> None:
        # A ~/.local/share/antidote link (a home that was a full one) neither satisfies nor joins the access-only check,
        # which names the missing checkout and nothing of mise's.
        install = self.home / ".local/share/mise/installs/http-antidote/2.4.0"
        install.mkdir(parents=True)
        (install / "antidote.zsh").write_text("# antidote\n")
        (self.home / ".local/share/antidote").symlink_to(install)
        done = self.install("--yes", "--profile", "access-only", "--components", "zsh")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        named = self.manual_lines(done.stdout)
        self.assertEqual(len(named), 1, done.stdout[-4000:])
        self.assertIn("antidote (~/.antidote) is missing", named[0])
        self.assertNotIn("http:antidote", done.stdout)
        self.assertEqual(self.package_calls(), "")

    def test_the_antidote_check_reads_a_bounded_head_and_never_blocks(self) -> None:
        antidote_state = engine(self, "bootstrap_app.local").__dict__.get("antidote_state")
        self.assertIsNotNone(antidote_state, "bootstrap_app.local names no antidote_state")
        root = self.place(None)
        head = root / ".git/HEAD"
        for text, problem in ((ANTIDOTE_COMMIT, None), (f"{ANTIDOTE_COMMIT}\n", None),
                              (ANTIDOTE_FORMER, "is not checked out"), (f"ref: refs/heads/{ANTIDOTE_COMMIT}\n",
                                                                         "is not checked out"),
                              (ANTIDOTE_COMMIT + "\n" + "#" * 256, "is not checked out"), ("", "is not checked out")):
            with self.subTest(text=text[:60]):
                head.write_text(text)
                found = antidote_state(root)
                if problem is None:
                    self.assertIsNone(found)
                else:
                    self.assertIn(problem, found or "")
        # A directory, a FIFO (never opened to block) or a missing HEAD is no checkout; no antidote.zsh is missing.
        head.unlink()
        self.assertEqual(antidote_state(root), "is not a git checkout")
        os.mkfifo(head)
        self.assertEqual(antidote_state(root), "is not a git checkout")
        head.unlink()
        head.mkdir()
        self.assertEqual(antidote_state(root), "is not a git checkout")
        head.rmdir()
        head.write_text(ANTIDOTE_COMMIT)
        (root / "antidote.zsh").unlink()
        self.assertEqual(antidote_state(root), "is missing")

    def test_the_named_command_checks_out_antidote_at_its_pinned_commit(self) -> None:
        # docs/package-sources.md carries the same command (tests/repo/test_bootstrap_docs.py).
        antidote_command = engine(self, "bootstrap_app.local").__dict__.get("antidote_command")
        self.assertIsNotNone(antidote_command, "bootstrap_app.local names no antidote_command")
        self.assertEqual(antidote_command(),
                         f"git init -q ~/.antidote && git -C ~/.antidote fetch -q --depth 1 "
                         f"https://github.com/mattmc3/antidote.git {ANTIDOTE_COMMIT} && "
                         f"git -C ~/.antidote -c advice.detachedHead=false checkout -q --detach {ANTIDOTE_COMMIT}")
        self.assertEqual(MANIFEST["retired"]["dependencies"]["antigen"], [])


class MiseAntidoteCheckTests(InstallerHome):
    """On the full profile antidote is mise's (#262): every run, explicit or configuration-only, checks that
    ~/.local/share/antidote points to mise's install of installer/mise.toml's http:antidote version (under
    MISE_DATA_DIR/installs), naming the explicit install if not, and the pinned checkout ~/.antidote ~/.zshrc falls back
    to meanwhile; ~/.antidote alone never satisfies it."""

    def mise_install(self, version: str = "2.4.0") -> Path:
        install = self.home / ".local/share/mise/installs/http-antidote" / version
        install.mkdir(parents=True)
        (install / "antidote.zsh").write_text("# antidote\n")
        return install

    def link(self, target: Path | str) -> Path:
        link = self.home / ".local/share/antidote"
        link.parent.mkdir(parents=True, exist_ok=True)
        link.symlink_to(target)
        return link

    def check_lines(self, stdout: str) -> list[str]:
        return [line for line in stdout.splitlines() if line.startswith("[bootstrap] antidote (~/")
                or line.startswith("[bootstrap] Manual step: antidote ")]

    def sync(self) -> subprocess.CompletedProcess[str]:
        done = self.install("--yes", "--components", "zsh", "--skip-dependency-install")
        self.assertEqual(done.returncode, 0, (done.stdout + done.stderr)[-4000:])
        return done

    def test_the_link_to_mises_pinned_install_is_accepted(self) -> None:
        self.link(self.mise_install())
        done = self.sync()
        self.assertEqual(self.check_lines(done.stdout), [])
        self.assertEqual(self.package_calls(), "")

    def test_a_missing_or_wrong_link_names_the_explicit_install(self) -> None:
        older = self.mise_install("2.3.0")
        elsewhere = self.root / "antidote"
        elsewhere.mkdir()
        (elsewhere / "antidote.zsh").write_text("# antidote\n")
        empty = self.home / ".local/share/mise/installs/http-antidote/2.4.0"
        for case, place, problem in (
                ("missing", None, "is missing"),
                ("another version", older, "does not point to mise's antidote 2.4.0"),
                ("outside mise", elsewhere, "does not point to mise's antidote 2.4.0"),
                ("not installed", empty, f"points to {empty}, which holds no antidote.zsh"),
                ("emptied install", "empty", f"points to {empty}, which holds no antidote.zsh"),
                ("a directory", "directory", "is not a link to mise's install")):
            with self.subTest(case):
                link = self.home / ".local/share/antidote"
                if link.is_symlink():
                    link.unlink()
                elif link.is_dir():
                    (link / "antidote.zsh").unlink()
                    link.rmdir()
                if place == "empty":
                    empty.mkdir(parents=True, exist_ok=True)
                    self.link(empty)
                elif place == "directory":
                    link.mkdir(parents=True)
                    (link / "antidote.zsh").write_text("# antidote\n")
                elif place is not None:
                    self.link(place)
                done = self.sync()
                named = self.check_lines(done.stdout)
                self.assertEqual(len(named), 1, done.stdout[-4000:])
                self.assertIn(f"antidote (~/.local/share/antidote) {problem}", named[0])
                self.assertIn("an explicit install installs http:antidote 2.4.0 from mise and links it there", named[0])
                self.assertTrue(named[0].endswith(": installer/sync.py install --yes"), named[0])
                self.assertIn("the managed zsh loads no plugins until then", named[0])
                self.assertEqual(self.package_calls(), "")

    def test_only_the_pinned_versions_directory_under_mises_installs_is_accepted(self) -> None:
        # #262 review: the link must resolve to exactly <installs>/<tool>/2.4.0, never the installs themselves, a
        # tool's directory or anything deeper (all named 2.4.0 where they can be), and its antidote.zsh must be a
        # regular file, not a link.
        installs = self.home / ".local/share/mise/installs"
        script = self.root / "antidote.zsh"
        script.write_text("# antidote\n")
        linked = installs / "http-antidote/2.4.0"
        for case, target, problem in (
                ("the installs themselves", installs, "does not point to mise's antidote 2.4.0"),
                ("a tool's directory", installs / "2.4.0", "does not point to mise's antidote 2.4.0"),
                ("the versions' directory", installs / "http-antidote", "does not point to mise's antidote 2.4.0"),
                ("deeper than a version", installs / "http-antidote/2.4.0/2.4.0",
                 "does not point to mise's antidote 2.4.0"),
                ("antidote.zsh a link", linked, f"points to {linked}, which holds no antidote.zsh")):
            with self.subTest(case):
                link = self.home / ".local/share/antidote"
                if link.is_symlink():
                    link.unlink()
                if installs.exists():
                    shutil.rmtree(installs)
                target.mkdir(parents=True)
                if target == linked:
                    (target / "antidote.zsh").symlink_to(script)
                else:
                    (target / "antidote.zsh").write_text("# antidote\n")
                self.link(target)
                done = self.sync()
                named = self.check_lines(done.stdout)
                self.assertEqual(len(named), 1, done.stdout[-4000:])
                self.assertIn(f"antidote (~/.local/share/antidote) {problem}", named[0])

    def test_a_checkout_off_the_pin_is_named_as_what_zshrc_sources(self) -> None:
        # #262 review: ~/.zshrc sources ~/.antidote/antidote.zsh whatever its HEAD, so a checkout off the pin is named
        # as what the shell loads meanwhile, not as no plugins at all.
        root = self.home / ".antidote"
        (root / ".git").mkdir(parents=True)
        (root / "antidote.zsh").write_text("# antidote\n")
        (root / ".git/HEAD").write_text("ref: refs/heads/main\n")
        done = self.sync()
        named = self.check_lines(done.stdout)
        self.assertEqual(len(named), 1, done.stdout[-4000:])
        self.assertIn("antidote (~/.local/share/antidote) is missing", named[0])
        self.assertIn("(~/.zshrc sources ~/.antidote until then, which is not checked out at v2.4.0", named[0])
        self.assertNotIn("loads no plugins", named[0])

    def test_the_pinned_checkout_alone_is_named_as_the_fallback(self) -> None:
        root = self.home / ".antidote"
        (root / ".git").mkdir(parents=True)
        (root / "antidote.zsh").write_text("# antidote\n")
        (root / ".git/HEAD").write_text(f"{ANTIDOTE_COMMIT}\n")
        done = self.sync()
        named = self.check_lines(done.stdout)
        self.assertEqual(len(named), 1, done.stdout[-4000:])
        self.assertIn("antidote (~/.local/share/antidote) is missing", named[0])
        self.assertIn("~/.zshrc sources the pinned checkout ~/.antidote until then", named[0])

if __name__ == "__main__":
    unittest.main()

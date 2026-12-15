#!/usr/bin/env python3
"""Pinned machine component selection (`--pin-selection` / `--unpin-selection`, issue #53).

Hermetic tests through the bootstrap CLI and app entry points (temporary homes, synthetic git repos
and temporary overlays): pinning a selection records it in installed.json and advances the commit,
later `install --yes` and `install --yes --changed-since installed` follow the pinned selection
instead of platform defaults (overlay selection still adds on top), `--unpin-selection` returns the
machine to defaults, and an unknown component in the pinned selection fails closed.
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
from typing import Any
from unittest import mock

sys.dont_write_bytecode = True

import bootstrap
import skill_selection
import bootstrap_app.install as bootstrap_install
from bootstrap import BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.overlay import OVERLAY_MANIFEST

REPO = Path(__file__).resolve().parents[2]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
# Pre-existing install record keys (installer/lib/loomatic_installer/bootstrap_app/selection.py). Any pinned selection
# field recorded in installed.json lives outside these standard keys.
STANDARD_RECORD_KEYS = frozenset({"format", "commit", "time", "repo", "components", "dependencies", "overlay"})


def _find_pinned_list(value: Any, expected: set[str]) -> list[str] | None:
    """Locate a list of component names equal (as a set) to `expected` inside a JSON value."""
    if isinstance(value, list) and all(isinstance(item, str) for item in value):
        if set(value) == expected:
            return value
        return None
    if isinstance(value, dict):
        for child in value.values():
            found = _find_pinned_list(child, expected)
            if found is not None:
                return found
    return None


def _replace_pinned_item(value: Any, old: str, new: str) -> bool:
    """Replace `old` with `new` in the first string list containing `old` inside `value`."""
    if isinstance(value, list) and all(isinstance(item, str) for item in value) and old in value:
        value[value.index(old)] = new
        return True
    if isinstance(value, dict):
        return any(_replace_pinned_item(child, old, new) for child in value.values())
    return False


def _pinned_extra_fields(record: dict[str, Any]) -> dict[str, Any]:
    return {key: value for key, value in record.items() if key not in STANDARD_RECORD_KEYS}


class PinSelectionTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="pin-selection-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.git_env = {
            **os.environ,
            "GIT_CONFIG_GLOBAL": str(self.root / "gitconfig"),
            "GIT_CONFIG_NOSYSTEM": "1",
        }
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.git("init", "-q", "-b", "main")
        self.write_repo("installer/legacy/retired-paths.json", "{}\n")
        self.write_repo("installer/manifest.toml", (REPO / "installer/manifest.toml").read_text(encoding="utf-8"))
        self.write_repo("skills/selection.toml", (REPO / "skills/selection.toml").read_text(encoding="utf-8"))
        # The selection's external sources (#174: forge-task in tools/forge/lib) must exist where it maps them.
        for source in sorted({s for mapping in skill_selection.load(REPO).sources.values() for s in mapping.values()}):
            self.write_repo(source, (REPO / source).read_text(encoding="utf-8"))
        self.write_repo("README.md", "base\n")
        self.base = self.commit("base")

    def git(self, *args: str) -> str:
        return subprocess.run(
            ["git", "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", *args],
            cwd=self.repo,
            env=self.git_env,
            check=True,
            capture_output=True,
            text=True,
        ).stdout.strip()

    def write_repo(self, relative: str, text: str) -> None:
        target = self.repo / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text, encoding="utf-8")

    def commit(self, message: str) -> str:
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")

    def record_path(self, home: Path | None = None) -> Path:
        return (home or self.home) / ".local/state/loomatic/installed.json"

    def read_record(self, home: Path | None = None) -> dict[str, Any]:
        return json.loads(self.record_path(home).read_text(encoding="utf-8"))

    def default_components(self, home: Path | None = None) -> list[str]:
        app = BootstrapApp(repo_root=self.repo, home=home or self.home, manifest=MANIFEST, dry_run=True)
        return app.default_components()

    def run_cli_install(
        self,
        *extra_args: str,
        home: Path | None = None,
    ) -> tuple[int, list[str], list[str], str, str]:
        """Run `bootstrap.main(['install', '--yes', ...])` hermetically with side effects stubbed.

        Captures SystemExit (e.g. argparse exit 2 on unrecognized flags) and BootstrapError (exit 1,
        mirroring bootstrap.py's __main__ block) so callers can assert on exit code and diagnostics.
        """
        target_home = home or self.home
        synced: list[str] = []
        installed_deps: list[str] = []
        clean_env = {
            key: value for key, value in os.environ.items()
            if not key.startswith(("LOOMATIC_", "XDG_", "GIT_CONFIG_"))
            and key not in ("CODEX_HOME", "PI_CODING_AGENT_DIR", "CLAUDE_CONFIG_DIR")
        }
        clean_env["HOME"] = str(target_home)
        clean_env["CLAUDE_CONFIG_DIR"] = ""
        stdout_buf = io.StringIO()
        stderr_buf = io.StringIO()
        with (
            mock.patch.dict(os.environ, clean_env, clear=True),
            mock.patch.object(bootstrap, "__file__", str(self.repo / "installer/lib/loomatic_installer/bootstrap.py")),
            mock.patch.object(BootstrapApp, "doctor", return_value={"issues": []}),
            mock.patch.object(BootstrapApp, "install_dependency", autospec=True,
                              side_effect=lambda _self, name: installed_deps.append(name)),
            mock.patch.object(BootstrapApp, "sync_component", autospec=True,
                              side_effect=lambda _self, name: synced.append(name)),
            mock.patch.object(BootstrapApp, "install_pi_extensions", return_value=None),
            mock.patch.object(BootstrapApp, "install_antigen", return_value=None),
            mock.patch.object(BootstrapApp, "clear_zsh_runtime_artifacts", return_value=None),
            mock.patch.object(BootstrapApp, "ensure_local_templates", return_value=None),
            mock.patch.object(BootstrapApp, "print_next_steps", return_value=None),
            mock.patch.object(BootstrapApp, "record_hook_python", return_value=None),
            mock.patch.object(BootstrapApp, "apply_overlay", return_value=None),
            mock.patch.object(bootstrap_install, "render_codex_config", return_value=None),
            contextlib.redirect_stdout(stdout_buf),
            contextlib.redirect_stderr(stderr_buf),
        ):
            try:
                code = bootstrap.main(["install", "--yes", "--home", str(target_home), *extra_args])
            except SystemExit as exit_exc:
                code = exit_exc.code if isinstance(exit_exc.code, int) else 1
            except BootstrapError as error:
                stderr_buf.write(f"bootstrap error: {error}\n")
                code = 1
        return code, synced, installed_deps, stdout_buf.getvalue(), stderr_buf.getvalue()

    def test_pin_selection_records_selection_and_advances_commit(self) -> None:
        code, synced, _deps, out, err = self.run_cli_install(
            "--components", "zsh,git,mux,nvim", "--pin-selection",
        )
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux", "nvim"})
        for unselected in ("codex", "claude", "pi", "antigravity", "herdr", "engram-memory"):
            self.assertNotIn(unselected, synced)

        record = self.read_record()
        self.assertEqual(record["commit"], self.base)
        self.assertTrue({"zsh", "git", "mux", "nvim"} <= set(record["components"]))
        extra = _pinned_extra_fields(record)
        self.assertIsNotNone(
            _find_pinned_list(extra, {"zsh", "git", "mux", "nvim"}),
            f"installed.json did not record the pinned selection outside standard keys: {record!r}",
        )

        # Contrast: a plain partial --components install without --pin-selection does not advance commit.
        partial_home = self.root / "partial-home"
        partial_home.mkdir()
        code, synced, _deps, out, err = self.run_cli_install("--components", "zsh,git", home=partial_home)
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git"})
        self.assertIsNone(self.read_record(partial_home).get("commit"))

        # Dry run with --pin-selection writes nothing.
        dry_home = self.root / "dry-home"
        dry_home.mkdir()
        code, _synced, _deps, out, err = self.run_cli_install(
            "--dry-run", "--components", "zsh,git", "--pin-selection", home=dry_home,
        )
        self.assertEqual(code, 0, err + out)
        self.assertFalse(self.record_path(dry_home).exists())

    def test_plain_install_uses_pinned_selection_advances_commit_and_repinning_replaces_it(self) -> None:
        code, synced, _deps, out, err = self.run_cli_install(
            "--components", "zsh,git,mux", "--pin-selection",
        )
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux"})
        self.assertEqual(self.read_record()["commit"], self.base)

        self.write_repo("dotfiles/git/.gitconfig", "[user]\n\tname = changed\n")
        self.write_repo("dotfiles/claude/.claude/CLAUDE.md", "# changed\n")
        c2 = self.commit("update git and claude")

        # Plain `install --yes` uses the pinned selection, never platform defaults, and advances commit.
        code, synced, _deps, out, err = self.run_cli_install()
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux"})
        self.assertEqual(self.read_record()["commit"], c2)
        self.assertIsNotNone(_find_pinned_list(_pinned_extra_fields(self.read_record()), {"zsh", "git", "mux"}))

        # A partial `--components git` without `--pin-selection` keeps the pin and does not advance commit.
        self.write_repo("dotfiles/git/.gitconfig", "[user]\n\tname = changed-again\n")
        c3 = self.commit("update git again")
        code, synced, _deps, out, err = self.run_cli_install("--components", "git")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(synced, ["git"])
        self.assertEqual(self.read_record()["commit"], c2)
        self.assertIsNotNone(_find_pinned_list(_pinned_extra_fields(self.read_record()), {"zsh", "git", "mux"}))

        # Re-pinning replaces the pinned selection and advances commit.
        code, synced, _deps, out, err = self.run_cli_install("--components", "zsh,git", "--pin-selection")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git"})
        self.assertEqual(self.read_record()["commit"], c3)

        code, synced, _deps, out, err = self.run_cli_install()
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git"})
        self.assertNotIn("mux", synced)

    def test_changed_since_installed_uses_pinned_selection_for_components_core_and_deps(self) -> None:
        code, synced, _deps, out, err = self.run_cli_install(
            "--components", "zsh,git,mux,nvim", "--pin-selection",
        )
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux", "nvim"})
        self.assertEqual(self.read_record()["commit"], self.base)

        # Changes to unselected defaults sync nothing and still advance the recorded commit.
        self.write_repo("dotfiles/claude/.claude/CLAUDE.md", "# updated\n")
        self.write_repo("tools/mux/bin/herdr-service", "#!/bin/sh\necho updated\n")
        c2 = self.commit("unselected defaults only")
        code, synced, _deps, out, err = self.run_cli_install("--changed-since", "installed")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(synced, [])
        self.assertEqual(self.read_record()["commit"], c2)

        # Mixed commit: only the changed pinned components sync.
        self.write_repo("tools/mux/bin/lane", "#!/bin/sh\necho mux\n")
        self.write_repo("dotfiles/nvim/.config/nvim/init.lua", "-- updated\n")
        self.write_repo("dotfiles/codex/.codex/AGENTS.md", "# updated\n")
        c3 = self.commit("mux, nvim, and codex")
        code, synced, _deps, out, err = self.run_cli_install("--changed-since", "installed")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"mux", "nvim"})
        self.assertEqual(self.read_record()["commit"], c3)

        # Installer core change: re-syncs the pinned selection only, never unselected defaults.
        self.write_repo("installer/lib/loomatic_installer/bootstrap_sync.py", "# changed\n")
        c4 = self.commit("installer core")
        code, synced, _deps, out, err = self.run_cli_install("--changed-since", "installed")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux", "nvim"})
        self.assertEqual(self.read_record()["commit"], c4)

        # Dependency table bumps: installs a pinned component's dependency, skips an unselected harness's.
        manifest_text = (self.repo / "installer/manifest.toml").read_text(encoding="utf-8")
        claude_pin = MANIFEST["dependencies"]["claude-code"]["pinned_version"]
        nvim_min = MANIFEST["dependencies"]["neovim"]["minimum_version"]
        updated = manifest_text.replace(f'pinned_version = "{claude_pin}"', 'pinned_version = "9.9.9"', 1)
        updated = updated.replace(f'minimum_version = "{nvim_min}"', 'minimum_version = "0.99.0"', 1)
        self.assertNotEqual(updated, manifest_text)
        self.write_repo("installer/manifest.toml", updated)
        c5 = self.commit("bump claude-code and neovim")
        code, _synced, deps, out, err = self.run_cli_install("--changed-since", "installed")
        self.assertEqual(code, 0, err + out)
        self.assertIn("neovim", deps)
        self.assertNotIn("claude-code", deps)
        self.assertEqual(self.read_record()["commit"], c5)

    def test_overlay_selection_adds_on_top_of_pinned_selection(self) -> None:
        overlay = self.root / "overlay"
        overlay.mkdir()
        (overlay / OVERLAY_MANIFEST).write_text(
            'format = 1\n'
            '[selection]\ncomponents = ["posting"]\n'
            '[machines.umbrel.selection]\ncomponents = ["lazydocker"]\n',
            encoding="utf-8",
        )

        code, synced, _deps, out, err = self.run_cli_install("--components", "zsh,git,mux", "--pin-selection")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux"})

        self.write_repo("README.md", "v2\n")
        c2 = self.commit("v2")
        code, synced, _deps, out, err = self.run_cli_install(
            "--overlay", str(overlay), "--overlay-machine", "umbrel",
        )
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux", "posting", "lazydocker"})
        for unselected in ("codex", "claude", "pi", "antigravity", "herdr"):
            self.assertNotIn(unselected, synced)
        record = self.read_record()
        self.assertEqual(record["commit"], c2)
        self.assertEqual(record["overlay"], {"path": str(overlay), "machine": "umbrel"})

        # Remembered overlay + pinned selection: subsequent `--changed-since installed` picks both pinned
        # and overlay-installed components, while ignoring unselected defaults.
        self.write_repo("dotfiles/posting/.config/posting/config.yaml", "theme: nord\n")
        self.write_repo("dotfiles/git/.gitconfig", "[user]\n\tname = overlay\n")
        self.write_repo("dotfiles/claude/.claude/CLAUDE.md", "# ignored\n")
        c3 = self.commit("posting, git, claude")
        code, synced, _deps, out, err = self.run_cli_install("--changed-since", "installed")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"git", "posting"})
        self.assertEqual(self.read_record()["commit"], c3)

    def test_unpin_selection_returns_machine_to_defaults(self) -> None:
        code, synced, _deps, out, err = self.run_cli_install("--components", "zsh,git,mux", "--pin-selection")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "mux"})

        self.write_repo("dotfiles/claude/.claude/CLAUDE.md", "# updated\n")
        c2 = self.commit("claude change")

        code, synced, _deps, out, err = self.run_cli_install("--unpin-selection")
        self.assertEqual(code, 0, err + out)
        defaults = set(self.default_components())
        self.assertTrue(defaults <= set(synced), f"expected all defaults {sorted(defaults)}, got {sorted(synced)}")
        record = self.read_record()
        self.assertEqual(record["commit"], c2)
        self.assertIsNone(
            _find_pinned_list(_pinned_extra_fields(record), {"zsh", "git", "mux"}),
            f"installed.json still holds pinned selection after --unpin-selection: {record!r}",
        )

        # Subsequent `--changed-since installed` and plain `install --yes` use platform defaults again.
        self.write_repo("dotfiles/claude/.claude/CLAUDE.md", "# updated again\n")
        c3 = self.commit("claude change 2")
        code, synced, _deps, out, err = self.run_cli_install("--changed-since", "installed")
        self.assertEqual(code, 0, err + out)
        self.assertEqual(synced, ["claude"])
        self.assertEqual(self.read_record()["commit"], c3)

        code, synced, _deps, out, err = self.run_cli_install()
        self.assertEqual(code, 0, err + out)
        self.assertTrue(defaults <= set(synced))

    def test_fail_closed_unknown_component_when_pinning(self) -> None:
        for bad in ("no-such-component", "yazi"):
            with self.subTest(bad=bad):
                fresh = self.root / f"fresh-{bad}"
                fresh.mkdir()
                code, synced, _deps, out, err = self.run_cli_install(
                    "--components", f"zsh,{bad}", "--pin-selection", home=fresh,
                )
                self.assertEqual(code, 1, f"expected BootstrapError exit 1 for {bad}, got {code}: {err}{out}")
                self.assertIn(bad, err + out)
                self.assertEqual(synced, [])
                self.assertFalse(self.record_path(fresh).exists())

        # Refusing an unknown component preserves an existing valid pin and commit.
        code, _synced, _deps, out, err = self.run_cli_install("--components", "zsh,git", "--pin-selection")
        self.assertEqual(code, 0, err + out)
        self.write_repo("README.md", "v2\n")
        self.commit("v2")
        code, synced, _deps, out, err = self.run_cli_install("--components", "zsh,no-such-component", "--pin-selection")
        self.assertEqual(code, 1, err + out)
        self.assertIn("no-such-component", err + out)
        self.assertEqual(synced, [])
        self.assertEqual(self.read_record()["commit"], self.base)

    def test_fail_closed_unknown_component_in_recorded_pinned_selection(self) -> None:
        # Case 1 (schema-independent): a component that was validly pinned is later removed from the manifest.
        code, synced, _deps, out, err = self.run_cli_install(
            "--components", "zsh,git,harlequin", "--pin-selection",
        )
        self.assertEqual(code, 0, err + out)
        self.assertEqual(set(synced), {"zsh", "git", "harlequin"})
        self.assertEqual(self.read_record()["commit"], self.base)

        # Remove [components.harlequin] and its [[components.harlequin.sync_roots]] from the synthetic manifest.
        lines = (self.repo / "installer/manifest.toml").read_text(encoding="utf-8").splitlines(keepends=True)
        filtered: list[str] = []
        skipping = False
        for line in lines:
            stripped = line.strip()
            if stripped.startswith("["):
                skipping = stripped in ("[components.harlequin]", "[[components.harlequin.sync_roots]]")
            if not skipping:
                filtered.append(line)
        self.write_repo("installer/manifest.toml", "".join(filtered))
        self.commit("drop harlequin from manifest")

        for args in ((), ("--changed-since", "installed")):
            with self.subTest(case="dropped-from-manifest", args=args):
                code, synced, _deps, out, err = self.run_cli_install(*args)
                self.assertEqual(code, 1, f"expected fail-closed exit 1 for {args}, got {code}: {err}{out}")
                self.assertIn("harlequin", err + out)
                self.assertEqual(synced, [])
                self.assertEqual(self.read_record()["commit"], self.base)

        # Case 2: installed.json's pinned selection itself holds an unknown or removed component name.
        self.write_repo("installer/manifest.toml", (REPO / "installer/manifest.toml").read_text(encoding="utf-8"))
        restored = self.commit("restore manifest")
        for bad in ("no-such-component", "yazi"):
            tampered_home = self.root / f"tampered-{bad}"
            tampered_home.mkdir()
            code, _synced, _deps, out, err = self.run_cli_install(
                "--components", "zsh,git", "--pin-selection", home=tampered_home,
            )
            self.assertEqual(code, 0, err + out)
            record = self.read_record(tampered_home)
            extra = _pinned_extra_fields(record)
            self.assertTrue(_replace_pinned_item(extra, "git", bad), f"could not locate pinned list in {record!r}")
            record.update(extra)
            self.record_path(tampered_home).write_text(json.dumps(record), encoding="utf-8")
            for args in ((), ("--changed-since", "installed")):
                with self.subTest(case=f"tampered-{bad}", args=args):
                    code, synced, _deps, out, err = self.run_cli_install(*args, home=tampered_home)
                    self.assertEqual(code, 1, f"expected fail-closed exit 1 for {bad} {args}, got {code}: {err}{out}")
                    self.assertIn(bad, err + out)
                    self.assertEqual(synced, [])
                    self.assertEqual(self.read_record(tampered_home)["commit"], restored)

    def test_cli_subprocess_pin_selection_syncs_only_pinned_components(self) -> None:
        env = {
            key: value for key, value in os.environ.items()
            if not key.startswith(("XDG_", "LOOMATIC_")) and key not in ("CODEX_HOME", "PI_CODING_AGENT_DIR")
        }
        env.update(HOME=str(self.home), CLAUDE_CONFIG_DIR="")

        def run_real(*args: str) -> subprocess.CompletedProcess[str]:
            return subprocess.run(
                [sys.executable, str(REPO / "installer/sync.py"), "install", "--yes",
                 "--skip-dependency-install", "--home", str(self.home), *args],
                capture_output=True, text=True, env=env, timeout=120,
            )

        pinned = run_real("--components", "git", "--pin-selection")
        self.assertEqual(pinned.returncode, 0, pinned.stderr + pinned.stdout[-2000:])
        self.assertTrue((self.home / ".gitconfig").is_file())
        self.assertFalse((self.home / ".claude/CLAUDE.md").exists())
        self.assertFalse((self.home / ".codex/AGENTS.md").exists())
        self.assertFalse((self.home / ".zshrc").exists())

        again = run_real()
        self.assertEqual(again.returncode, 0, again.stderr + again.stdout[-2000:])
        self.assertTrue((self.home / ".gitconfig").is_file())
        self.assertFalse((self.home / ".claude/CLAUDE.md").exists())
        self.assertFalse((self.home / ".codex/AGENTS.md").exists())
        self.assertFalse((self.home / ".zshrc").exists())


if __name__ == "__main__":
    unittest.main()

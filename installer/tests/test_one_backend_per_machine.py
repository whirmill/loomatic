#!/usr/bin/env python3
"""One multiplexer backend per machine (#239, owner decision 2026-12-16): the default selection installs the backend the
machine is told (install --mux-backend, else the remembered overlay's mux config, else ~/.config/mux/config.toml, else
the install profile's mux_backend) and no backend when nothing tells it (no built-in one: the interactive selector asks,
--yes goes on without one and says how to choose); a backend a home already has stays selected, so a sync uninstalls
nothing. Temporary homes; the selection runs as dry runs with the sync and package steps recorded, not run."""
from __future__ import annotations

import contextlib
import dataclasses
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

import bootstrap
from bootstrap import BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.profiles import Profile, parse_profile
from bootstrap_platforms import BasePlatform, LinuxPlatform, MacOSPlatform
from bootstrap_tui import BootstrapTUI
from gate_python import system_path
from loomatic_paths import INSTALL_RECORD
from fixture_tree import fixture_repo, provide_fake_go

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
BACKENDS = ("rex", "herdr")
MUX_CONFIG = ".config/mux/config.toml"
NONE_LINE = "[bootstrap] Multiplexer backend: none installed, nothing chose one (there is no built-in one); choose it with"


def platform_for(key: str) -> BasePlatform:
    platform: BasePlatform = MacOSPlatform() if key == "darwin" else LinuxPlatform()
    platform.key = key
    platform.installer_priority = ("brew",) if key == "darwin" else ("apt-get", "dnf", "yay", "pacman", "brew")
    return platform


def clean_env(home: Path) -> dict[str, str]:
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("XDG_", "LOOMATIC_", "MUX_")) and key != "CODEX_HOME"}
    env.update(HOME=str(home), CLAUDE_CONFIG_DIR="", PATH=system_path(), LOOMATIC_REX_AGENT_SETUP="0",
               LOOMATIC_HERDR_AGENT_SETUP="0")
    return env


def write_record(home: Path, **record: Any) -> None:
    path = home / INSTALL_RECORD
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"format": 1, "dependencies": [], **record}), encoding="utf-8")


class Home(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()

    def select(self, *args: str, platform: str = "linux", tui: type | None = None) -> tuple[list[str], str]:
        """The components an install --dry-run (--yes unless tui) syncs, and its output."""
        synced: list[str] = []
        output = io.StringIO()
        with contextlib.ExitStack() as stack:
            stack.enter_context(patch.dict(os.environ, clean_env(self.home), clear=True))
            stack.enter_context(patch.object(BootstrapApp, "sync_component", autospec=True,
                                             side_effect=lambda _self, name: synced.append(name)))
            stack.enter_context(patch("bootstrap_app.selection.detect_platform",
                                      side_effect=lambda: platform_for(platform)))
            stack.enter_context(patch.object(bootstrap, "REPO_ROOT", REPO))
            if tui is not None:
                stack.enter_context(patch.object(bootstrap, "should_launch_tui", return_value=True))
                stack.enter_context(patch.object(bootstrap, "BootstrapTUI", tui))
            stack.enter_context(contextlib.redirect_stdout(output))
            try:
                code = bootstrap.main(["install", *(() if tui else ("--yes",)), "--dry-run", "--home",
                                       str(self.home), *args])
            except BootstrapError as error:
                self.fail(f"install --dry-run failed: {error}\n{output.getvalue()}")
        self.assertEqual(code, 0, output.getvalue())
        return synced, output.getvalue()

    def backends(self, synced: list[str]) -> list[str]:
        return sorted(name for name in synced if name in BACKENDS)


class NewMachineTests(Home):
    def test_no_default_names_a_backend(self) -> None:
        for platform, names in MANIFEST["defaults"]["components"].items():
            self.assertFalse(set(BACKENDS) & set(names), f"a backend is a built-in {platform} default")
        for name in BACKENDS:
            self.assertEqual(MANIFEST["components"][name].get("installed_marker"),
                             f"~/.local/state/loomatic/{name}.installed")

    def test_a_machine_told_nothing_installs_no_backend_and_says_how_to_choose(self) -> None:
        for platform in ("darwin", "linux"):
            with self.subTest(platform=platform):
                synced, output = self.select(platform=platform)
                self.assertEqual(self.backends(synced), [])
                # The rest of the install goes on: the other defaults sync.
                self.assertTrue({"mux", "zsh", "git", "claude"} <= set(synced), synced)
                self.assertIn(f"{NONE_LINE} install --yes --mux-backend rex|herdr", output)
                self.assertNotIn("github:herdrdev/herdr", output)
                self.assertNotIn("http:rex", output)
                self.assertEqual(list(self.home.iterdir()), [], "a dry run writes nothing")

    def test_install_mux_backend_selects_that_backend_only(self) -> None:
        for backend, other in (("rex", "herdr"), ("herdr", "rex")):
            with self.subTest(backend=backend):
                synced, output = self.select("--mux-backend", backend)
                self.assertEqual(self.backends(synced), [backend])
                self.assertNotIn(NONE_LINE, output)
                # Its package step only: the Linux Rex server or the Herdr TUI.
                step = next((line for line in output.splitlines() if "mise install --locked" in line), "")
                self.assertIn({"rex": "http:rex", "herdr": "github:herdrdev/herdr"}[backend], step)
                self.assertNotIn({"rex": "http:rex", "herdr": "github:herdrdev/herdr"}[other], step)

    def test_the_homes_mux_config_tells_the_backend(self) -> None:
        config = self.home / MUX_CONFIG
        config.parent.mkdir(parents=True)
        config.write_text('backend = "herdr"\n')
        synced, output = self.select()
        self.assertEqual(self.backends(synced), ["herdr"])
        self.assertNotIn(NONE_LINE, output)
        # --mux-backend wins over the file.
        synced, _ = self.select("--mux-backend", "rex")
        self.assertEqual(self.backends(synced), ["rex"])

    def overlay(self, backend: str) -> Path:
        overlay = self.root / "overlay"
        overlay.mkdir(exist_ok=True)
        (overlay / "mux.toml").write_text(f'backend = "{backend}"\n')
        (overlay / "loomatic-overlay.toml").write_text('format = 1\n\n[files]\n"~/.config/mux/config.toml" = "mux.toml"\n')
        return overlay

    def test_the_overlays_mux_config_tells_the_backend(self) -> None:
        synced, output = self.select("--overlay", str(self.overlay("rex")))
        self.assertEqual(self.backends(synced), ["rex"])
        self.assertNotIn(NONE_LINE, output)

    def test_the_overlays_mux_config_wins_over_the_homes(self) -> None:
        # The overlay installs its file over the home's in this run: its backend is the one the machine is told.
        config = self.home / MUX_CONFIG
        config.parent.mkdir(parents=True)
        config.write_text('backend = "herdr"\n')
        synced, _ = self.select("--overlay", str(self.overlay("rex")))
        self.assertEqual(self.backends(synced), ["rex"])

    def test_the_homes_mux_config_wins_over_the_profiles_backend(self) -> None:
        config = self.home / MUX_CONFIG
        config.parent.mkdir(parents=True)
        config.write_text('backend = "rex"\n')
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=True)
        app.platform = platform_for("linux")
        app.profile = Profile("owner", "An owner's profile.", None, True, (), "herdr")
        self.assertEqual(app.machine_mux_backend(), "rex")
        self.assertEqual([name for name in app.default_components() if name in BACKENDS], ["rex"])

    def test_a_profile_may_name_its_backend(self) -> None:
        self.assertIn("mux_backend", {field.name for field in dataclasses.fields(Profile)})
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=True)
        app.platform = platform_for("linux")
        self.assertFalse(set(BACKENDS) & set(app.default_components()))
        app.profile = Profile("owner", "An owner's profile.", None, True, (), "herdr")
        self.assertIn("herdr", app.default_components())
        self.assertNotIn("rex", app.default_components())
        # The machine's own choice wins over the profile's.
        app.told_mux_backend = "rex"
        self.assertEqual([name for name in app.default_components() if name in BACKENDS], ["rex"])

    def test_profile_backends_are_validated(self) -> None:
        base = {"description": "d", "components": ["zsh"], "package_steps": False}
        for data, message in (({**base, "mux_backend": "tmux"}, "mux_backend must be one of rex, herdr"),
                              ({**base, "mux_backend": "rex",
                                "manual": [{"name": "the Herdr TUI", "commands": ["herdr"], "step": "docs"}]},
                               "names the other backend")):
            with self.subTest(data=data), self.assertRaisesRegex(ValueError, message):
                parse_profile("p", data, MANIFEST, "p.toml")
        try:
            parsed = parse_profile("p", {**base, "mux_backend": "rex"}, MANIFEST, "p.toml").mux_backend
        except ValueError as error:
            parsed = str(error)
        self.assertEqual(parsed, "rex")


class InteractiveChoiceTests(Home):
    def recording_tui(self, choice: str | None) -> tuple[type, list[dict[str, Any]]]:
        offers: list[dict[str, Any]] = []

        class Recorder(BootstrapTUI):
            def run(self) -> list[str]:
                offers.append({"offer": self.offer_mux_backend})
                while self.offer_mux_backend and self.mux_backend != choice:
                    self.cycle_mux_backend()
                return [item["name"] for item in self.items
                        if item["section"] == "component" and item["name"] in self.selected]

        return Recorder, offers

    def test_an_interactive_install_told_nothing_asks_and_installs_the_answer(self) -> None:
        tui, offers = self.recording_tui("herdr")
        synced, output = self.select(tui=tui)
        self.assertEqual(offers, [{"offer": True}])
        self.assertEqual(self.backends(synced), ["herdr"])
        self.assertIn('backend = "herdr"', output)  # the choice is written (a dry run says so)

    def test_an_interactive_install_told_a_backend_does_not_ask(self) -> None:
        tui, offers = self.recording_tui(None)
        synced, _ = self.select("--mux-backend", "rex", tui=tui)
        self.assertEqual(offers, [{"offer": False}])
        self.assertEqual(self.backends(synced), ["rex"])

    def test_an_interactive_install_whose_overlay_tells_the_backend_does_not_ask(self) -> None:
        overlay = self.root / "overlay"
        overlay.mkdir()
        (overlay / "mux.toml").write_text('backend = "herdr"\n')
        (overlay / "loomatic-overlay.toml").write_text('format = 1\n\n[files]\n"~/.config/mux/config.toml" = "mux.toml"\n')
        tui, offers = self.recording_tui(None)
        synced, _ = self.select("--overlay", str(overlay), tui=tui)
        self.assertEqual(offers, [{"offer": False}])
        self.assertEqual(self.backends(synced), ["herdr"])

    def test_the_choice_selects_its_component_and_takes_back_the_one_it_selected(self) -> None:
        items = [{"name": name, "section": "component", "group": "shell"} for name in ("herdr", "mux", "rex")]
        tui = BootstrapTUI(items=items, component_defaults=["mux"], context={"os": "linux", "package_manager": "apt"},
                           offer_mux_backend=True)
        seen = []
        for _ in range(3):
            tui.cycle_mux_backend()
            seen.append((tui.mux_backend, sorted(tui.selected)))
        # The third cycle returns to not set and takes back the herdr the second one selected.
        self.assertEqual(seen, [("rex", ["mux", "rex"]), ("herdr", ["herdr", "mux"]), (None, ["mux"])])
        # A backend selected by hand stays through every cycle, back to not set included.
        tui.selected.add("herdr")
        seen = []
        for _ in range(3):
            tui.cycle_mux_backend()
            seen.append((tui.mux_backend, sorted(tui.selected)))
        self.assertEqual(seen, [("rex", ["herdr", "mux", "rex"]), ("herdr", ["herdr", "mux"]),
                                (None, ["herdr", "mux"])])

    def press(self, keys: str, *, index: int = 0) -> BootstrapTUI:
        """The selector after keys (then Enter), through its real key loop on a fake screen (no terminal)."""
        items = [{"name": name, "display_name": name, "section": "component", "group": "shell", "description": "",
                  "consequences": [], "targets": [], "backup_targets": [], "status": "", "strategy": "sync",
                  "meta": [], "managed_sections": []} for name in ("herdr", "mux", "rex")]
        tui = BootstrapTUI(items=items, component_defaults=["mux"],
                           context={"os": "linux", "package_manager": "apt"}, offer_mux_backend=True)
        tui.index = index
        pending = [ord(key) for key in keys] + [10]

        class Screen:
            def getmaxyx(self) -> tuple[int, int]:
                return 40, 120

            def getch(self) -> int:
                return pending.pop(0)

            def __getattr__(self, name: str) -> Any:
                return lambda *args, **kwargs: None  # drawing calls

        with patch("bootstrap_tui.curses.curs_set"), patch("bootstrap_tui.curses.has_colors", return_value=False):
            tui._run(Screen())
        self.assertTrue(tui.applied)
        return tui

    def test_a_reset_key_that_drops_the_chosen_backend_drops_the_choice(self) -> None:
        # m chose rex (selecting it); d/r or n then reset the selection without it: Enter must not write a backend the
        # install does not bring.
        self.assertEqual((self.press("m").mux_backend, sorted(self.press("m").selected)), ("rex", ["mux", "rex"]))
        for key in "drn":
            with self.subTest(key=key):
                tui = self.press("m" + key)
                self.assertNotIn("rex", tui.selected)
                self.assertIsNone(tui.mux_backend)
        # a (all) keeps the chosen backend's component, so the choice stays; Space on it (index 2) drops both.
        self.assertEqual(self.press("ma").mux_backend, "rex")
        tui = self.press("ma ", index=2)
        self.assertEqual((tui.mux_backend, "rex" in tui.selected), (None, False))

class ExistingMachineTests(Home):
    def test_a_development_machine_keeps_both_backends(self) -> None:
        # The Mac and tuxedo: an install record from when both were defaults, with or without a told backend.
        write_record(self.home, components=["git", "herdr", "mux", "rex", "zsh"])
        for args in ((), ("--mux-backend", "rex")):
            with self.subTest(args=args):
                synced, output = self.select(*args)
                self.assertEqual(self.backends(synced), ["herdr", "rex"])
                self.assertNotIn(NONE_LINE, output)
        _, output = self.select("--mux-backend", "rex")
        self.assertIn("[bootstrap] Multiplexer backends this home has: also syncing herdr", output)

    def test_a_backend_shown_only_by_its_marker_stays(self) -> None:
        marker = self.home / ".local/state/loomatic/herdr.installed"
        marker.parent.mkdir(parents=True)
        marker.write_text("herdr installed by loomatic bootstrap\n")
        synced, _ = self.select()
        self.assertEqual(self.backends(synced), ["herdr"])

    def test_a_pinned_selection_says_what_the_machine_has(self) -> None:
        write_record(self.home, components=["herdr", "zsh"], pinned_components=["zsh"])
        synced, _ = self.select()
        self.assertEqual(self.backends(synced), [])

    def test_the_configuration_only_sync_keeps_the_herdr_a_home_has(self) -> None:
        # The post-merge's command on a development machine: Herdr stays synced, recorded and marked.
        write_record(self.home, components=["git", "herdr", "mux", "rex", "zsh"])
        antidote = self.home / ".antidote/antidote.zsh"
        antidote.parent.mkdir(parents=True)
        antidote.write_text("# fixture\n")
        provide_fake_go(self.home, REPO)  # herdr's and rex's Go commands (#308): the pinned Go, stood in for
        done = subprocess.run([sys.executable, str(REPO / "installer/sync.py"), "install", "--yes",
                               "--skip-dependency-install", "--home", str(self.home)],
                              capture_output=True, text=True, env=clean_env(self.home), timeout=300)
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout[-3000:])
        self.assertTrue((self.home / ".config/herdr/config.toml").is_file(), "herdr was not synced")
        self.assertTrue((self.home / ".local/state/loomatic/herdr.installed").is_file())
        self.assertTrue((self.home / ".local/state/loomatic/rex.installed").is_file())
        record = json.loads((self.home / INSTALL_RECORD).read_text())
        self.assertTrue({"herdr", "rex"} <= set(record["components"]), record["components"])


if __name__ == "__main__":
    unittest.main()

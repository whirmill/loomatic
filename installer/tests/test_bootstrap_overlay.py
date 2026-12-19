#!/usr/bin/env python3
"""`install --overlay PATH`: the overlay manifest, its allow-list and secret refusals, backups, symlink safety,
the remembered overlay, the contracts rendered with its profile and its [selection] of optional
components and dependencies (temporary homes, fixture overlays)."""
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
from unittest.mock import patch

sys.dont_write_bytecode = True

from bootstrap import BootstrapApp, BootstrapError, load_manifest
from bootstrap_app.overlay import OVERLAY_MANIFEST, OverlaySelection, SelectionCatalog, load_overlay
from bootstrap_manifest import validate_manifest
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
SINGLE = {"components": {"single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed",
                                                                     "type": "file"}]}}}
SECRET_TEXT = "overlay-fixture-secret-value"
PRIVATE_KEY = f"-----BEGIN OPENSSH PRIVATE KEY-----\n{SECRET_TEXT}\n-----END OPENSSH PRIVATE KEY-----\n"
PROFILE = '[language]\nuser = "French"\n'
ROUTING = '[roles.writer]\nkind = "claude"\neffort = "high"\n'
# A generic direnv helper (paths only) a one-line .envrc calls, and direnv's [global] options.
DIRENVRC = 'use_tool_config() {\n  export EXAMPLE_TOOL_CONFIG_DIR="$HOME/.config/example-tool/$1"\n}\n'
DIRENV_TOML = '[global]\nhide_env_diff = true\n'
MUX_CONFIG = 'backend = "herdr"\n'
# mise's global config: a default runtime and a setting (docs/bootstrap.md, "Runtime policy").
MISE_CONFIG = '[tools]\nnode = "24"\n\n[settings]\nexperimental = false\n'
# A manifest for the selection: defaults, opt-in components (one renamed) and a retired dependency name.
SELECTABLE = {
    "defaults": {"components": {"default": ["base"]}},
    "components": {name: {"kind": "sync", **({"renamed_from": ["old-kit"]} if name == "kit" else {})}
                   for name in ("base", "extra", "kit", "other")},
    "retired": {"dependencies": {"old-tool": ["extra"]}},
}


def quiet() -> contextlib.AbstractContextManager[object]:
    return contextlib.redirect_stdout(io.StringIO())


class OverlayTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.overlay = self.root / "overlay"
        self.overlay.mkdir()
        environment = patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""})
        environment.start()
        self.addCleanup(environment.stop)
        os.environ.pop("XDG_CONFIG_HOME", None)  # restored with the patched environment

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def write(self, relative: str, text: str) -> Path:
        path = self.overlay / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        return path

    def manifest(self, text: str) -> None:
        self.write(OVERLAY_MANIFEST, "format = 1\n" + text)

    def standard(self) -> None:
        self.manifest('[files]\n"~/.config/loomatic/profile.toml" = "profile.toml"\n'
                      '"~/.gitconfig.local" = "gitconfig.local"\n"~/.ssh/config.local" = "ssh-config.local"\n'
                      '[machines.box2.files]\n"~/.config/loomux/routing.toml" = "box2/routing.toml"\n'
                      '"~/.gitconfig.local" = "box2/gitconfig.local"\n'
                      '[machines.box3.files]\n"~/.codex/config.local.toml" = "box3/codex.toml"\n')
        self.write("profile.toml", PROFILE)
        self.write("gitconfig.local", "[user]\n  name = Example User\n")
        self.write("ssh-config.local", "Host box\n  User me\n")
        self.write("box2/routing.toml", ROUTING)
        self.write("box2/gitconfig.local", "[user]\n  name = Box Two\n")
        self.write("box3/codex.toml", 'model = "example"\n')

    def app(self, manifest: dict[str, object] | None = None, *, dry_run: bool = False,
            repo: Path = REPO) -> BootstrapApp:
        return BootstrapApp(repo_root=repo, home=self.home, manifest=manifest or SINGLE, dry_run=dry_run)

    def single_repo(self) -> Path:
        repo = self.root / "repo"
        repo.mkdir(exist_ok=True)
        (repo / "source").write_text("managed\n")
        return repo

    def install(self, app: BootstrapApp, components: list[str] | None = None) -> str:
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            app.apply_install(components=components or [], dependencies=[], skip_dependency_install=True,
                              deps_only=False)
        return output.getvalue()

    def refused(self, pattern: str, *, machine: str | None = None) -> str:
        with self.assertRaisesRegex(BootstrapError, pattern) as caught:
            load_overlay(self.overlay, self.home, machine=machine, env={})
        message = str(caught.exception)
        self.assertNotIn(SECRET_TEXT, message)
        return message

    # The manifest

    def test_common_files_and_a_machine_section_that_wins_per_target(self) -> None:
        self.standard()
        plan = load_overlay(self.overlay, self.home, env={})
        self.assertEqual([item.target_name for item in plan.files],
                         ["~/.config/loomatic/profile.toml", "~/.ssh/config.local", "~/.gitconfig.local"])
        plan = load_overlay(self.overlay, self.home, machine="box2", env={})
        chosen = {item.target_name: (item.source.relative_to(self.overlay).as_posix(), item.section)
                  for item in plan.files}
        self.assertEqual(chosen["~/.gitconfig.local"], ("box2/gitconfig.local", "machines.box2.files"))
        self.assertEqual(chosen["~/.config/loomux/routing.toml"], ("box2/routing.toml", "machines.box2.files"))
        self.assertEqual(chosen["~/.config/loomatic/profile.toml"], ("profile.toml", "files"))
        self.assertNotIn("~/.codex/config.local.toml", chosen)
        # A label matching no machine table fails closed instead of installing only the common [files].
        message = self.refused(r"machine label 'box9' matches no \[machines.<label>\] table", machine="box9")
        self.assertIn("labels: box2, box3", message)
        # Without any machine table a label has nothing to miss: the common [files] apply.
        self.manifest('[files]\n"~/.gitconfig.local" = "gitconfig.local"\n')
        self.assertEqual(load_overlay(self.overlay, self.home, machine="box9", env={}).files,
                         load_overlay(self.overlay, self.home, env={}).files)

    def test_manifest_shape_is_checked(self) -> None:
        self.write(OVERLAY_MANIFEST, '[files]\n')
        self.refused("needs format = 1")
        self.manifest('[extra]\n')
        self.refused("unknown keys extra")
        self.manifest('[machines.box2]\nother = 1\n')
        self.refused(r"\[machines.box2\] may hold only a files and a selection table")
        (self.overlay / OVERLAY_MANIFEST).unlink()
        self.refused("missing or not a regular file")

    def test_a_former_manifest_name_is_no_manifest(self) -> None:
        # The name the manifest had before the project became Loomatic is not read: no manifest, refused.
        (self.overlay / OVERLAY_MANIFEST).unlink(missing_ok=True)
        self.write("loomry-overlay.toml", 'format = 1\n[files]\n"~/.gitconfig.local" = "gitconfig.local"\n')
        self.write("gitconfig.local", "[user]\n  name = Former\n")
        self.refused("missing or not a regular file")

    # Refusals

    def test_targets_outside_the_allow_list_are_refused(self) -> None:
        self.manifest('[files]\n"~/.zshrc" = "zshrc"\n')
        self.write("zshrc", "x\n")
        self.assertIn("not a machine-local target Loomatic knows", self.refused("refuses ~/.zshrc"))

    def test_secret_targets_are_refused_before_any_source_is_read(self) -> None:
        for target in ("~/.config/zsh/secrets.zsh", "~/.ssh/id_ed25519", "~/.codex/auth.json", "~/.claude.json",
                       "~/.aws/credentials", "~/.azure/msal_token_cache.json", "~/.config/gh/hosts.yml", "~/.pi/agent/sessions/x.jsonl",
                       "~/.config/api-token.txt"):
            with self.subTest(target=target):
                # In another machine's section too: a refused target fails on every machine.
                self.manifest(f'[machines.box3.files]\n"{target}" = "secret"\n')
                self.write("secret", PRIVATE_KEY)
                with patch.object(Path, "read_bytes", side_effect=AssertionError("a source was read")):
                    self.refused("secrets never go in an overlay")

    def test_sources_must_be_plain_files_inside_the_overlay_without_secrets(self) -> None:
        outside = self.root / "outside.toml"
        outside.write_text(PROFILE)
        cases = {
            "../outside.toml": "must stay inside the overlay",
            str(outside): "must stay inside the overlay",
            "keys/id_ed25519": "secret pattern",
            "missing.toml": "missing or not a regular file",
            "linked.toml": "goes through a symlink",
            "linkdir/profile.toml": "goes through a symlink",
            "key.toml": "holds a private key",
        }
        (self.overlay / "linked.toml").symlink_to(outside)
        (self.overlay / "linkdir").symlink_to(self.root)
        self.write("key.toml", PRIVATE_KEY)
        self.write("keys/id_ed25519", PRIVATE_KEY)
        for source, reason in cases.items():
            with self.subTest(source=source):
                self.manifest(f'[files]\n"~/.config/loomatic/profile.toml" = "{source}"\n')
                self.refused(reason)

    def test_a_former_mux_target_installs_its_loomux_file_and_never_beside_it(self) -> None:
        # The loomux rename (#310): an overlay may still name ~/.config/mux/{config,routing}.toml for one release; each
        # installs the loomux file, and naming a file under both names is refused.
        for name in ("config", "routing"):
            with self.subTest(name=name):
                self.manifest(f'[files]\n"~/.config/mux/{name}.toml" = "{name}.toml"\n')
                self.write(f"{name}.toml", 'backend = "rex"\n')
                plan = load_overlay(self.overlay, self.home, env={})
                self.assertEqual([item.target for item in plan.files], [self.home / f".config/loomux/{name}.toml"])
                self.manifest(f'[files]\n"~/.config/mux/{name}.toml" = "{name}.toml"\n'
                              f'"~/.config/loomux/{name}.toml" = "{name}.toml"\n')
                self.refused(f"~/.config/mux/{name}.toml and ~/.config/loomux/{name}.toml are the same file")

    def test_content_its_reader_rejects_is_refused(self) -> None:
        self.manifest('[files]\n"~/.config/loomatic/profile.toml" = "profile.toml"\n')
        self.write("profile.toml", '[language]\nnope = "x"\n')
        self.refused("unknown key language.nope")
        self.manifest('[files]\n"~/.config/loomux/routing.toml" = "routing.toml"\n')
        self.write("routing.toml", "[roles\n")
        self.refused("not valid TOML")
        self.manifest('[files]\n"~/.config/direnv/direnv.toml" = "direnv.toml"\n')
        self.write("direnv.toml", "[global\n")
        self.refused("not valid TOML")
        self.manifest('[files]\n"~/.config/mise/config.toml" = "mise-config.toml"\n')
        self.write("mise-config.toml", "[tools\n")
        self.refused("not valid TOML")
        # This machine's backend choice: valid TOML is not enough, `backend` must name rex or herdr.
        self.manifest('[files]\n"~/.config/loomux/config.toml" = "mux-config.toml"\n')
        for text in ("backend = \n", 'backend = "tmux"\n', "other = 1\n", "backend = 1\n"):
            with self.subTest(text=text):
                self.write("mux-config.toml", text)
                self.refused("not valid TOML" if text == "backend = \n" else 'needs backend = "rex" or "herdr"')
        for backend in ("rex", "herdr"):
            self.write("mux-config.toml", f'# this machine\nbackend = "{backend}"\n')
            self.assertEqual(load_overlay(self.overlay, self.home, env={}).files[0].target,
                             self.home / ".config/loomux/config.toml")

    def test_xdg_config_home_moves_the_xdg_targets_inside_the_home_only(self) -> None:
        targets = {"~/.config/loomux/routing.toml": ("routing.toml", ROUTING, "loomux/routing.toml"),
                   "~/.config/loomux/config.toml": ("mux-config.toml", MUX_CONFIG, "loomux/config.toml"),
                   "~/.config/direnv/direnvrc": ("direnvrc", DIRENVRC, "direnv/direnvrc"),
                   "~/.config/direnv/direnv.toml": ("direnv.toml", DIRENV_TOML, "direnv/direnv.toml"),
                   "~/.config/mise/config.toml": ("mise-config.toml", MISE_CONFIG, "mise/config.toml")}
        for name, (source, text, under_xdg) in targets.items():
            with self.subTest(target=name):
                self.manifest(f'[files]\n"{name}" = "{source}"\n')
                self.write(source, text)
                self.assertEqual(load_overlay(self.overlay, self.home, env={}).files[0].target, self.home / name[2:])
                plan = load_overlay(self.overlay, self.home, env={"XDG_CONFIG_HOME": str(self.home / "xdg")})
                self.assertEqual(plan.files[0].target, self.home / "xdg" / under_xdg)
                with self.assertRaisesRegex(BootstrapError, "outside --home"):
                    load_overlay(self.overlay, self.home, env={"XDG_CONFIG_HOME": str(self.root / "elsewhere")})

    def test_direnv_files_are_installed_with_their_mode(self) -> None:
        self.manifest('[files]\n"~/.config/direnv/direnvrc" = "direnv/direnvrc"\n'
                      '"~/.config/direnv/direnv.toml" = "direnv/direnv.toml"\n')
        self.write("direnv/direnvrc", DIRENVRC)
        self.write("direnv/direnv.toml", DIRENV_TOML)
        app = self.app(repo=self.single_repo())
        with quiet():
            app.set_overlay(self.overlay, None)
        self.install(app)
        for name, text in (("direnvrc", DIRENVRC), ("direnv.toml", DIRENV_TOML)):
            installed = self.home / ".config/direnv" / name
            self.assertEqual(installed.read_text(), text)
            self.assertEqual(installed.stat().st_mode & 0o777, 0o644)

    # Install

    def test_install_backs_up_changes_keeps_identical_files_and_never_follows_links(self) -> None:
        self.standard()
        (self.home / ".config/loomatic").mkdir(parents=True)
        (self.home / ".config/loomatic/profile.toml").write_text("# old profile\n")
        (self.home / ".gitconfig.local").write_text("[user]\n  name = Box Two\n")
        (self.home / ".gitconfig.local").chmod(0o600)
        before = (self.home / ".gitconfig.local").stat()
        victim = self.root / "victim"
        victim.write_text("not mine\n")
        (self.home / ".config/loomux").mkdir(parents=True)
        (self.home / ".config/loomux/routing.toml").symlink_to(victim)
        repo = self.single_repo()
        app = self.app(repo=repo)
        with quiet():
            app.set_overlay(self.overlay, "box2")
        output = self.install(app, ["single"])

        self.assertEqual((self.home / ".config/loomatic/profile.toml").read_text(), PROFILE)
        backups = list((self.home / ".local/state/loomatic/backups").rglob("profile.toml"))
        self.assertEqual([path.read_text() for path in backups], ["# old profile\n"])
        after = (self.home / ".gitconfig.local").stat()
        self.assertEqual((after.st_ino, after.st_mtime_ns), (before.st_ino, before.st_mtime_ns))
        self.assertIn("unchanged (machines.box2.files)", output)
        routing = self.home / ".config/loomux/routing.toml"
        self.assertFalse(routing.is_symlink())
        self.assertEqual(routing.read_text(), ROUTING)
        self.assertEqual(victim.read_text(), "not mine\n")
        self.assertTrue(any(path.is_symlink() for path in
                            (self.home / ".local/state/loomatic/backups").rglob("routing.toml")))
        ssh = self.home / ".ssh"
        self.assertEqual(ssh.stat().st_mode & 0o777, 0o700)
        self.assertEqual((ssh / "config.local").stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.home / ".managed").read_text(), "managed\n")

    def test_existing_stricter_mode_is_kept(self) -> None:
        self.manifest('[files]\n"~/.gitconfig.local" = "gitconfig.local"\n')
        self.write("gitconfig.local", "[user]\n  name = New\n")
        (self.home / ".gitconfig.local").write_text("[user]\n  name = Old\n")
        (self.home / ".gitconfig.local").chmod(0o600)
        app = self.app(repo=self.single_repo())
        with quiet():
            app.set_overlay(self.overlay, None)
        self.install(app)
        self.assertEqual((self.home / ".gitconfig.local").stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.home / ".gitconfig.local").read_text(), "[user]\n  name = New\n")

    def test_dry_run_shows_the_plan_and_writes_nothing(self) -> None:
        self.standard()
        app = self.app(repo=self.single_repo(), dry_run=True)
        with quiet():
            app.set_overlay(self.overlay, "box2")
        output = self.install(app)
        self.assertIn(f"Installing overlay file {self.home / '.config/loomux/routing.toml'}", output)
        self.assertEqual(sorted(path.name for path in self.home.iterdir()), [])

    def test_a_changed_profile_or_codex_overlay_syncs_the_installed_components_rendering_from_it(self) -> None:
        self.standard()
        app = self.app(MANIFEST)
        with quiet():
            app.set_overlay(self.overlay, "box3")
        self.assertEqual(app.overlay_dependents([]), [])  # no harness installed here
        for relative in (".claude/CLAUDE.md", ".pi/agent/AGENTS.md", ".codex/config.toml"):
            (self.home / relative).parent.mkdir(parents=True, exist_ok=True)
            (self.home / relative).write_text("x\n")
        self.assertEqual(app.overlay_dependents(["pi"]), ["claude", "codex"])
        (self.home / ".config/loomatic").mkdir(parents=True)
        (self.home / ".config/loomatic/profile.toml").write_text(PROFILE)
        (self.home / ".codex/config.local.toml").write_text('model = "example"\n')
        self.assertEqual(app.overlay_dependents([]), [])  # nothing it renders from changes

    # The command line, the install record and the contracts

    def run_bootstrap(self, *args: str) -> subprocess.CompletedProcess[str]:
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("XDG_", "LOOMATIC_")) and key != "CODEX_HOME"}
        env.update(HOME=str(self.home), CLAUDE_CONFIG_DIR="")
        return subprocess.run([sys.executable, str(REPO / "installer/sync.py"), "install", "--yes",
                               "--skip-dependency-install", "--home", str(self.home), *args],
                              capture_output=True, text=True, env=env, timeout=300)

    def record(self) -> dict[str, object]:
        return json.loads((self.home / ".local/state/loomatic/installed.json").read_text())

    def contracts_agree(self) -> None:
        checked = subprocess.run([sys.executable, str(REPO / "installer/sync.py"), "render-contracts", "--installed",
                                  "--home", str(self.home)], capture_output=True, text=True)
        self.assertEqual(checked.returncode, 0, checked.stderr)

    def test_cli_refuses_an_unmatched_machine_label_before_any_write(self) -> None:
        self.standard()
        refused = self.run_bootstrap("--components", "claude", "--overlay", str(self.overlay),
                                     "--overlay-machine", "box9")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("machine label 'box9' matches no", refused.stdout + refused.stderr)
        self.assertFalse((self.home / ".gitconfig.local").exists())
        self.assertFalse((self.home / ".local/state/loomatic/installed.json").exists())

    def test_cli_installs_the_global_mise_config_from_the_overlay(self) -> None:
        # The runtime policy (#255): mise's global config (default runtime versions, settings) comes from the private
        # overlay, never from this repository; an install writes it with its mode.
        self.manifest('[files]\n"~/.config/mise/config.toml" = "mise/config.toml"\n')
        self.write("mise/config.toml", MISE_CONFIG)
        installed = self.run_bootstrap("--components", "git", "--overlay", str(self.overlay))
        self.assertEqual(installed.returncode, 0, installed.stderr + installed.stdout[-2000:])
        target = self.home / ".config/mise/config.toml"
        self.assertEqual(target.read_text(), MISE_CONFIG)
        self.assertEqual(target.stat().st_mode & 0o777, 0o644)

    def test_cli_installs_remembers_reapplies_and_forgets_the_overlay(self) -> None:
        self.standard()
        first = self.run_bootstrap("--components", "claude", "--overlay", str(self.overlay),
                                   "--overlay-machine", "box2")
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout[-2000:])
        self.assertEqual(self.record()["overlay"], {"path": str(self.overlay), "machine": "box2"})
        self.assertIn("French", (self.home / ".claude/CLAUDE.md").read_text())
        self.assertEqual((self.home / ".config/loomux/routing.toml").read_text(), ROUTING)
        self.contracts_agree()

        # A later configuration-only sync of the recorded selection (which selects claude itself) reapplies it: a
        # new profile re-renders the installed contract although no component changed.
        self.write("profile.toml", '[language]\nuser = "German"\n')
        again = self.run_bootstrap()
        self.assertEqual(again.returncode, 0, again.stderr + again.stdout[-2000:])
        self.assertIn("reapplying the remembered", again.stdout)
        self.assertIn("German", (self.home / ".claude/CLAUDE.md").read_text())
        self.contracts_agree()

        forget = self.run_bootstrap("--components", "claude", "--overlay", "none")
        self.assertEqual(forget.returncode, 0, forget.stderr)
        self.assertNotIn("overlay", self.record())
        self.assertIn("German", (self.home / ".claude/CLAUDE.md").read_text())  # its files stay

    def test_cli_refusals_print_no_secret(self) -> None:
        self.manifest('[files]\n"~/.ssh/config.local" = "ssh-config.local"\n')
        self.write("ssh-config.local", PRIVATE_KEY)
        refused = self.run_bootstrap("--components", "claude", "--overlay", str(self.overlay))
        self.assertEqual(refused.returncode, 1)
        self.assertIn("holds a private key", refused.stderr)
        self.assertNotIn(SECRET_TEXT, refused.stdout + refused.stderr)
        self.assertFalse((self.home / ".ssh").exists())
        self.assertFalse((self.home / ".claude").exists())

        inside = self.run_bootstrap("--components", "claude", "--overlay", str(REPO / "config"))
        self.assertEqual(inside.returncode, 1)
        self.assertIn("inside this repository", inside.stderr)
        machine_only = self.run_bootstrap("--components", "claude", "--overlay-machine", "box2")
        self.assertIn("--overlay-machine needs --overlay", machine_only.stderr)

    # The selection: [selection] and [machines.<label>.selection], optional components and dependencies an overlay
    # adds to the platform defaults

    def selection(self, text: str = "") -> None:
        self.manifest('[selection]\ncomponents = ["extra", "old-kit"]\n'
                      '[machines.box2.selection]\ncomponents = ["other", "extra"]\n'
                      '[machines.box3.files]\n"~/.gitconfig.local" = "gitconfig.local"\n' + text)
        self.write("gitconfig.local", "[user]\n  name = Example User\n")

    def load(self, machine: str | None = None) -> OverlaySelection:
        return load_overlay(self.overlay, self.home, machine=machine, env={},
                            catalog=SelectionCatalog.of(SELECTABLE)).selection

    def test_the_common_selection_and_a_machine_one_add_up_with_former_names_resolved(self) -> None:
        self.selection()
        common = self.load()
        self.assertEqual(common.components, ("extra", "kit"))  # old-kit is kit's former name (renamed_from)
        self.assertEqual(common.sections, ("selection",))
        box2 = self.load("box2")
        self.assertEqual(box2.components, ("extra", "kit", "other"))
        self.assertEqual(box2.sections, ("selection", "machines.box2.selection"))
        self.assertEqual(self.load("box3").components, ("extra", "kit"))  # a files-only label: the common one
        # Without a catalog only the shape is checked and the names are kept as written.
        self.assertEqual(load_overlay(self.overlay, self.home, env={}).selection.components, ("extra", "old-kit"))
        self.manifest('[files]\n')
        self.assertFalse(self.load())

    def test_unknown_names_fail_closed_on_every_machine_with_the_valid_ones(self) -> None:
        for text, section in (('[selection]\ncomponents = ["extra", "nope"]\n', "selection"),
                              ('[machines.box9.selection]\ndependencies = ["missing-tool"]\n',
                               "machines.box9.selection")):
            with self.subTest(section=section):
                self.manifest(text)
                with self.assertRaises(BootstrapError) as caught:
                    self.load("box2" if section == "selection" else None)
                message = str(caught.exception)
                self.assertIn(f"[{section}]", message)
                self.assertIn("unknown 'nope'" if section == "selection" else "unknown 'missing-tool'", message)
                self.assertIn("valid: base, extra, kit, old-kit, other" if section == "selection"
                              else "valid: old-tool", message)  # dependencies: the retired names only (#239)
        # A default name is accepted (it is installed anyway); selectors are not names.
        for token in ("all", "default", "none"):
            self.manifest(f'[selection]\ncomponents = ["{token}"]\n')
            with self.assertRaisesRegex(BootstrapError, f"unknown '{token}'"):
                self.load()

    def test_retired_dependency_names_select_the_components_carrying_them_with_a_deprecation_line(self) -> None:
        # [retired.dependencies]: a former dependency name -> the components carrying it now (empty: a manual step).
        manifest = {**SELECTABLE, "retired": {"dependencies": {"old-tool": ["extra"], "old-pair": ["kit", "other"],
                                                               "manual-tool": []}}}
        self.manifest('[selection]\ndependencies = ["old-tool", "manual-tool"]\n'
                      '[machines.box2.selection]\ndependencies = ["old-pair"]\n')
        catalog = SelectionCatalog.of(manifest)
        try:
            common = load_overlay(self.overlay, self.home, env={}, catalog=catalog).selection
        except BootstrapError as error:
            self.fail(f"a retired dependency name was refused: {error}")
        # Its carriers are kept apart from the components the overlay lists (a command-line list leaves them out).
        self.assertEqual((common.components, common.retired_components), ((), ("extra",)))
        self.assertEqual(len(common.deprecations), 2, common.deprecations)
        self.assertIn("overlay: [selection] dependencies: 'old-tool' is no longer a dependency: the package lists "
                      "install it with the component extra", common.deprecations[0])
        self.assertIn("name extra in [selection] components and drop 'old-tool'", common.deprecations[0])
        self.assertIn("'manual-tool' is no longer a dependency: it is a documented manual step now",
                      common.deprecations[1])
        box2 = load_overlay(self.overlay, self.home, machine="box2", env={}, catalog=catalog).selection
        self.assertEqual(box2.retired_components, ("extra", "kit", "other"))
        self.assertIn("[machines.box2.selection] dependencies: 'old-pair'", box2.deprecations[-1])
        # Logged once each, on stderr, when an install adds the overlay's selection.
        errors = io.StringIO()
        with quiet(), contextlib.redirect_stderr(errors):
            app = self.app(manifest, dry_run=True)
            app.set_overlay(self.overlay, None)
            self.assertEqual(errors.getvalue(), "")
            app.add_overlay_selection(["base"], components_given=False, dependencies_given=False)
        self.assertEqual([line.split(": ", 2)[:2] for line in errors.getvalue().splitlines()],
                         [["[bootstrap] Deprecated", "overlay"]] * 2)
        # A retired name listed twice is one retired name: one line, its carriers once.
        self.manifest('[selection]\ndependencies = ["old-pair", "old-pair"]\n')
        twice = load_overlay(self.overlay, self.home, env={}, catalog=catalog).selection
        self.assertEqual((len(twice.deprecations), twice.retired_components), (1, ("kit", "other")))
        # A retired name only for dependencies, and any other unknown name still fails closed.
        for text, pattern in (('[selection]\ncomponents = ["old-tool"]\n', "components: unknown 'old-tool'"),
                              ('[selection]\ndependencies = ["old-tool", "nope"]\n', "dependencies: unknown 'nope'")):
            with self.subTest(text=text):
                self.manifest(text)
                with self.assertRaisesRegex(BootstrapError, pattern):
                    load_overlay(self.overlay, self.home, env={}, catalog=catalog)

    def test_dependencies_on_the_command_line_accept_only_retired_names(self) -> None:
        # --dependencies names only retired dependency names now (#239): each selects its carriers with one
        # deprecation line; a name given twice is one retired name (one line); none selects nothing, the carriers
        # neither (no line); any other name, the former selectors all and default included, fails closed with the
        # error an unknown dependency always raised (BootstrapError, before anything is written).
        manifest = {**SELECTABLE, "retired": {"dependencies": {"old-tool": ["extra"], "old-pair": ["kit", "other"]}}}
        for raw, carriers, lines in (("old-tool", ["extra"], 1), ("old-tool,old-tool", ["extra"], 1),
                                     ("old-tool old-pair", ["extra", "kit", "other"], 2), ("old-tool,none", [], 0),
                                     ("none", [], 0), ("", [], 0), (None, [], 0)):
            with self.subTest(raw=raw):
                app = self.app(manifest, dry_run=True)
                with contextlib.redirect_stderr(io.StringIO()) as errors:
                    app.resolve_dependencies(raw)
                self.assertEqual(app.retired_dependency_components, carriers)
                self.assertEqual(len(errors.getvalue().splitlines()), lines, errors.getvalue())
                if lines:
                    self.assertIn("--dependencies: 'old-tool' is no longer a dependency", errors.getvalue())
        for raw in ("tool", "old-tool,tool", "all", "default"):
            with self.subTest(raw=raw), contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaisesRegex(BootstrapError, f"^Unknown selection item: {raw.split(',')[-1]}$"):
                    self.app(manifest, dry_run=True).resolve_dependencies(raw)
        # A name Loomatic removed says so, as before.
        with self.assertRaisesRegex(BootstrapError, "'tmux' was removed from Loomatic"):
            self.app(manifest, dry_run=True).resolve_dependencies("tmux")

    def test_a_component_adopts_the_former_dependencies_mapped_to_it(self) -> None:
        # A home whose record lists every former dependency a component adopts has the component.
        components = {**SELECTABLE["components"], "extra": {"kind": "dependencies", "adopts_dependencies": ["old-tool"]}}
        manifest = {**SELECTABLE, "components": components, "retired": {"dependencies": {"old-tool": ["extra"]}}}
        self.assertEqual([issue for issue in validate_manifest(manifest) if "adopts_dependencies" in issue], [])
        unmapped = {**manifest, "retired": {"dependencies": {"old-tool": ["kit"]}}}
        self.assertTrue([issue for issue in validate_manifest(unmapped) if "extra.adopts_dependencies" in issue])
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "components": ["base"], "dependencies": ["git", "old-tool"]}))
        self.assertEqual(self.app(manifest, dry_run=True).installed_opt_in_components(), ["extra"])

    def test_the_selection_shape_is_checked(self) -> None:
        for text, pattern in (
                ('[selection]\ncomponents = ["extra"]\nfiles = ["x"]\n', r"\[selection\]: unknown keys files"),
                ('[selection]\ncomponents = "extra"\n', r"components must be a list of component names"),
                ('[selection]\ndependencies = [1]\n', r"dependencies must be a list of retired dependency names"),
                ('[selection]\ncomponents = [""]\n', r"components must be a list"),
                ('selection = ["extra"]\n', r"\[selection\] must be a table"),
                ('[machines.box2.selection]\npath = "~/.ssh"\n', r"\[machines.box2.selection\]: unknown keys path"),
                ('[machines.box2]\nselection = 1\n', r"\[machines.box2.selection\] must be a table")):
            with self.subTest(text=text):
                self.manifest(text)
                with self.assertRaisesRegex(BootstrapError, pattern):
                    self.load()

    def test_an_unmatched_label_is_refused_when_the_machine_tables_hold_only_selections(self) -> None:
        self.manifest('[selection]\ncomponents = ["extra"]\n[machines.box2.selection]\ncomponents = ["other"]\n')
        with self.assertRaisesRegex(BootstrapError, r"machine label 'box9' matches no \[machines.<label>\] table "
                                                    r"\(labels: box2\).*\[machines.box9.selection\]"):
            self.load("box9")
        self.manifest('[selection]\ncomponents = ["extra"]\n')  # no machine table: the common selection applies
        self.assertEqual(self.load("box9").components, ("extra",))

    def test_the_selection_adds_to_the_defaults_unless_the_command_line_gives_the_list(self) -> None:
        self.selection()
        app = self.app(SELECTABLE, dry_run=True)
        with quiet():
            app.set_overlay(self.overlay, "box2")
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            components = app.add_overlay_selection(app.resolve_components(None), components_given=False,
                                                   dependencies_given=False)
        self.assertEqual(components, ["base", "extra", "kit", "other"])  # the defaults stay, first
        self.assertIn("[selection] and [machines.box2.selection]: components extra, kit, other added", output.getvalue())
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            given = app.add_overlay_selection(["base"], components_given=True, dependencies_given=True)
        self.assertEqual(given, ["base"])
        self.assertIn("components not added, --components", output.getvalue())
        app.overlay = None
        self.assertEqual(app.add_overlay_selection(["base"], components_given=False, dependencies_given=False),
                         ["base"])

    def test_a_command_line_list_leaves_out_the_components_of_the_overlays_retired_dependency_names(self) -> None:
        # The carriers of a retired name come from the overlay's dependencies list: like the rest of the overlay's
        # selection, --components or --dependencies (the command line) wins, and the deprecation line says so.
        manifest = {**SELECTABLE, "retired": {"dependencies": {"old-tool": ["extra"], "pair": ["other"],
                                                               "manual-tool": []}}}
        self.manifest('[selection]\ndependencies = ["old-tool", "pair", "manual-tool"]\n')
        for components_given, dependencies_given, flag in ((False, True, "--dependencies (or LOOMATIC_DEPENDENCIES)"),
                                                           (True, False, "--components (or LOOMATIC_PACKAGES)"),
                                                           (True, True, "--components (or LOOMATIC_PACKAGES)"),
                                                           (False, False, None)):
            with self.subTest(components_given=components_given, dependencies_given=dependencies_given):
                app = self.app(manifest, dry_run=True)
                output, errors = io.StringIO(), io.StringIO()
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors):
                    app.set_overlay(self.overlay, None)
                    components = app.add_overlay_selection(
                        ["base"], components_given=components_given, dependencies_given=dependencies_given)
                lines = errors.getvalue().splitlines()
                self.assertEqual(len(lines), 3, lines)
                self.assertIn("'manual-tool' is no longer a dependency: it is a documented manual step", lines[2])
                if flag is None:
                    self.assertEqual(components, ["base", "extra", "other"])
                    self.assertIn("components extra, other added to the defaults", output.getvalue())
                    self.assertIn("'old-tool' is no longer a dependency: the package lists install it with the "
                                  "component extra", lines[0])
                    self.assertIn("selected instead", lines[0])
                    self.assertIn("selected instead", lines[1])
                    continue
                self.assertEqual(components, ["base"])
                self.assertIn(f"components extra, other for its retired dependency names not added, {flag} chooses",
                              output.getvalue())
                for line in lines[:2]:
                    self.assertNotIn("selected instead", line)
                    self.assertIn(f"; {flag} chooses this run's ", line)
                    self.assertIn("so this run adds none of them for it", line)
                self.assertIn("name extra in [selection] components and drop 'old-tool'", lines[0])
                self.assertIn("name other in [selection] components and drop 'pair'", lines[1])

    def test_a_section_of_manual_step_retired_names_only_is_not_named_as_contributing(self) -> None:
        # [machines.box2.selection] names only a retired name that is now a manual step (no carrier): it selects
        # nothing, so the log names [selection] alone; its deprecation line still says what became of the name.
        manifest = {**SELECTABLE, "retired": {"dependencies": {"manual-tool": []}}}
        self.manifest('[selection]\ncomponents = ["extra"]\n[machines.box2.selection]\ndependencies = ["manual-tool"]\n')
        app = self.app(manifest, dry_run=True)
        output, errors = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors):
            app.set_overlay(self.overlay, "box2")
            components = app.add_overlay_selection(["base"], components_given=False, dependencies_given=False)
        self.assertEqual(components, ["base", "extra"])
        self.assertIn("Overlay selection [selection]: components extra added to the defaults", output.getvalue())
        self.assertNotIn("[machines.box2.selection]:", output.getvalue())
        self.assertIn("'manual-tool' is no longer a dependency: it is a documented manual step", errors.getvalue())

    def test_an_overlays_components_and_retired_dependency_names_add_up_unless_the_command_line_chooses(self) -> None:
        # One [selection] with components and a retired dependency name: both add to the defaults (the listed
        # components first); --components leaves out both (each with its own line), --dependencies only the carrier.
        manifest = {**SELECTABLE, "retired": {"dependencies": {"old-tool": ["extra"]}}}
        self.manifest('[selection]\ncomponents = ["kit"]\ndependencies = ["old-tool"]\n')
        for components_given, dependencies_given, expected in ((False, False, ["base", "kit", "extra"]),
                                                               (True, False, ["base"]),
                                                               (False, True, ["base", "kit"])):
            with self.subTest(components_given=components_given, dependencies_given=dependencies_given):
                app = self.app(manifest, dry_run=True)
                output, errors = io.StringIO(), io.StringIO()
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors):
                    app.set_overlay(self.overlay, None)
                    components = app.add_overlay_selection(
                        ["base"], components_given=components_given, dependencies_given=dependencies_given)
                self.assertEqual(components, expected)
                self.assertEqual(len(errors.getvalue().splitlines()), 1, errors.getvalue())
                log = output.getvalue()
                if not components_given and not dependencies_given:
                    self.assertIn("Overlay selection [selection]: components kit, extra added to the defaults", log)
                    self.assertIn("selected instead", errors.getvalue())
                elif components_given:
                    self.assertIn("Overlay selection [selection]: components not added, --components", log)
                    self.assertIn("Overlay selection [selection]: components extra for its retired dependency names "
                                  "not added, --components (or LOOMATIC_PACKAGES) chooses the components", log)
                    self.assertNotIn("added to the defaults", log)
                else:
                    self.assertIn("Overlay selection [selection]: components extra for its retired dependency names "
                                  "not added, --dependencies (or LOOMATIC_DEPENDENCIES) chooses the dependencies", log)
                    self.assertIn("Overlay selection [selection]: components kit added to the defaults", log)

    # The command line, with the real manifest

    def real_selection(self) -> None:
        # antigen: the manifest's last dependency until it became a manual step (#171, 8f), a retired name now: no
        # dependency is left, so the overlay's dependencies add none (the fixture cases above cover a current one).
        self.manifest('[selection]\ncomponents = ["posting"]\ndependencies = ["antigen"]\n'
                      '[machines.box2.selection]\ncomponents = ["lazydocker"]\n')

    def test_cli_dry_run_plans_defaults_and_selection_and_writes_nothing(self) -> None:
        self.real_selection()
        planned = self.run_bootstrap("--dry-run", "--overlay", str(self.overlay), "--overlay-machine", "box2")
        self.assertEqual(planned.returncode, 0, planned.stderr + planned.stdout[-2000:])
        self.assertIn("Overlay selection [selection] and [machines.box2.selection]: components posting, lazydocker "
                      "added to the defaults", planned.stdout)
        self.assertNotIn("dependencies antigen added", planned.stdout)
        self.assertIn("'antigen' is no longer a dependency: it is a documented manual step now", planned.stderr)
        self.assertIn(f"{self.home}/.config/posting/config.yaml", planned.stdout)  # its sync is planned
        self.assertIn("lazydocker syncs no files", planned.stdout)
        self.assertEqual(list(self.home.iterdir()), [])

        explicit = self.run_bootstrap("--dry-run", "--components", "claude", "--dependencies", "antigen",
                                      "--overlay", str(self.overlay), "--overlay-machine", "box2")
        self.assertEqual(explicit.returncode, 0, explicit.stderr)
        self.assertIn("components not added, --components", explicit.stdout)
        # The overlay's dependencies are only a retired name, which selects nothing: no dependency is left out.
        self.assertNotIn("dependencies not added", explicit.stdout)
        for where in ("--dependencies", "overlay: [selection] dependencies"):
            self.assertIn(f"Deprecated: {where}: 'antigen' is no longer a dependency: it is a documented manual step "
                          "now", explicit.stderr)
        self.assertNotIn(".config/posting", explicit.stdout)
        self.assertNotIn("lazydocker", explicit.stdout)
        self.assertEqual(list(self.home.iterdir()), [])

    def test_cli_an_overlay_naming_the_former_aks_dependencies_still_loads_and_syncs(self) -> None:
        # The AKS toolchain left the manifest's dependencies for the package lists (#171): an overlay that still
        # names them (or the former kubernetes-azure alias) selects the kubernetes-azure component instead, one
        # deprecation line per name; az-log-analytics, now a manual step, selects nothing.
        self.manifest('[selection]\ndependencies = ["kubernetes-azure", "kubectl", "az-log-analytics"]\n'
                      '[machines.box2.selection]\ndependencies = ["helm"]\n')
        # The configuration-only sync (the post-merge's) of the defaults with the overlay's selection.
        synced = self.run_bootstrap("--overlay", str(self.overlay), "--overlay-machine", "box2")
        self.assertEqual(synced.returncode, 0, synced.stderr + synced.stdout[-2000:])
        deprecated = [line for line in synced.stderr.splitlines() if line.startswith("[bootstrap] Deprecated: ")]
        self.assertEqual([line.split("'")[1] for line in deprecated],
                         ["kubernetes-azure", "kubectl", "az-log-analytics", "helm"], synced.stderr)
        self.assertIn("documented manual step", deprecated[2])
        self.assertIn("Overlay selection [selection] and [machines.box2.selection]: components kubernetes-azure "
                      "added to the defaults", synced.stdout)
        # Not on this home yet: the configuration-only sync neither marks nor records it (an explicit install does).
        self.assertNotIn("kubernetes-azure", self.record()["components"])
        self.assertEqual(self.record()["overlay"], {"path": str(self.overlay), "machine": "box2"})
        self.assertTrue((self.home / ".gitconfig").is_file())

    def test_cli_retired_dependency_names_select_their_component(self) -> None:
        planned = self.run_bootstrap("--dry-run", "--components", "git", "--dependencies", "kubectl,git")
        self.assertEqual(planned.returncode, 0, planned.stderr + planned.stdout[-2000:])
        self.assertIn("[bootstrap] Deprecated: --dependencies: 'kubectl' is no longer a dependency: the package lists "
                      "install it with the component kubernetes-azure", planned.stderr)
        self.assertIn("name kubernetes-azure in --components and drop 'kubectl'", planned.stderr)
        self.assertIn("Retired dependency names: also installing kubernetes-azure", planned.stdout)
        self.assertIn("kubernetes-azure syncs no files", planned.stdout)
        refused = self.run_bootstrap("--dry-run", "--components", "git", "--dependencies", "kubectl,no-such-tool")
        self.assertEqual(refused.returncode, 1, refused.stdout[-2000:])
        self.assertIn("Unknown selection item: no-such-tool", refused.stderr)
        self.assertEqual(list(self.home.iterdir()), [])

    def test_cli_an_overlay_naming_the_former_language_server_dependencies_still_loads_and_syncs(self) -> None:
        # The language servers left the manifest's dependencies for the package lists (#171): an overlay that still
        # names them (or the former lsp and lsp-extra aliases) selects the nvim or lsp-extra component instead, one
        # deprecation line per name; lsp-rust, now a manual step, selects nothing.
        self.manifest('[selection]\ndependencies = ["lsp", "lsp-go", "lsp-rust"]\n'
                      '[machines.box2.selection]\ndependencies = ["lsp-extra", "stylua"]\n')
        synced = self.run_bootstrap("--overlay", str(self.overlay), "--overlay-machine", "box2")
        self.assertEqual(synced.returncode, 0, synced.stderr + synced.stdout[-2000:])
        deprecated = [line for line in synced.stderr.splitlines() if line.startswith("[bootstrap] Deprecated: ")]
        self.assertEqual([line.split("'")[1] for line in deprecated], ["lsp", "lsp-go", "lsp-rust", "lsp-extra", "stylua"],
                         synced.stderr)
        self.assertIn("documented manual step", deprecated[2])
        self.assertIn("Overlay selection [selection] and [machines.box2.selection]: components nvim, lsp-extra "
                      "added to the defaults", synced.stdout)
        self.assertTrue((self.home / ".config/nvim/init.lua").is_file())  # nvim's configuration syncs
        # lsp-extra is not on this home yet: the configuration-only sync neither marks nor records it.
        self.assertIn("nvim", self.record()["components"])
        self.assertNotIn("lsp-extra", self.record()["components"])
        # --dependencies naming them selects the components too.
        planned = self.run_bootstrap("--dry-run", "--components", "git", "--dependencies", "lsp-terraform,git",
                                     "--overlay", "none")
        self.assertEqual(planned.returncode, 0, planned.stderr + planned.stdout[-2000:])
        self.assertIn("'lsp-terraform' is no longer a dependency: the package lists install it with the component "
                      "lsp-extra", planned.stderr)
        self.assertIn("Retired dependency names: also installing lsp-extra", planned.stdout)

    def test_cli_refuses_an_unknown_selection_name_before_any_write(self) -> None:
        self.manifest('[selection]\ncomponents = ["posting", "no-such-tool"]\n')
        refused = self.run_bootstrap("--overlay", str(self.overlay))
        self.assertEqual(refused.returncode, 1)
        self.assertIn("[selection] components: unknown 'no-such-tool' (valid: ", refused.stderr)
        self.assertIn("posting", refused.stderr.split("valid:", 1)[1])
        self.assertEqual(list(self.home.iterdir()), [])

    def test_cli_refuses_a_removed_selection_name_naming_the_removal(self) -> None:
        # yazi left Loomatic: an overlay (or command line) still naming it fails closed, before any write, saying it
        # was removed and what to do instead of listing every valid name.
        self.manifest('[selection]\ncomponents = ["posting"]\n[machines.box2.selection]\ncomponents = ["yazi"]\n'
                      'dependencies = ["yazi"]\n')
        refused = self.run_bootstrap("--overlay", str(self.overlay))
        self.assertEqual(refused.returncode, 1)
        self.assertIn("[machines.box2.selection] components: 'yazi' was removed from Loomatic "
                      '(docs/cleanup.md, "Retired: yazi"); drop it from the overlay selection', refused.stderr)
        self.assertNotIn("valid:", refused.stderr)
        self.assertEqual(list(self.home.iterdir()), [])
        self.manifest("")
        refused = self.run_bootstrap("--components", "nvim,yazi")
        self.assertEqual(refused.returncode, 1)
        self.assertIn("'yazi' was removed from Loomatic (docs/cleanup.md, \"Retired: yazi\"); drop it from the "
                      "components selection", refused.stderr)
        self.assertEqual(list(self.home.iterdir()), [])

    def test_cli_configuration_only_sync_applies_the_remembered_selection_without_its_dependencies(self) -> None:
        # The configuration-only sync (--skip-dependency-install) of the recorded selection (8.1, #171): the
        # remembered overlay's selection is added, its dependencies are not installed, and a dependencies-kind
        # component the home does not have yet installs nothing. The record is one an earlier Loomatic wrote (with
        # the retired commit): its fields are read as before.
        self.real_selection()
        head = subprocess.run(["git", "-C", str(REPO), "rev-parse", "HEAD"], capture_output=True, text=True,
                              check=True).stdout.strip()
        record = self.home / ".local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True)
        record.write_text(json.dumps({"format": 1, "commit": head, "components": ["posting"], "dependencies": [],
                                      "overlay": {"path": str(self.overlay), "machine": "box2"}}))
        for args in (("--skip-dependency-install",),):
            with self.subTest(args=args):
                synced = self.run_bootstrap("--dry-run", *args)
                self.assertEqual(synced.returncode, 0, synced.stderr + synced.stdout[-2000:])
                self.assertNotIn("Overlay selection not installed yet", synced.stdout)
                self.assertIn("components lazydocker added to the defaults", synced.stdout)
                self.assertNotIn("dependencies antigen added", synced.stdout)
                self.assertIn("'antigen' is no longer a dependency: it is a documented manual step now", synced.stderr)
                self.assertIn("Installed opt-in components: also syncing posting", synced.stdout)
                self.assertIn("lazydocker syncs no files; its packages are skipped on a configuration-only run", synced.stdout)
                self.assertNotIn("Would install", synced.stdout)


if __name__ == "__main__":
    unittest.main()

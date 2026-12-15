#!/usr/bin/env python3
"""The discord component installs its CLI as `discord-bot` (#174, stage 7b): the Linux Discord client installs a
`discord` executable of its own, so the bot CLI no longer takes that name.

Covers: the manifest installs `~/.local/bin/discord-bot` and nothing at `~/.local/bin/discord`; the installed command
runs and names itself `discord-bot`; `installer/legacy/retired-paths.json` fingerprints the former `~/.local/bin/discord`, so
an exact former copy moves into the backup and an edited one stays and is reported.
"""
from __future__ import annotations

import contextlib
import hashlib
import io
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

import retired_paths
from bootstrap import BootstrapApp, load_manifest
from history_fixtures import former_blob

REPO = Path(__file__).resolve().parents[2]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
# The one revision of the launcher installed as ~/.local/bin/discord: the initial commit's, unchanged until the
# rename (its path then: discord/bin/discord).
FORMER_COMMIT = "e77be2f"
FORMER_PATH = "discord/bin/discord"
FORMER_DISCORD_DIGEST = "997a4cc643e73ebc4102e355f41ccdc7cca653f67a0736e18730714cfcc6da7a"


def install_discord(home: Path) -> tuple[BootstrapApp, str]:
    app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
    output = io.StringIO()
    with patch.object(app.runner, "run"), contextlib.redirect_stdout(output):
        app.apply_install(components=["discord"], dependencies=[], skip_dependency_install=True, deps_only=False)
    return app, output.getvalue()


def test_the_installed_command_is_discord_bot() -> None:
    component = MANIFEST["components"]["discord"]
    targets = [root["target"] for root in component["sync_roots"]]
    assert "~/.local/bin/discord-bot" in targets, targets
    assert "~/.local/bin/discord" not in targets + component["targets"] + component["backup_targets"]
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_discord(home)
        command = home / ".local/bin/discord-bot"
        assert command.is_file() and command.stat().st_mode & 0o111, f"{command} is not an installed executable"
        assert not (home / ".local/bin/discord").exists(), "the discord component installed ~/.local/bin/discord"
        version = subprocess.run([sys.executable, str(command), "--version"], capture_output=True, text=True,
                                 timeout=30, check=False)
        assert version.returncode == 0, version.stderr
        assert version.stdout.startswith("discord-bot "), version.stdout


def test_retired_paths_fingerprint_the_former_discord_command() -> None:
    entry = retired_paths.load(REPO).get("discord", {}).get("~/.local/bin/discord")
    assert entry is not None, "~/.local/bin/discord missing from installer/legacy/retired-paths.json under discord"
    assert FORMER_DISCORD_DIGEST in retired_paths.accepted(entry)


def test_an_exact_former_discord_is_retired_and_an_edited_one_kept() -> None:
    former = former_blob(REPO, FORMER_COMMIT, FORMER_PATH)
    assert hashlib.sha256(former).hexdigest() == FORMER_DISCORD_DIGEST
    relative = ".local/bin/discord"
    for data, retired in ((former, True), (former + b"# local edit\n", False)):
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            target = home / relative
            target.parent.mkdir(parents=True)
            target.write_bytes(data)
            app, output = install_discord(home)
            if retired:
                assert not target.exists(), f"{target} was not retired"
                assert (app.backup_dir / relative).read_bytes() == former
                assert f"Retiring fingerprint-matched path {target}" in output
            else:
                assert target.read_bytes() == data, f"edited {target} was not preserved"
                assert f"Preserving modified retired path {target}" in output
            assert (home / ".local/bin/discord-bot").is_file()

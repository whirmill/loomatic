#!/usr/bin/env python3
"""The discord component installs its CLI as `discord-bot` (#174, stage 7b): the Linux Discord client installs a
`discord` executable of its own, so the bot CLI no longer takes that name.

Covers: the manifest installs `~/.local/bin/discord-bot` and nothing at `~/.local/bin/discord`; the installed command
runs from its installed layout (a fixture CLI, installer/tests/fixture_tree.py; the real CLI's name:
tools/discord/tests/test_discord_cli.py). (A former `~/.local/bin/discord` is removed by hand: docs/cleanup.md.)
"""
from __future__ import annotations

import contextlib
import io
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from fixture_tree import fixture_repo

REPO = fixture_repo()
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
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

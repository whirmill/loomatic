#!/usr/bin/env python3
"""The discord component installs its CLI as `discord-bot` (#174, stage 7b: the Linux Discord client installs a
`discord` executable of its own), a Go command built with the pinned Go since the switchover (#305).

Covers: the manifest's one sync root builds tools/discord/cmd/discord-bot into `~/.local/bin/discord-bot` (nothing at
`~/.local/bin/discord`, no `~/.local/lib/discord` any more); on a home with the former Python install, the explicit
install and the configuration-only sync each build it from Go in place of the Python launcher (moved to the run's
backup) and leave the former `~/.local/lib/discord` as it is (removed by hand: docs/cleanup.md). The installs run on
test_go_sync_root.py's machine (a fixture repository, a fake mise and go, or the machine's real Go where there is one).
The real CLI's name: tools/discord/cmd/discord-bot/main_test.go.
"""
from __future__ import annotations

import json
import shutil
import stat
import subprocess
import tempfile
from collections.abc import Iterator
from pathlib import Path

import pytest

from bootstrap import load_manifest
from fixture_tree import fixture_repo
from test_go_sync_root import GO_PIN, Machine, go_toolchain

MANIFEST = load_manifest(fixture_repo() / "installer/manifest.toml")
PACKAGE = "tools/discord/cmd/discord-bot"
# The former install (before #305): a Python launcher over its package in ~/.local/lib/discord.
PYTHON_LAUNCHER = "#!/usr/bin/env python3\nimport sys\nsys.path.insert(0, 'lib/discord')\n"
FORMER_LIBRARY = {"discord_cli/__init__.py": 'NAME = "discord-bot"\n', "discord_cli/cli.py": "def main(): ...\n",
                  "discord_cli/__pycache__/cli.cpython-314.pyc": "bytecode\n"}


@pytest.fixture
def machine() -> Iterator[Machine]:
    with tempfile.TemporaryDirectory(prefix="discord-bot-") as directory:
        yield Machine(Path(directory).resolve())


def former_install(home: Path) -> dict[Path, str]:
    """The former Python install in home: its launcher and its library; returns the library's files."""
    launcher = home / ".local/bin/discord-bot"
    launcher.parent.mkdir(parents=True)
    launcher.write_text(PYTHON_LAUNCHER, encoding="utf-8")
    launcher.chmod(0o755)
    library = {home / ".local/lib/discord" / relative: text for relative, text in FORMER_LIBRARY.items()}
    for path, text in library.items():
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
    return library


def test_the_manifest_builds_discord_bot_from_its_go_package() -> None:
    component = MANIFEST["components"]["discord"]
    assert component["sync_roots"] == [{"type": "go", "source": PACKAGE, "target": "~/.local/bin/discord-bot"}]
    named = component["targets"] + component["backup_targets"]
    assert "~/.local/bin/discord" not in named
    assert not [target for target in named if target.startswith("~/.local/lib/discord")], named


def test_the_installs_build_discord_bot_from_go_in_place_of_the_python_launcher(machine: Machine) -> None:
    target = machine.home / ".local/bin/discord-bot"
    library = former_install(machine.home)
    code, output = machine.install(components="discord")
    assert code == 0, output[-3000:]
    builds = machine.calls("go-args ")
    assert [line.split()[-1] for line in builds] == [f"./{PACKAGE}"], "the install built no discord-bot from Go"
    assert target.is_file() and not target.is_symlink() and stat.S_IMODE(target.stat().st_mode) == 0o755
    assert target.read_text(encoding="utf-8") == "fake binary\n", "the Python launcher is still there"
    assert not (machine.home / ".local/bin/discord").exists()
    # The former launcher moved to the run's backup; its library stays as it was, removed by hand (docs/cleanup.md).
    backups = [path for path in machine.home.rglob("discord-bot") if path != target and "backups" in path.parts]
    assert [path.read_text(encoding="utf-8") for path in backups] == [PYTHON_LAUNCHER]
    assert {path: path.read_text(encoding="utf-8") for path in library} == library
    assert (machine.home / ".local/state/loomatic/discord.installed").is_file()
    # The configuration-only sync (the post-merge one) builds it again from Go, offline, and keeps the library too.
    code, output = machine.install("--skip-dependency-install", components="discord", FAKE_BUILD="rebuilt binary")
    assert code == 0, output[-3000:]
    assert len(machine.calls("go-args ")) == 2
    assert machine.calls("go-mod ")[-1].endswith("proxy=off flags=-mod=readonly")
    assert target.read_text(encoding="utf-8") == "rebuilt binary\n"
    assert {path: path.read_text(encoding="utf-8") for path in library} == library


def test_a_real_go_builds_a_binary_where_the_python_launcher_was(machine: Machine) -> None:
    goroot = go_toolchain()
    if goroot is None:
        pytest.skip("no Go 1.21+ toolchain on this machine to stand in for the pinned one")
    machine.goroot = goroot
    former_install(machine.home)
    target = machine.home / ".local/bin/discord-bot"
    code, output = machine.install(components="discord")  # mise links the real Go as the pinned one
    assert code == 0, output[-3000:]
    assert f"Installing {target} built from ./{PACKAGE}" in output
    assert target.is_file() and target.stat().st_mode & 0o111
    assert target.read_bytes()[:2] != b"#!", f"{target} is a script, not a Go binary"
    # The fixture's command package is a stub that says so (the real one: tools/discord/cmd/discord-bot/main_test.go).
    run = subprocess.run([str(target)], capture_output=True, text=True, timeout=60, check=False)
    assert (run.returncode, run.stderr) == (1, "fixture stub: nothing runs it\n")


@pytest.mark.parametrize("missing", ["go", "modules"])
def test_the_configuration_only_sync_keeps_the_former_install_where_go_cannot_build(machine: Machine,
                                                                                    missing: str) -> None:
    # The post-merge sync on a home with the former Python install (launcher, library, marker, record) but without
    # the pinned Go, or without the modules go.sum pins in the cache: discord stops with one line naming the explicit
    # install, its former files stay as they are, and it stays recorded (the home has it).
    target = machine.home / ".local/bin/discord-bot"
    library = former_install(machine.home)
    marker = machine.home / ".local/state/loomatic/discord.installed"
    marker.parent.mkdir(parents=True)
    marker.touch()
    (marker.parent / "installed.json").write_text(json.dumps({"format": 1, "commit": "0" * 40,
                                                               "components": ["discord"], "dependencies": []}))
    extra = {}
    if missing == "modules":
        go = machine.root / f"mise/mise_data_dir/installs/go/{GO_PIN}/bin/go"
        go.parent.mkdir(parents=True)
        shutil.copyfile(machine.fake_go, go)
        go.chmod(0o755)
        extra["FAKE_MODULES_MISSING"] = "1"
    code, output = machine.install("--skip-dependency-install", components="discord", **extra)
    assert code == 0, output[-3000:]
    lines = [line for line in output.splitlines() if "discord not synced" in line]
    assert len(lines) == 1, output[-3000:]
    assert lines[0].startswith("[bootstrap] Configuration only: discord not synced: ")
    assert lines[0].endswith("installer/sync.py install --yes --components discord")
    assert machine.calls("go-args ") == [], "a build ran"
    assert machine.calls("go-mod ") == ([] if missing == "go" else ["go-mod mod download proxy=off flags=-mod=readonly"])
    assert target.read_text(encoding="utf-8") == PYTHON_LAUNCHER
    assert {path: path.read_text(encoding="utf-8") for path in library} == library
    assert marker.is_file() and machine.recorded() == ["discord"]

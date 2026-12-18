#!/usr/bin/env python3
"""Black-box tests for PR 1 of #74: the Herdr library ships with the mux component."""
from __future__ import annotations

import contextlib
import importlib.util
import io
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import DEFAULT, patch

import pytest

from bootstrap import BootstrapApp, load_manifest
from gate_python import system_path

REPO = Path(__file__).resolve().parents[4]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
LIB_FILES = ("herdr_shared.py", "herdr_events.py")
def make_app(home: Path, *, repo: Path = REPO, dry_run: bool = False) -> BootstrapApp:
    return BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=dry_run)


def install_components(home: Path, components: tuple[str, ...], *,
                       pinned_go: bool = False) -> tuple[BootstrapApp, str]:
    app = make_app(home)
    output = io.StringIO()
    run: dict = {}
    if pinned_go:
        # A component with a go sync root (herdr's via-egress, a Go command since #308): the pinned Go, stood in for as
        # the installer's tests do (installer/tests/fixture_tree.py), and its build let through the patched run.
        spec = importlib.util.spec_from_file_location("fixture_tree", REPO / "installer/tests/fixture_tree.py")
        assert spec is not None and spec.loader is not None
        fixture_tree = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fixture_tree)
        fixture_tree.provide_fake_go(home, REPO)
        run["side_effect"] = lambda command, **kwargs: fixture_tree.runs_go(command, **kwargs) or DEFAULT
    with patch.object(app.runner, "run", **run), contextlib.redirect_stdout(output):
        app.apply_install(components=list(components), dependencies=[], skip_dependency_install=True, deps_only=False)
    return app, output.getvalue()


def clean_env(home: Path, **extra: str) -> dict[str, str]:
    return {"HOME": str(home), "PATH": system_path(home / ".local/bin"), **extra}


@pytest.mark.parametrize("name", LIB_FILES)
def test_manifest_and_repo_move_herdr_library_to_mux(name: str) -> None:
    mux = MANIFEST["components"]["mux"]
    herdr = MANIFEST["components"]["herdr"]
    mux_roots = {(root["source"], root["target"]): root for root in mux.get("sync_roots", [])}
    herdr_roots = herdr.get("sync_roots", [])

    new_source = f"tools/mux/lib/{name}"
    new_target = f"~/.local/lib/mux/{name}"
    old_source = f"herdr/lib/{name}"
    old_target = f"~/.local/lib/herdr/{name}"

    assert (new_source, new_target) in mux_roots, f"{new_source} -> {new_target} missing from mux sync_roots"
    assert mux_roots[(new_source, new_target)].get("type") == "file"
    assert new_target in mux.get("targets", [])
    assert old_target not in herdr.get("targets", [])
    assert old_target not in herdr.get("backup_targets", [])
    assert not any(root.get("target") == old_target or root.get("source") == old_source for root in herdr_roots)
    assert (REPO / new_source).is_file()
    assert not (REPO / old_source).exists()


def test_mux_only_install_places_herdr_library_in_mux_only() -> None:
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_components(home, ("mux",))
        mux_lib = home / ".local/lib/mux"
        for name in LIB_FILES:
            assert (mux_lib / name).is_file(), f"missing {mux_lib / name}"
        assert not (home / ".local/lib/herdr").exists()
        assert list((home / ".local/bin").glob("herdr-*")) == []


def test_mux_only_install_runs_lane_and_imports_mux_lane_api() -> None:
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_components(home, ("mux",))
        assert not (home / ".local/lib/herdr").exists()
        assert list((home / ".local/bin").glob("herdr-*")) == []

        heavy = home / "heavy"
        heavy.mkdir()
        env = clean_env(home, LANE_HEAVY_DIR=str(heavy))

        lane = str(home / ".local/bin/lane")
        help_cmd = subprocess.run([lane, "--help"], env=env, capture_output=True, text=True, timeout=30)
        assert help_cmd.returncode == 0, help_cmd.stderr
        assert "usage:" in help_cmd.stdout.lower()

        topic_cmd = subprocess.run([lane, "help"], env=env, capture_output=True, text=True, timeout=30)
        assert topic_cmd.returncode == 0, topic_cmd.stderr
        assert "lane help" in topic_cmd.stdout

        mux_lib = home / ".local/lib/mux"
        code = (
            f"import sys; sys.path.insert(0, {str(mux_lib)!r}); "
            "import mux_lane.api, herdr_shared, herdr_events; "
            "print(herdr_shared.__file__); print(herdr_events.__file__)"
        )
        imported = subprocess.run([sys.executable, "-I", "-c", code], env=env, capture_output=True, text=True,
                                  timeout=30)
        assert imported.returncode == 0, imported.stderr
        loaded = [Path(line).resolve() for line in imported.stdout.splitlines() if line.strip()]
        assert loaded == [mux_lib / "herdr_shared.py", mux_lib / "herdr_events.py"]

        status_cmd = subprocess.run([lane, "status"], env=env, capture_output=True, text=True, timeout=30)
        assert status_cmd.returncode == 0, status_cmd.stderr
        assert "no lanes recorded" in status_cmd.stdout


def test_both_components_herdr_tools_use_mux_library() -> None:
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_components(home, ("mux", "herdr"), pinned_go=True)
        env = clean_env(home)
        for tool in ("herdr-service", "herdr-job"):
            shown = subprocess.run([str(home / ".local/bin" / tool), "--help"], env=env, capture_output=True,
                                   text=True, timeout=30)
            assert shown.returncode == 0, f"{tool} --help failed: {shown.stderr}"
            assert "usage:" in shown.stdout.lower()
        for name in LIB_FILES:
            assert (home / ".local/lib/mux" / name).is_file(), f"missing ~/.local/lib/mux/{name}"
            assert not (home / ".local/lib/herdr" / name).exists(), f"unexpected ~/.local/lib/herdr/{name}"


@pytest.mark.parametrize("target", ("mux_lane.api", "mux_herdr", "herdr-service"))
def test_hard_cutover_no_fallback_import_from_herdr_lib(target: str) -> None:
    """Hard cutover: nothing falls back to importing herdr_shared/herdr_events from ~/.local/lib/herdr."""
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_components(home, ("mux", "herdr"), pinned_go=True)
        mux_lib = home / ".local/lib/mux"
        herdr_lib = home / ".local/lib/herdr"
        herdr_lib.mkdir(parents=True, exist_ok=True)
        # herdr-service imports none of the Herdr library since its generic runner (#211): what it imports from the
        # mux library, the provider interface, must not be found in ~/.local/lib/herdr either.
        for name in (*LIB_FILES, *(("mux_provider.py",) if target == "herdr-service" else ())):
            in_mux = mux_lib / name
            in_herdr = herdr_lib / name
            if in_mux.exists():
                shutil.move(str(in_mux), str(in_herdr))
            assert in_herdr.is_file()
            assert not in_mux.exists()

        env = clean_env(home)
        if target == "herdr-service":
            result = subprocess.run([str(home / ".local/bin/herdr-service"), "--help"], env=env, capture_output=True,
                                    text=True, timeout=30)
        elif target == "mux_lane.api":
            code = f"import sys; sys.path.insert(0, {str(mux_lib)!r}); import mux_lane.api"
            result = subprocess.run([sys.executable, "-I", "-c", code], env=env, capture_output=True, text=True,
                                    timeout=30)
        else:
            code = f"import sys; sys.path.insert(0, {str(mux_lib)!r}); import mux_herdr, herdr_events"
            result = subprocess.run([sys.executable, "-I", "-c", code], env=env, capture_output=True, text=True,
                                    timeout=30)
        assert result.returncode != 0, f"{target} unexpectedly fell back to ~/.local/lib/herdr"

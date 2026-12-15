#!/usr/bin/env python3
"""Black-box tests for PR 1 of #74: the Herdr library ships with the mux component."""
from __future__ import annotations

import contextlib
import hashlib
import io
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

import pytest

import retired_paths
from bootstrap import BootstrapApp, load_manifest
from gate_python import system_path
from history_fixtures import former_blob

REPO = Path(__file__).resolve().parents[4]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
# Permanent main commit right before PR 1 moved herdr/lib/{herdr_shared,herdr_events}.py into mux/lib/.
BASE_COMMIT = "e56f4e4"
LIB_FILES = ("herdr_shared.py", "herdr_events.py")
# Frozen SHA-256 digests of the pre-move herdr/lib/ copies, so retirement manifest checks work in shallow clones too.
FORMER_DIGESTS = {
    "herdr_shared.py": "425df2ad8d5e7420a30d26aa92e3d394ae7a8ae8ea2bf0229f5396cd3a539538",
    "herdr_events.py": "11cb6e329e8e2c3f54a3b229fcd3d3abf8ad4cf07ea5235ff7e050f65674b5e8",
}


def make_app(home: Path, *, repo: Path = REPO, dry_run: bool = False) -> BootstrapApp:
    return BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=dry_run)


def install_components(home: Path, components: tuple[str, ...]) -> tuple[BootstrapApp, str]:
    app = make_app(home)
    output = io.StringIO()
    with patch.object(app.runner, "run"), contextlib.redirect_stdout(output):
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
        install_components(home, ("mux", "herdr"))
        env = clean_env(home)
        for tool in ("herdr-service", "herdr-layout", "herdr-job"):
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
        install_components(home, ("mux", "herdr"))
        mux_lib = home / ".local/lib/mux"
        herdr_lib = home / ".local/lib/herdr"
        herdr_lib.mkdir(parents=True, exist_ok=True)
        for name in LIB_FILES:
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


@pytest.mark.parametrize("name", LIB_FILES)
def test_retired_paths_manifest_fingerprints_former_herdr_library(name: str) -> None:
    manifest = retired_paths.load(REPO)
    target = f"~/.local/lib/herdr/{name}"
    expected_digest = FORMER_DIGESTS[name]
    entries = [manifest.get(component, {}).get(target) for component in ("mux", "herdr")
               if target in manifest.get(component, {})]
    assert entries, f"{target} missing from installer/legacy/retired-paths.json under mux or herdr"
    assert any(expected_digest in retired_paths.accepted(entry) for entry in entries), (
        f"{target} does not match pre-move SHA-256 {expected_digest}"
    )


@pytest.mark.parametrize("name", LIB_FILES)
def test_retirement_exact_former_copy_moves_to_backup(name: str) -> None:
    former = former_blob(REPO, BASE_COMMIT, f"herdr/lib/{name}")
    assert hashlib.sha256(former).hexdigest() == FORMER_DIGESTS[name]
    relative = f".local/lib/herdr/{name}"
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        target = home / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(former)
        app, output = install_components(home, ("mux", "herdr"))
        assert not target.exists(), f"{target} was not retired"
        assert (app.backup_dir / relative).read_bytes() == former
        assert f"Retiring fingerprint-matched path {target}" in output
        assert (home / ".local/lib/mux" / name).is_file()


@pytest.mark.parametrize("name", LIB_FILES)
def test_retirement_edited_former_copy_is_preserved_and_reported(name: str) -> None:
    former = former_blob(REPO, BASE_COMMIT, f"herdr/lib/{name}")
    edited = former + b"# local edit\n"
    relative = f".local/lib/herdr/{name}"
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        target = home / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(edited)
        _app, output = install_components(home, ("mux", "herdr"))
        assert target.exists() and target.read_bytes() == edited, f"edited {target} was not preserved"
        assert f"Preserving modified retired path {target}" in output
        assert (home / ".local/lib/mux" / name).is_file()


def test_changed_since_move_selects_mux_and_herdr() -> None:
    base_manifest = former_blob(REPO, BASE_COMMIT, "config/bootstrap.toml")
    base_retired = former_blob(REPO, BASE_COMMIT, "config/retired-paths.json")
    base_files = {name: former_blob(REPO, BASE_COMMIT, f"herdr/lib/{name}") for name in LIB_FILES}

    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        repo = root / "repo"
        home = root / "home"
        repo.mkdir()
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": str(root / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"}

        def git(*args: str) -> str:
            return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *args], cwd=repo, env=git_env,
                                  check=True, capture_output=True, text=True).stdout.strip()

        def write_bytes(rel: str, data: bytes) -> None:
            path = repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)

        git("init", "-q", "-b", "main")
        write_bytes("installer/manifest.toml", base_manifest)
        write_bytes("installer/legacy/retired-paths.json", base_retired)
        for name, data in base_files.items():
            write_bytes(f"herdr/lib/{name}", data)
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        base_ref = git("rev-parse", "HEAD")

        (repo / "tools/mux/lib").mkdir(parents=True, exist_ok=True)
        for name in LIB_FILES:
            git("mv", f"herdr/lib/{name}", f"tools/mux/lib/{name}")
        write_bytes("installer/manifest.toml", (REPO / "installer/manifest.toml").read_bytes())
        write_bytes("installer/legacy/retired-paths.json", (REPO / "installer/legacy/retired-paths.json").read_bytes())
        git("add", "-A")
        git("commit", "-q", "-m", "move herdr library to mux")

        app = make_app(home, repo=repo, dry_run=True)
        with contextlib.redirect_stdout(io.StringIO()):
            picked = app.components_changed_since(base_ref)
        assert {"mux", "herdr"} <= set(picked), f"picked={picked!r}"


def test_changed_since_mux_library_edit_selects_mux() -> None:
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        repo = root / "repo"
        home = root / "home"
        repo.mkdir()
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": str(root / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"}

        def git(*args: str) -> str:
            return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *args], cwd=repo, env=git_env,
                                  check=True, capture_output=True, text=True).stdout.strip()

        git("init", "-q", "-b", "main")
        (repo / "installer/legacy").mkdir(parents=True)
        (repo / "installer/legacy/retired-paths.json").write_text("{}\n")
        (repo / "README.md").write_text("x\n")
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        base_ref = git("rev-parse", "HEAD")

        (repo / "tools/mux/lib").mkdir(parents=True)
        for name in LIB_FILES:
            (repo / "tools/mux/lib" / name).write_text("# changed\n")
        git("add", "-A")
        git("commit", "-q", "-m", "edit moved herdr library")

        app = make_app(home, repo=repo, dry_run=True)
        with contextlib.redirect_stdout(io.StringIO()):
            picked = app.components_changed_since(base_ref)
        assert picked == ["mux"]

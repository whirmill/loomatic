#!/usr/bin/env python3
"""Black-box tests for PR 2 of #74: `lane-heavy` is the only heavy-slot limiter name.

Covers:
- Removal & retirement: `herdr/bin/herdr-heavy` deleted, removed from `config/bootstrap.toml`, never installed,
  fingerprinted in `config/retired-paths.json` (exact copy moves to backup; edited copy stays and is reported),
  and `--changed-since` deleting `herdr/bin/herdr-heavy` selects `mux` and `herdr`.
- `lane-heavy` without the `herdr` component: default slot dir `/tmp/lane-heavy-<uid>` (via `status --json`),
  and a command in a slot sees `LANE_HEAVY_SLOT` and NOT `HERDR_HEAVY_SLOT`.
- Env policy: neutral `LANE_HEAVY_*` take effect and legacy `HERDR_HEAVY_*` alone have no effect (MAX,
  LANE_BUDGET, DIR, DIR_REQUIRED, SLOT, WAIT_MIN, POLL_S, NICE, BIN, and `check_all.hermetic_env`).
- `wt-hydrate`: outside a slot re-execs through `lane-heavy` only; with `lane-heavy` absent refuses (exit 69)
  naming `lane-heavy` and the `mux` component; ignores `HERDR_HEAVY_SLOT`.
- `check_machines`: reports heavy slots and lane budget with no `herdr-heavy` installed and never names
  `herdr-heavy`.
- Texts: `lane help all`, `lane-heavy --help`, `lane-heavy` error/timeout messages, `lane status`, and
  `lane start` load-check text contain none of `herdr-heavy`, `HERDR_HEAVY_`, `/tmp/herdr-heavy`.
"""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from unittest.mock import patch

import retired_paths
from bootstrap import BootstrapApp, load_manifest
from fake_mux_fixtures import write_fakes
from gate_python import system_path
from history_fixtures import former_blob

REPO = Path(__file__).resolve().parents[1]
LANE = REPO / "mux/bin/lane"
LANE_HEAVY = REPO / "mux/bin/lane-heavy"
WT_HYDRATE = REPO / "worktrunk/bin/wt-hydrate"
MANIFEST = load_manifest(REPO / "config/bootstrap.toml")
# Permanent main commit right before PR 2 removed herdr/bin/herdr-heavy.
BASE_COMMIT = "17b9a47"
FORMER_HERDR_HEAVY_DIGEST = "9439c7adba7187711a8af57db154d5d3dd986ca0d629353bcc5493f4aeccd8a4"
FORBIDDEN_HEAVY_TOKENS = ("herdr-heavy", "HERDR_HEAVY_", "/tmp/herdr-heavy")


def make_app(home: Path, *, repo: Path = REPO, dry_run: bool = False) -> BootstrapApp:
    return BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=dry_run)


def install_components(home: Path, components: tuple[str, ...]) -> tuple[BootstrapApp, str]:
    app = make_app(home)
    output = io.StringIO()
    with patch.object(app.runner, "run"), contextlib.redirect_stdout(output):
        app.apply_install(components=list(components), dependencies=[], skip_dependency_install=True, deps_only=False)
    return app, output.getvalue()


def clean_env(home: Path, *bin_dirs: Path, **extra: str) -> dict[str, str]:
    return {
        "HOME": str(home),
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_STATE_HOME": str(home / ".local/state"),
        "PATH": system_path(*bin_dirs),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "PYTHONDONTWRITEBYTECODE": "1",
        "LANE_AUTO_PRUNE": "0",
        **extra,
    }


def heavy_status_json(tool: Path, env: dict[str, str]) -> tuple[subprocess.CompletedProcess[str], dict]:
    proc = subprocess.run([str(tool), "status", "--json"], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, f"status --json failed ({proc.returncode}): stdout={proc.stdout!r} stderr={proc.stderr!r}"
    return proc, json.loads(proc.stdout)


# ---------------------------------------------------------------------------
# A. Bootstrap, retirement and --changed-since (PR 2)
# ---------------------------------------------------------------------------


def test_herdr_heavy_removed_from_repo_manifest_and_install() -> None:
    """`herdr/bin/herdr-heavy` is deleted, removed from `config/bootstrap.toml`, and never installed."""
    herdr = MANIFEST["components"]["herdr"]
    assert not (REPO / "herdr/bin/herdr-heavy").exists()
    assert "~/.local/bin/herdr-heavy" not in herdr.get("targets", [])
    assert "~/.local/bin/herdr-heavy" not in herdr.get("backup_targets", [])
    assert not any(
        root.get("target") == "~/.local/bin/herdr-heavy" or root.get("source") == "herdr/bin/herdr-heavy"
        for root in herdr.get("sync_roots", [])
    )
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        install_components(home, ("mux", "herdr"))
        assert not (home / ".local/bin/herdr-heavy").exists()
        assert (home / ".local/bin/lane-heavy").is_file()


def test_retired_paths_manifest_fingerprints_herdr_heavy() -> None:
    """`config/retired-paths.json` fingerprints `~/.local/bin/herdr-heavy` with its pre-PR-2 SHA-256."""
    manifest = retired_paths.load(REPO)
    target = "~/.local/bin/herdr-heavy"
    entries = [manifest.get(comp, {}).get(target) for comp in ("mux", "herdr") if target in manifest.get(comp, {})]
    assert entries, f"{target} missing from config/retired-paths.json under mux or herdr"
    assert any(FORMER_HERDR_HEAVY_DIGEST in retired_paths.accepted(entry) for entry in entries), (
        f"{target} does not match pre-PR-2 SHA-256 {FORMER_HERDR_HEAVY_DIGEST}"
    )


def test_retirement_exact_and_edited_herdr_heavy_copies() -> None:
    """Exact installed old `~/.local/bin/herdr-heavy` moves to backup; edited copy stays and is reported."""
    former = former_blob(REPO, BASE_COMMIT, "herdr/bin/herdr-heavy")
    assert hashlib.sha256(former).hexdigest() == FORMER_HERDR_HEAVY_DIGEST
    relative = ".local/bin/herdr-heavy"

    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        target = home / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(former)
        app, output = install_components(home, ("mux",))
        assert not target.exists(), f"{target} was not retired"
        assert (app.backup_dir / relative).read_bytes() == former
        assert f"Retiring fingerprint-matched path {target}" in output

    edited = former + b"# local edit\n"
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve()
        target = home / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(edited)
        _app, output = install_components(home, ("mux",))
        assert target.exists() and target.read_bytes() == edited, f"edited {target} was not preserved"
        assert f"Preserving modified retired path {target}" in output


def test_changed_since_herdr_heavy_deletion_selects_mux_and_herdr() -> None:
    """`--changed-since` with a diff deleting `herdr/bin/herdr-heavy` selects `mux` and `herdr`."""
    base_manifest = former_blob(REPO, BASE_COMMIT, "config/bootstrap.toml")
    base_retired = former_blob(REPO, BASE_COMMIT, "config/retired-paths.json")
    base_tool = former_blob(REPO, BASE_COMMIT, "herdr/bin/herdr-heavy")

    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        repo = root / "repo"
        home = root / "home"
        repo.mkdir()
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": str(root / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"}

        def git(*args: str) -> str:
            return subprocess.run(
                ["git", "-c", "user.name=t", "-c", "user.email=t@t", *args],
                cwd=repo, env=git_env, check=True, capture_output=True, text=True,
            ).stdout.strip()

        def write_bytes(rel: str, data: bytes) -> None:
            path = repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)

        git("init", "-q", "-b", "main")
        write_bytes("config/bootstrap.toml", base_manifest)
        write_bytes("config/retired-paths.json", base_retired)
        write_bytes("herdr/bin/herdr-heavy", base_tool)
        git("add", "-A")
        git("commit", "-q", "-m", "base")
        base_ref = git("rev-parse", "HEAD")

        git("rm", "-q", "herdr/bin/herdr-heavy")
        write_bytes("config/bootstrap.toml", (REPO / "config/bootstrap.toml").read_bytes())
        write_bytes("config/retired-paths.json", (REPO / "config/retired-paths.json").read_bytes())
        git("add", "-A")
        git("commit", "-q", "-m", "delete herdr-heavy")

        app = make_app(home, repo=repo, dry_run=True)
        with contextlib.redirect_stdout(io.StringIO()):
            picked = app.components_changed_since(base_ref)
        assert {"mux", "herdr"} <= set(picked), f"picked={picked!r}"


# ---------------------------------------------------------------------------
# B. `lane-heavy` without herdr, default slot dir and slot env (PR 2)
# ---------------------------------------------------------------------------


def test_lane_heavy_without_herdr_uses_default_lane_heavy_dir() -> None:
    """With only the `mux` component installed and `LANE_HEAVY_DIR` unset, `lane-heavy status --json`
    reports default slot dir `/tmp/lane-heavy-<uid>` (ignoring TMPDIR)."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        install_components(home, ("mux",))
        assert not (home / ".local/lib/herdr").exists()
        assert list((home / ".local/bin").glob("herdr-*")) == []

        lane_heavy = home / ".local/bin/lane-heavy"
        assert lane_heavy.is_file()
        env = clean_env(home, home / ".local/bin", TMPDIR=str(root / "ignored-tmp"))
        assert shutil.which("herdr-heavy", path=env["PATH"]) is None

        _proc, report = heavy_status_json(lane_heavy, env)
        expected_dir = f"/tmp/lane-heavy-{os.getuid()}"
        assert report["dir"] == expected_dir, f"expected default dir {expected_dir!r}, got {report!r}"
        assert report["dir_source"] == "default", report


def test_lane_heavy_without_herdr_exports_lane_heavy_slot_only() -> None:
    """With only the `mux` component installed, a command run in a slot sees `LANE_HEAVY_SLOT` and NOT
    `HERDR_HEAVY_SLOT`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        install_components(home, ("mux",))
        assert not (home / ".local/lib/herdr").exists()
        assert list((home / ".local/bin").glob("herdr-*")) == []

        lane_heavy = home / ".local/bin/lane-heavy"
        slot_dir = root / "slots"
        env = clean_env(home, home / ".local/bin", LANE_HEAVY_DIR=str(slot_dir))
        probe = (
            "import json, os; "
            "print(json.dumps({'lane': os.environ.get('LANE_HEAVY_SLOT'), "
            "'herdr': os.environ.get('HERDR_HEAVY_SLOT')}))"
        )
        proc = subprocess.run(
            [str(lane_heavy), "--", sys.executable, "-I", "-B", "-c", probe],
            env=env, capture_output=True, text=True, timeout=30,
        )
        assert proc.returncode == 0, f"stdout={proc.stdout!r} stderr={proc.stderr!r}"
        seen = json.loads(proc.stdout)
        assert seen["lane"] == "1", f"expected LANE_HEAVY_SLOT='1', got {seen!r}"
        assert seen["herdr"] is None, f"command in slot must not see HERDR_HEAVY_SLOT: {seen!r}"


# ---------------------------------------------------------------------------
# C. Env policy: LANE_HEAVY_* works, HERDR_HEAVY_* alone has NO effect (PR 2)
# ---------------------------------------------------------------------------


def test_lane_heavy_env_max_and_budget_neutral_only() -> None:
    """`LANE_HEAVY_MAX` and `LANE_HEAVY_LANE_BUDGET` take effect; `HERDR_HEAVY_MAX` and
    `HERDR_HEAVY_LANE_BUDGET` alone have no effect; launcher prints no 'overrides' note."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        slot_dir = root / "slots"
        base_env = clean_env(home, LANE_HEAVY_DIR=str(slot_dir))

        _proc, baseline = heavy_status_json(LANE_HEAVY, base_env)
        default_max = baseline["max"]
        default_budget = baseline["lane_budget"]
        assert default_max >= 2, f"default max_slots must be >= 2 so MAX=1 distinguishes override: {baseline!r}"
        assert baseline["lane_budget_source"] == "default", baseline

        # 1. MAX: neutral works, legacy alone stays default, both together prints no overrides note.
        _proc, neutral_max = heavy_status_json(LANE_HEAVY, {**base_env, "LANE_HEAVY_MAX": "1"})
        assert neutral_max["max"] == 1, neutral_max

        _proc, legacy_max = heavy_status_json(LANE_HEAVY, {**base_env, "HERDR_HEAVY_MAX": "1"})
        assert legacy_max["max"] == default_max, f"HERDR_HEAVY_MAX=1 was not ignored: {legacy_max!r}"

        both_proc, both_max = heavy_status_json(
            LANE_HEAVY, {**base_env, "LANE_HEAVY_MAX": "3", "HERDR_HEAVY_MAX": "1"},
        )
        assert both_max["max"] == 3, both_max
        assert "overrides" not in both_proc.stderr, f"unexpected overrides note on stderr: {both_proc.stderr!r}"

        # 2. LANE_BUDGET: neutral works, legacy alone stays default (both valid and invalid values).
        custom_budget = default_budget + 7
        _proc, neutral_budget = heavy_status_json(
            LANE_HEAVY, {**base_env, "LANE_HEAVY_LANE_BUDGET": str(custom_budget)},
        )
        assert neutral_budget["lane_budget"] == custom_budget, neutral_budget
        assert neutral_budget["lane_budget_source"] == "LANE_HEAVY_LANE_BUDGET", neutral_budget

        _proc, legacy_budget = heavy_status_json(
            LANE_HEAVY, {**base_env, "HERDR_HEAVY_LANE_BUDGET": str(custom_budget)},
        )
        assert legacy_budget["lane_budget"] == default_budget, (
            f"HERDR_HEAVY_LANE_BUDGET was not ignored: {legacy_budget!r}"
        )
        assert legacy_budget["lane_budget_source"] == "default", legacy_budget
        assert "lane_budget_note" not in legacy_budget, legacy_budget

        _proc, legacy_bad_budget = heavy_status_json(
            LANE_HEAVY, {**base_env, "HERDR_HEAVY_LANE_BUDGET": "bogus"},
        )
        assert legacy_bad_budget["lane_budget"] == default_budget, legacy_bad_budget
        assert "lane_budget_note" not in legacy_bad_budget, (
            f"invalid HERDR_HEAVY_LANE_BUDGET was not ignored: {legacy_bad_budget!r}"
        )

        _proc, neutral_bad_budget = heavy_status_json(
            LANE_HEAVY, {**base_env, "LANE_HEAVY_LANE_BUDGET": "bogus"},
        )
        assert neutral_bad_budget["lane_budget"] == default_budget, neutral_bad_budget
        assert "LANE_HEAVY_LANE_BUDGET" in neutral_bad_budget.get("lane_budget_note", ""), neutral_bad_budget


def test_lane_heavy_dir_required_slot_and_wait_env_ignore_legacy() -> None:
    """`LANE_HEAVY_{DIR,DIR_REQUIRED,SLOT,WAIT_MIN,POLL_S,NICE}` work; `HERDR_HEAVY_*` alone have no effect."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        slot_dir = root / "slots"
        expected_default = f"/tmp/lane-heavy-{os.getuid()}"

        # 1. HERDR_HEAVY_DIR alone is ignored (default dir is reported).
        _proc, legacy_dir = heavy_status_json(
            LANE_HEAVY, clean_env(home, HERDR_HEAVY_DIR=str(slot_dir)),
        )
        assert legacy_dir["dir"] == expected_default, f"HERDR_HEAVY_DIR was not ignored: {legacy_dir!r}"
        assert legacy_dir["dir_source"] == "default", legacy_dir

        # 2. LANE_HEAVY_DIR_REQUIRED=1 refuses even if HERDR_HEAVY_DIR is set; names LANE_HEAVY_DIR only.
        refused = subprocess.run(
            [str(LANE_HEAVY), "status", "--json"],
            env=clean_env(home, LANE_HEAVY_DIR_REQUIRED="1", HERDR_HEAVY_DIR=str(slot_dir)),
            capture_output=True, text=True, timeout=30,
        )
        assert refused.returncode == 2, f"expected refusal exit 2, got {refused.returncode}: {refused.stderr!r}"
        assert expected_default in refused.stderr, refused.stderr
        assert "LANE_HEAVY_DIR" in refused.stderr, refused.stderr
        for token in FORBIDDEN_HEAVY_TOKENS:
            assert token not in refused.stderr, f"{token!r} in refusal stderr: {refused.stderr!r}"

        # 3. HERDR_HEAVY_DIR_REQUIRED=1 alone is ignored.
        _proc, legacy_req = heavy_status_json(
            LANE_HEAVY, clean_env(home, HERDR_HEAVY_DIR_REQUIRED="1"),
        )
        assert legacy_req["dir"] == expected_default, legacy_req

        # 4. LANE_HEAVY_SLOT=held bypasses slot acquisition; HERDR_HEAVY_SLOT=held alone does NOT.
        probe = (
            "import json, os; "
            "print(json.dumps({'lane': os.environ.get('LANE_HEAVY_SLOT'), "
            "'herdr': os.environ.get('HERDR_HEAVY_SLOT')}))"
        )
        in_slot = subprocess.run(
            [str(LANE_HEAVY), "--", sys.executable, "-I", "-B", "-c", probe],
            env=clean_env(home, LANE_HEAVY_DIR_REQUIRED="1", LANE_HEAVY_SLOT="held"),
            capture_output=True, text=True, timeout=30,
        )
        assert in_slot.returncode == 0, f"LANE_HEAVY_SLOT failed to bypass acquisition: {in_slot.stderr!r}"
        assert json.loads(in_slot.stdout) == {"lane": "held", "herdr": None}

        legacy_slot = subprocess.run(
            [str(LANE_HEAVY), "--", sys.executable, "-I", "-B", "-c", probe],
            env=clean_env(home, LANE_HEAVY_DIR_REQUIRED="1", HERDR_HEAVY_SLOT="held"),
            capture_output=True, text=True, timeout=30,
        )
        assert legacy_slot.returncode == 2, (
            f"HERDR_HEAVY_SLOT=held must be ignored (expected exit 2 refusal): "
            f"rc={legacy_slot.returncode} stdout={legacy_slot.stdout!r} stderr={legacy_slot.stderr!r}"
        )

        # 5. Invalid HERDR_HEAVY_{WAIT_MIN,POLL_S,NICE} alone are ignored; invalid LANE_HEAVY_WAIT_MIN fails.
        ignored_knobs = subprocess.run(
            [str(LANE_HEAVY), "--", "true"],
            env=clean_env(
                home, LANE_HEAVY_DIR=str(slot_dir),
                HERDR_HEAVY_WAIT_MIN="bogus", HERDR_HEAVY_POLL_S="bogus", HERDR_HEAVY_NICE="bogus",
            ),
            capture_output=True, text=True, timeout=30,
        )
        assert ignored_knobs.returncode == 0, f"legacy knobs were not ignored: {ignored_knobs.stderr!r}"

        bad_wait = subprocess.run(
            [str(LANE_HEAVY), "--", "true"],
            env=clean_env(home, LANE_HEAVY_DIR=str(slot_dir), LANE_HEAVY_WAIT_MIN="bogus"),
            capture_output=True, text=True, timeout=30,
        )
        assert bad_wait.returncode == 2
        assert "LANE_HEAVY_WAIT_MIN" in bad_wait.stderr, bad_wait.stderr


def test_heavy_report_and_hermetic_guard_use_lane_heavy_env_only() -> None:
    """`mux_lane.api.heavy_report()` honors `LANE_HEAVY_BIN` and ignores `HERDR_HEAVY_BIN`;
    `check_all.hermetic_env()` sets `LANE_HEAVY_DIR_REQUIRED=1` and drops `LANE_HEAVY_DIR`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        slot_dir = root / "slots"
        fake_bin = root / "fake-heavy.py"
        fake_bin.write_text(
            "import json\n"
            "print(json.dumps({'max': 77, 'lane_budget': 33, 'load': [0.1], 'cores': 8, 'slots': []}))\n"
        )
        code = (
            f"import json, sys; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
            "from mux_lane.api import heavy_report; print(json.dumps(heavy_report()))"
        )

        neutral = subprocess.run(
            [sys.executable, "-I", "-B", "-c", code],
            env=clean_env(home, LANE_HEAVY_DIR=str(slot_dir), LANE_HEAVY_BIN=str(fake_bin)),
            capture_output=True, text=True, timeout=30,
        )
        assert neutral.returncode == 0, neutral.stderr
        neutral_report = json.loads(neutral.stdout)
        assert neutral_report["max"] == 77 and neutral_report["lane_budget"] == 33, neutral_report

        legacy = subprocess.run(
            [sys.executable, "-I", "-B", "-c", code],
            env=clean_env(home, LANE_HEAVY_DIR=str(slot_dir), HERDR_HEAVY_BIN=str(fake_bin)),
            capture_output=True, text=True, timeout=30,
        )
        assert legacy.returncode == 0, legacy.stderr
        legacy_report = json.loads(legacy.stdout)
        assert isinstance(legacy_report, dict) and legacy_report.get("max") != 77, (
            f"HERDR_HEAVY_BIN was not ignored: {legacy_report!r}"
        )

        guard_code = (
            f"import json, sys; sys.path.insert(0, {str(REPO / 'scripts')!r}); "
            "import check_all; "
            "print(json.dumps(check_all.hermetic_env({'LANE_HEAVY_DIR': '/shared/heavy', "
            "'LANE_HEAVY_DIR_REQUIRED': '', 'PATH': '/bin'})))"
        )
        guard = subprocess.run(
            [sys.executable, "-I", "-B", "-c", guard_code],
            env=clean_env(home), capture_output=True, text=True, timeout=30,
        )
        assert guard.returncode == 0, guard.stderr
        hermetic = json.loads(guard.stdout)
        assert hermetic.get("LANE_HEAVY_DIR_REQUIRED") == "1", hermetic
        assert "LANE_HEAVY_DIR" not in hermetic, hermetic
        assert "HERDR_HEAVY_DIR_REQUIRED" not in hermetic, hermetic


# ---------------------------------------------------------------------------
# D. `wt-hydrate` (PR 2)
# ---------------------------------------------------------------------------


def test_wt_hydrate_reexecs_through_lane_heavy_only_and_refuses_without_it() -> None:
    """`wt-hydrate` outside a slot re-execs through `lane-heavy` only; with `lane-heavy` absent (even if
    `herdr-heavy` is on PATH) it refuses (exit 69) naming `lane-heavy` and the `mux` component; it ignores
    `HERDR_HEAVY_SLOT` and honors `LANE_HEAVY_SLOT`."""
    fake_lane_heavy = (
        "#!/bin/sh\n"
        'printf \'{"tool": "lane-heavy", "argv": "%s"}\\n\' "$*" >> "$FAKE_LOG"\n'
        '[ "$1" = "--" ] && shift\n'
        'LANE_HEAVY_SLOT=fake exec "$@"\n'
    )
    decoy_herdr_heavy = (
        "#!/bin/sh\n"
        'printf \'{"tool": "herdr-heavy", "argv": "%s"}\\n\' "$*" >> "$FAKE_LOG"\n'
        "exit 99\n"
    )
    fake_uv = (
        "#!/bin/sh\n"
        'printf \'{"tool": "uv", "argv": "%s", "lane_slot": "%s", "herdr_slot": "%s"}\\n\' '
        '"$*" "${LANE_HEAVY_SLOT:-}" "${HERDR_HEAVY_SLOT:-}" >> "$FAKE_LOG"\n'
    )

    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        tree = root / "tree"
        tree.mkdir()
        log = root / "calls.jsonl"
        git_env = clean_env(home, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        subprocess.run(["git", "init", "-q", str(tree)], env=git_env, check=True)
        (tree / "uv.lock").write_text("version = 1\n")

        bin_dir = root / "bin"
        write_fakes(bin_dir, {
            "lane-heavy": fake_lane_heavy,
            "herdr-heavy": decoy_herdr_heavy,
            "uv": fake_uv,
        })
        # Restricted system dir with only git so no real lane-heavy/herdr-heavy/uv leaks from host PATH.
        sys_dir = root / "sys"
        sys_dir.mkdir()
        git_path = shutil.which("git")
        assert git_path
        (sys_dir / "git").symlink_to(git_path)

        def run_hydrate(*args: str, **extra: str) -> subprocess.CompletedProcess[str]:
            env = {
                "PATH": f"{bin_dir}:{sys_dir}",
                "HOME": str(home),
                "GIT_CONFIG_GLOBAL": os.devnull,
                "GIT_CONFIG_NOSYSTEM": "1",
                "PYTHONDONTWRITEBYTECODE": "1",
                "FAKE_LOG": str(log),
                **extra,
            }
            return subprocess.run(
                [sys.executable, "-B", str(WT_HYDRATE), *args],
                cwd=tree, env=env, capture_output=True, text=True, timeout=30,
            )

        def calls() -> list[dict]:
            if not log.exists():
                return []
            return [json.loads(line) for line in log.read_text().splitlines() if line.strip()]

        # 1. Outside a slot with lane-heavy (and decoy herdr-heavy) on PATH -> uses lane-heavy only.
        ok = run_hydrate("--no-copy")
        assert ok.returncode == 0, f"stdout={ok.stdout!r} stderr={ok.stderr!r}"
        rows = calls()
        assert [row["tool"] for row in rows] == ["lane-heavy", "uv"], rows
        assert rows[1]["lane_slot"] == "fake" and rows[1]["herdr_slot"] == "", rows

        # 2. Remove lane-heavy while keeping decoy herdr-heavy -> refuses exit 69, names mux component.
        (bin_dir / "lane-heavy").unlink()
        log.unlink()
        refused = run_hydrate("--no-copy")
        assert refused.returncode == 69, f"expected exit 69, got {refused.returncode}: {refused.stderr!r}"
        assert calls() == [], f"wt-hydrate must not invoke herdr-heavy or uv when lane-heavy is absent: {calls()!r}"
        assert "lane-heavy" in refused.stderr, refused.stderr
        assert "mux component" in refused.stderr, refused.stderr
        assert "herdr-heavy" not in refused.stderr, refused.stderr
        assert "herdr component" not in refused.stderr, refused.stderr

        # 3. HERDR_HEAVY_SLOT alone (without LANE_HEAVY_SLOT or lane-heavy) is ignored -> refuses exit 69.
        legacy_slot = run_hydrate("--no-copy", HERDR_HEAVY_SLOT="held")
        assert legacy_slot.returncode == 69, (
            f"wt-hydrate must ignore HERDR_HEAVY_SLOT: rc={legacy_slot.returncode} stderr={legacy_slot.stderr!r}"
        )
        assert calls() == [], calls()

        # 4. LANE_HEAVY_SLOT=held runs inside the slot without needing lane-heavy on PATH.
        in_slot = run_hydrate("--no-copy", LANE_HEAVY_SLOT="held")
        assert in_slot.returncode == 0, f"stdout={in_slot.stdout!r} stderr={in_slot.stderr!r}"
        rows = calls()
        assert len(rows) == 1 and rows[0]["tool"] == "uv" and rows[0]["lane_slot"] == "held", rows

        # 5. `--help` contains no legacy heavy names.
        helped = run_hydrate("--help")
        assert helped.returncode == 0, helped.stderr
        for token in FORBIDDEN_HEAVY_TOKENS:
            assert token not in helped.stdout, f"{token!r} still in `wt-hydrate --help`"


# ---------------------------------------------------------------------------
# E. `check_machines` (PR 2)
# ---------------------------------------------------------------------------


def test_check_machines_reports_lane_heavy_slots_without_herdr_heavy() -> None:
    """`check_machines` probes `lane-heavy status --json` with no `herdr-heavy` installed, reports its slots
    and lane budget, never names `herdr-heavy`, and ignores a decoy `herdr-heavy` if present."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        commit = subprocess.run(
            ["git", "-C", str(REPO), "rev-parse", "HEAD"], check=True, capture_output=True, text=True,
        ).stdout.strip()

        def populate_home(target: Path, lane_heavy_payload: dict) -> None:
            local_bin = target / ".local/bin"
            write_fakes(local_bin, {
                "lane-heavy": f"#!/bin/sh\necho '{json.dumps(lane_heavy_payload)}'\n",
            })
            state = target / ".local/state/loomatic"
            state.mkdir(parents=True)
            (state / "installed.json").write_text(json.dumps({
                "format": 1, "commit": commit, "components": ["mux"], "dependencies": [],
            }))
            (target / ".config/zsh").mkdir(parents=True)
            (target / ".config/zsh/secrets.zsh").write_text("")
            (target / ".config/git").mkdir(parents=True)
            (target / ".config/git/allowed_signers").write_text("me ssh-ed25519 AAAA\n")
            for harness in ("claude", "codex", "pi", "antigravity"):
                key = target / f".ssh/id_ed25519_{harness}_github.pub"
                key.parent.mkdir(parents=True, exist_ok=True)
                key.write_text("ssh-ed25519 AAAA\n")
            (target / ".ssh/id_ed25519_herdr_auth").write_text("key\n")
            for login in (
                ".claude/.credentials.json", ".codex/auth.json", ".pi/agent/auth.json", ".config/gh/hosts.yml",
            ):
                path = target / login
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("{}\n")

        populate_home(home, {"max": 4, "lane_budget": 9, "lane_budget_source": "LANE_HEAVY_LANE_BUDGET"})
        assert not (home / ".local/bin/herdr-heavy").exists()

        runner = (
            "import importlib.util, json, sys\n"
            "from pathlib import Path\n"
            "sys.dont_write_bytecode = True\n"
            f"root = Path({str(REPO)!r})\n"
            "spec = importlib.util.spec_from_file_location('check_machines', root / 'scripts/check_machines.py')\n"
            "check = importlib.util.module_from_spec(spec)\n"
            "sys.modules['check_machines'] = check\n"
            "spec.loader.exec_module(check)\n"
            "manifest = {'defaults': {'components': {'default': ['mux']}}, "
            "'components': {'mux': {'kind': 'sync'}}, 'dependencies': {}}\n"
            f"ref = check.Reference('origin/main', {commit!r}, manifest, [], [], [], 'github.com/o/r')\n"
            "machine = check.Machine('local (this machine)')\n"
            "check.probe(machine, ref)\n"
            "lines = check.report(machine, ref, [machine])\n"
            "print(json.dumps({'seen': {'heavy_max': (machine.seen or {}).get('heavy_max'), "
            "'lane_budget': (machine.seen or {}).get('lane_budget'), "
            "'lane_budget_source': (machine.seen or {}).get('lane_budget_source')}, 'lines': lines}))\n"
        )

        # Case 1: Only lane-heavy installed (no herdr-heavy anywhere).
        env = clean_env(home, home / ".local/bin")
        assert shutil.which("herdr-heavy", path=env["PATH"]) is None
        proc = subprocess.run([sys.executable, "-B", "-c", runner], env=env, capture_output=True, text=True, timeout=30)
        assert proc.returncode == 0, f"stdout={proc.stdout!r} stderr={proc.stderr!r}"
        data = json.loads(proc.stdout)
        assert data["seen"]["heavy_max"] == 4, data
        assert data["seen"]["lane_budget"] == 9, data
        report_text = "\n".join(data["lines"])
        assert "lane-heavy 4 slots" in report_text, report_text
        assert "lane budget 9 (LANE_HEAVY_LANE_BUDGET)" in report_text, report_text
        for token in FORBIDDEN_HEAVY_TOKENS:
            assert token not in report_text, f"{token!r} in check_machines output: {report_text!r}"

        # Case 2: Decoy herdr-heavy beside lane-heavy is ignored.
        write_fakes(home / ".local/bin", {
            "lane-heavy": "#!/bin/sh\necho '{\"max\": 4, \"lane_budget\": 7}'\n",
            "herdr-heavy": "#!/bin/sh\necho '{\"max\": 99, \"lane_budget\": 99}'\n",
        })
        proc2 = subprocess.run([sys.executable, "-B", "-c", runner], env=env, capture_output=True, text=True, timeout=30)
        assert proc2.returncode == 0, proc2.stderr
        data2 = json.loads(proc2.stdout)
        assert data2["seen"]["heavy_max"] == 4 and data2["seen"]["lane_budget"] == 7, data2


# ---------------------------------------------------------------------------
# F. Lane texts, `lane help all` and `lane-heavy` messages (PR 2)
# ---------------------------------------------------------------------------


def test_lane_texts_and_help_contain_no_legacy_heavy_names() -> None:
    """`lane help all`, `lane-heavy --help`, `lane-heavy` runtime/timeout messages, `lane status`, and
    `lane start` load-check texts contain none of `herdr-heavy`, `HERDR_HEAVY_`, `/tmp/herdr-heavy`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        slot_dir = root / "slots"

        # 1. `lane help all` across backends.
        for backend_extra in ({"MUX_BACKEND": "herdr"}, {"MUX_BACKEND": "rex"}, {}):
            shown = subprocess.run(
                [str(LANE), "help", "all"],
                env=clean_env(home, **backend_extra),
                capture_output=True, text=True, timeout=30,
            )
            assert shown.returncode == 0, shown.stderr
            for token in FORBIDDEN_HEAVY_TOKENS:
                assert token not in shown.stdout, f"{token!r} in `lane help all` ({backend_extra})"

        # 2. `lane-heavy --help`.
        helped = subprocess.run(
            [str(LANE_HEAVY), "--help"],
            env=clean_env(home), capture_output=True, text=True, timeout=30,
        )
        assert helped.returncode == 0, helped.stderr
        for token in FORBIDDEN_HEAVY_TOKENS:
            assert token not in helped.stdout, f"{token!r} in `lane-heavy --help`"
        assert "lane-heavy" in helped.stdout
        assert "LANE_HEAVY_" in helped.stdout
        assert "/tmp/lane-heavy-" in helped.stdout

        # 3. `lane-heavy` unknown option error.
        bad_opt = subprocess.run(
            [str(LANE_HEAVY), "--bogus-flag"],
            env=clean_env(home), capture_output=True, text=True, timeout=30,
        )
        assert bad_opt.returncode == 2
        assert "lane-heavy" in bad_opt.stderr
        for token in FORBIDDEN_HEAVY_TOKENS:
            assert token not in bad_opt.stderr, f"{token!r} in `lane-heavy` error stderr: {bad_opt.stderr!r}"

        # 4. `lane-heavy` wait-expired timeout message.
        ready = root / "holder-ready"
        hold_env = clean_env(home, LANE_HEAVY_DIR=str(slot_dir), LANE_HEAVY_MAX="1")
        holder = subprocess.Popen(
            [str(LANE_HEAVY), "--", sys.executable, "-I", "-B", "-c",
             f"from pathlib import Path; import time; Path({str(ready)!r}).touch(); time.sleep(30)"],
            env=hold_env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        try:
            deadline = time.monotonic() + 10
            while not ready.exists() and time.monotonic() < deadline:
                time.sleep(0.05)
            assert ready.exists(), "slot holder never started"
            timed_out = subprocess.run(
                [str(LANE_HEAVY), "--wait-min", "0", "--", "true"],
                env=hold_env, capture_output=True, text=True, timeout=30,
            )
            assert timed_out.returncode == 75, f"expected EX_TEMPFAIL (75), got {timed_out.returncode}: {timed_out.stderr!r}"
            assert "lane-heavy" in timed_out.stderr, timed_out.stderr
            assert "LANE_HEAVY_WAIT_MIN" in timed_out.stderr, timed_out.stderr
            for token in FORBIDDEN_HEAVY_TOKENS:
                assert token not in timed_out.stderr, f"{token!r} in timeout stderr: {timed_out.stderr!r}"
        finally:
            holder.kill()
            holder.wait()

        # 5. `lane status` heavy summary line.
        status_proc = subprocess.run(
            [str(LANE), "status"],
            env=clean_env(home, LANE_HEAVY_DIR=str(slot_dir)),
            capture_output=True, text=True, timeout=30,
        )
        assert status_proc.returncode == 0, f"stdout={status_proc.stdout!r} stderr={status_proc.stderr!r}"
        assert "lane-heavy" in status_proc.stdout, f"missing lane-heavy summary in `lane status`: {status_proc.stdout!r}"
        for token in FORBIDDEN_HEAVY_TOKENS:
            assert token not in status_proc.stdout, f"{token!r} in `lane status`: {status_proc.stdout!r}"

        # 6. `lane start` load_check texts (normal, unavailable, and ignoring legacy source label).
        load_probe = (
            f"import json, sys; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
            "from mux_lane.starting import load_check; "
            "ok = load_check('demo', False, report={'load': [0.2], 'cores': 8, 'lane_budget': 5, "
            "'lane_budget_source': 'LANE_HEAVY_LANE_BUDGET', 'slots': [], 'max': 2}); "
            "unavail = load_check('demo', False, report={}); "
            "legacy_src = load_check('demo', False, report={'load': [0.2], 'cores': 8, 'lane_budget': 5, "
            "'lane_budget_source': 'HERDR_HEAVY_LANE_BUDGET', 'slots': [], 'max': 2}); "
            "print(json.dumps({'ok': ok, 'unavail': unavail, 'legacy_src': legacy_src}))"
        )
        loaded = subprocess.run(
            [sys.executable, "-I", "-B", "-c", load_probe],
            env=clean_env(home, LANE_HEAVY_DIR=str(slot_dir)),
            capture_output=True, text=True, timeout=30,
        )
        assert loaded.returncode == 0, loaded.stderr
        lines = json.loads(loaded.stdout)
        assert "lane-heavy" in lines["ok"] and "LANE_HEAVY_LANE_BUDGET" in lines["ok"], lines
        assert "lane-heavy" in lines["unavail"], lines
        for key, text in lines.items():
            for token in FORBIDDEN_HEAVY_TOKENS:
                assert token not in text, f"{token!r} in load_check[{key}]: {text!r}"

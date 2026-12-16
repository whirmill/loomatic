#!/usr/bin/env python3
"""check_lane_types.py: missing basedpyright wording (opt-in lsp-python) and fail-closed behavior in CI."""
from __future__ import annotations

import subprocess
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[4]
SCRIPT = ROOT / "tools/mux/tests/check_lane_types.py"


def _run_without_basedpyright(tmp_path: Path, extra_env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
    empty_bin = tmp_path / "empty-bin"
    empty_bin.mkdir(exist_ok=True)
    env = {
        "PATH": str(empty_bin),
        "HOME": str(tmp_path),
        "PYTHONDONTWRITEBYTECODE": "1",
    }
    if extra_env:
        env.update(extra_env)
    return subprocess.run([sys.executable, str(SCRIPT)], cwd=ROOT, env=env, capture_output=True, text=True,
                          check=False, timeout=60)


def test_missing_basedpyright_message_does_not_call_lsp_python_default(tmp_path: Path) -> None:
    # carbon-a #8: nvim / lsp-python became opt-in; a local skip must not claim lsp-python is a default dependency.
    result = _run_without_basedpyright(tmp_path)
    assert result.returncode == 0, result.stdout + result.stderr
    combined = (result.stdout + result.stderr).lower()
    assert "skip" in combined, result.stdout + result.stderr
    assert "default lsp-python" not in combined, result.stdout + result.stderr
    # The pin it names is installer/mise.toml's (the nvim component's npm:basedpyright), not a manifest dependency's.
    pin = tomllib.loads((ROOT / "installer/mise.toml").read_text())["tools"]["npm:basedpyright"]["version"]
    assert f"basedpyright@{pin}" in combined and "--components nvim" in combined, result.stdout + result.stderr


def test_missing_basedpyright_in_ci_does_not_skip_silently(tmp_path: Path) -> None:
    # carbon-a #8: CI must not silently skip lane state-machine type checking when basedpyright is absent.
    result = _run_without_basedpyright(tmp_path, {"CI": "true", "GITHUB_ACTIONS": "true"})
    assert result.returncode != 0, (
        f"check_lane_types.py silently exited 0 in CI without basedpyright: {result.stdout!r} {result.stderr!r}"
    )

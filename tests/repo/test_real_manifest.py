"""The bootstrap dry run of the real manifest: installer/sync.py install plans every default component of
installer/manifest.toml into a temporary home without writing it (stage 7f: scripts/test_script_checks.py's
test_bootstrap_dry_run until then). Hermetic: the test kit's environment, a temporary HOME."""
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
TIMEOUT = 900


def test_bootstrap_dry_run() -> None:
    with tempfile.TemporaryDirectory(prefix="loomatic-real-manifest-") as raw:
        home = Path(raw) / "home"
        command = [sys.executable, str(ROOT / "installer/sync.py"), "install", "--yes", "--skip-dependency-install",
                   "--dry-run", "--home", str(home)]
        result = subprocess.run(command, cwd=ROOT, env=os.environ | {"HOME": str(home)}, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace",
                                timeout=TIMEOUT, check=False)
        if result.returncode:
            pytest.fail(f"{' '.join(command)} exited {result.returncode}:\n{result.stdout}", pytrace=False)

"""The installer suites whose assertions name the real baselines, rerun on the checkout's own trees (#228, stage 17).

The installer's unit runs its suites on a fixture repository (installer/tests/fixture_tree.py), so a change to the
dotfiles, skills, contracts, tools or Pi packages no longer runs it. These suites also assert what the real trees
ship (the harness baselines' models and billing settings, root-only orchestration, the skill selection, the Codex
notifier, ...): pr-gate, which every pull request runs, reruns each of them with LOOMATIC_INSTALLER_TREES=checkout,
where fixture_repo() is the checkout itself. Hermetic as the suites are: temporary homes only.
"""
from __future__ import annotations

import os
import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
TESTS = ROOT / "installer/tests"
# The suites to rerun: the ones whose assertions hold for the real trees and check their content. The installer's
# mechanics (probes, package lists, pins, overlays, profiles) need no rerun: their inputs are the fixture's.
SUITES = ("test_antigravity_bootstrap.py", "test_billing_overrides.py", "test_claude_bootstrap.py",
          "test_codex_config_render.py", "test_codex_daemon.py", "test_codex_integrity_regressions.py",
          "test_harness_lane_marker.py", "test_harness_registry.py", "test_herdr_agent_setup.py",
          "test_herdr_bootstrap.py", "test_orchestration.py", "test_pi_bootstrap.py", "test_rex_agent_setup.py",
          "test_skill_selection.py", "test_worktrunk_bootstrap.py", "test_zsh_bootstrap.py")
TIMEOUT = 600


def test_every_rerun_suite_installs_from_the_switched_repository() -> None:
    # A suite that no longer reads fixture_repo() would rerun on the fixture again, checking nothing real.
    for name in SUITES:
        assert "fixture_repo()" in (TESTS / name).read_text(encoding="utf-8"), name


@pytest.mark.parametrize("suite", SUITES)
def test_the_suite_holds_on_the_real_trees(suite: str) -> None:
    # Its own configuration (installer/pyproject.toml: the engine's, the probes' and the suites' modules).
    command = [sys.executable, "-m", "pytest", "-q", "-p", "no:cacheprovider", f"installer/tests/{suite}"]
    result = subprocess.run(command, cwd=ROOT, env=os.environ | {"LOOMATIC_INSTALLER_TREES": "checkout"},
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                            errors="replace", timeout=TIMEOUT, check=False)
    if result.returncode:
        pytest.fail(f"{suite} fails on the checkout's trees (exit {result.returncode}):\n{result.stdout[-6000:]}",
                    pytrace=False)

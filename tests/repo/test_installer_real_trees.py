"""The installer suites whose assertions name the real baselines, rerun on the checkout's own trees (#228, stage 17).

The installer's unit (tools/installer, Go since #311) runs its suites on a fixture repository
(tools/installer/internal/fixture), so a change to the dotfiles, skills, contracts, tools or Pi packages no longer
runs it. These suites also assert what the real trees ship (the harness baselines' models and billing settings,
root-only orchestration, the skill selection, the Codex notifier, ...): pr-gate, which every pull request runs, reruns
each of them with LOOMATIC_INSTALLER_TREES=checkout, where fixture.FixtureRepo() is the checkout itself. Each is the Go
test file the former Python suite was ported to (the port's mapping), run with `go test -run` on its tests. Hermetic
as the suites are: temporary homes only (the Go test kit). Without the pinned Go on PATH it is skipped, never passing.
"""
from __future__ import annotations

import re
import subprocess
from pathlib import Path

from loomatic_testkit import go_installer
import pytest

ROOT = Path(__file__).resolve().parents[2]
PACKAGES = ROOT / "tools/installer/internal"
# The former Python suite -> the Go test file it was ported to: the suites whose assertions hold for the real trees and
# check their content. The installer's mechanics (probes, package lists, pins, overlays, profiles) need no rerun.
SUITES = {
    "test_antigravity_bootstrap.py": "app/antigravity_test.go",
    "test_billing_overrides.py": "app/billing_test.go",
    "test_claude_bootstrap.py": "app/claude_test.go",
    "test_codex_config_render.py": "codexcfg/render_test.go",
    "test_codex_daemon.py": "app/codex_daemon_test.go",
    "test_codex_integrity_regressions.py": "app/codex_integrity_test.go",
    "test_harness_lane_marker.py": "hconfig/lane_marker_test.go",
    "test_harness_registry.py": "harness/registry_test.go",
    "test_herdr_agent_setup.py": "app/herdr_agents_test.go",
    "test_herdr_bootstrap.py": "app/herdr_bootstrap_test.go",
    "test_orchestration.py": "app/orchestration_test.go",
    "test_pi_bootstrap.py": "app/pi_test.go",
    "test_rex_agent_setup.py": "app/rex_agents_test.go",
    "test_skill_selection.py": "app/skill_selection_test.go",
    "test_worktrunk_bootstrap.py": "app/worktrunk_test.go",
    "test_zsh_bootstrap.py": "app/zsh_ssh_test.go",
}
TEST_FUNCTION = re.compile(r"^func (Test\w+)\(t \*testing\.T\)", re.MULTILINE)
TIMEOUT = 900


def test_every_rerun_suite_installs_from_the_switched_repository() -> None:
    # A suite that no longer reads the fixture repository would rerun on the fixture again, checking nothing real.
    for suite, go_file in SUITES.items():
        text = (PACKAGES / go_file).read_text(encoding="utf-8")
        assert "fixtureRepo(" in text or "FixtureRepo(" in text, (suite, go_file)
        assert TEST_FUNCTION.search(text), (suite, go_file)


@pytest.mark.parametrize("suite", sorted(SUITES))
def test_the_suite_holds_on_the_real_trees(suite: str) -> None:
    toolchain = go_installer.require_go()
    go_file = PACKAGES / SUITES[suite]
    names = TEST_FUNCTION.findall(go_file.read_text(encoding="utf-8"))
    command = [str(toolchain.go), "test", "-count=1", "-run", "^(" + "|".join(names) + ")$",
               "./" + go_file.parent.relative_to(ROOT).as_posix()]
    env = go_installer.go_env(toolchain) | {"LOOMATIC_INSTALLER_TREES": "checkout"}
    result = subprocess.run(command, cwd=ROOT, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, text=True, errors="replace", timeout=TIMEOUT, check=False)
    if result.returncode:
        pytest.fail(f"{suite} ({SUITES[suite]}) fails on the checkout's trees (exit {result.returncode}):\n"
                    f"{result.stdout[-6000:]}", pytrace=False)

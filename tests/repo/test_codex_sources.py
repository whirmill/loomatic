"""The repository's Codex sources hold, checked by the Go installer's Codex diagnostics (#311 cutover: their logic and
its tests are Go, tools/installer/internal/checks/codex*.go; this repository-level test runs their source halves on
the real trees as `installer/sync check NAME`): the rendered AGENTS.md and the baseline (check_codex_agents.py), the
plugin baseline, no global MCP server and the skills' ownership (check_codex_plugins.py --source-only), the selected
workflow skills and the baseline's skill policy (check_codex_skills.py --source-only)."""
from __future__ import annotations

import pytest

from loomatic_testkit import go_installer


@pytest.mark.parametrize(("probe", "passed"), [
    (["check_codex_agents.py"], "[check_codex_agents] Validated root-only Codex instructions and routing policy"),
    (["check_codex_plugins.py", "--source-only"],
     "[check_codex_plugins] Codex plugin checks passed within reported source coverage"),
    (["check_codex_skills.py", "--source-only"],
     "[check_codex_skills] Selected source skills and orchestration contracts passed"),
], ids=["agents", "plugins", "skills"])
def test_the_repository_codex_sources_hold(probe: list[str], passed: str) -> None:
    go_installer.require_go()
    result = go_installer.run("check", *probe, check=False)
    assert (result.returncode, result.stdout.strip(), result.stderr) == (0, passed, "")

#!/usr/bin/env python3
"""Type-check the lane state machines, the lane backend interface and the provider interface with basedpyright.

The lane engine's closed sets of states are enums (tools/mux/lib/mux_lane/kinds.py: Outcome, Submitted,
Delivery), and the functions that branch on them are exhaustive `match` statements ending in
`assert_never`. Both lane backends (backend_herdr.HerdrBackend, a HerdrProvider, and backend_rex.RexBackend, a
RexProvider) implement one Protocol, mux_provider.LaneProvider (mux_lane/backend.py's LaneBackend: the Provider
primitives and a lane's agents; their event streams the provider interface's EventStream): backend.named() stores each
in a dict typed with it, so a backend that drifts from the Protocol (a member missing, a signature or a return
type changed) is a diagnostic there; the in-memory FakeProvider, which the generic lane suites run against, is handed
out as one too. The provider interface (mux_provider.Provider, #211) is held the same way: both
providers (mux_rex/provider.py's RexProvider, mux_herdr/provider.py's HerdrProvider) and the tests' in-memory one
(tests/fakes/fake_provider.py's FakeProvider, so the generic suites' stand-in cannot drift) are handed out as one, and
the generic code that calls it (mux_job/core.py, mux_service/core.py and runner.py) is checked with them. This gate runs basedpyright (standard mode, Python 3.11,
reportMatchNotExhaustive as an error) over the modules that hold and branch on the enums and over the backend
interface, both backends and the calls through it (MODULES), and fails on any diagnostic.

It proves its own reach on every run: a probe module beside them branches on each enum with one member
left out, hands a class lacking LaneBackend's members out as one, and hands both real backends out as
LaneBackend; it does the same with a partial provider and both real providers as Provider. The check fails unless
basedpyright reports exactly the marked probes (one per enum, one for the partial backend, one for the partial
provider) and nothing else. basedpyright comes from installer/mise.toml (npm:basedpyright), with the opt-in
nvim component (CI installs the same pin); the gate names the pinned version and runs the one it finds, saying so when
it differs from the pin. Without basedpyright on PATH
it skips with one SKIP line (exit 0) on a workstation, and fails in CI (CI or GITHUB_ACTIONS set), where a skip
would leave every pull request unchecked.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
LIB = ROOT / "tools/mux/lib"  # with herdr_shared, which the Herdr backend imports
# The modules that define the enums or branch on them exhaustively; the lane backend Protocol, both backends that
# implement it and the engine's calls through it (api.py; events.py, its error factory, and following.py, its streams).
# The provider interface (mux_provider.py's Provider), both providers, the cores of mux-job and mux-service, the
# generic tools that call it most, and the lane guard (mux_lane/guard.py, the pane-state hook's handler) (mux_heavy.py
# and mux_notify.py, which call it too, are not typed clean yet); the in-memory FakeProvider (FAKES) is checked through
# the probe.
MODULES = ("mux_lane/kinds.py", "mux_lane/engine.py", "mux_lane/waiting.py", "mux_lane/ledger.py",
           "mux_lane/backend.py", "mux_lane/backend_herdr.py", "mux_lane/backend_rex.py", "mux_lane/api.py",
           "mux_lane/events.py", "mux_lane/following.py", "mux_provider.py", "mux_rex/provider.py",
           "mux_herdr/provider.py", "mux_job/core.py", "mux_lane/guard.py", "mux_service/core.py",
           "mux_service/runner.py")
FAKES = ROOT / "tools/mux/tests/fakes"  # fake_provider.py
PROBE = '''from __future__ import annotations

from typing import assert_never

from mux_lane.backend import LaneBackend
from mux_lane.backend_herdr import HerdrBackend
from mux_lane.backend_rex import RexBackend
from mux_lane.kinds import Delivery, Outcome, Submitted
from fake_provider import FakeProvider
from mux_herdr.provider import HerdrProvider
from mux_provider import Provider
from mux_rex.provider import RexProvider


def outcome(kind: Outcome) -> int:
    match kind:
        case (Outcome.RESULT | Outcome.CHECKPOINT | Outcome.BLOCKED | Outcome.GONE | Outcome.FAILED
              | Outcome.SETTLED | Outcome.QUIET | Outcome.IDLE_ON_JOB | Outcome.IDLE | Outcome.WORKING):
            return 1
        case _:
            assert_never(kind)  # probe: Outcome.ERROR is not handled


def submitted(value: Submitted) -> int:
    match value:
        case Submitted.WORKING | Submitted.BLOCKED | Submitted.EXITED:
            return 1
        case _:
            assert_never(value)  # probe: Submitted.UNCONFIRMED is not handled


def delivery(state: Delivery) -> int:
    match state:
        case Delivery.NONE | Delivery.PREDATES_ACK | Delivery.UNACKED:
            return 1
        case _:
            assert_never(state)  # probe: Delivery.ACKED is not handled


class Partial:
    name = "partial"
    label = "Partial"

    def own_pane(self) -> dict:
        return {}


def partial() -> LaneBackend:
    return Partial()  # probe: Partial lacks LaneBackend's members


def backends() -> tuple[LaneBackend, LaneBackend, LaneBackend]:
    return HerdrBackend(), RexBackend(), FakeProvider()  # both backends and the fake are LaneBackends: no diagnostic


class PartialProvider:
    name = "partial"
    label = "Partial"

    def own_ids(self) -> dict:
        return {}


def partial_provider() -> Provider:
    return PartialProvider()  # probe: PartialProvider lacks Provider's members


def providers() -> tuple[Provider, Provider, Provider]:
    return HerdrProvider(), RexProvider(), FakeProvider()  # all three are Providers: no diagnostic
'''
PROBE_NAME = "lane_types_probe.py"


def pinned() -> str:
    """The basedpyright version installer/mise.toml pins (npm:basedpyright, one of the nvim component's packages)."""
    tool = tomllib.loads((ROOT / "installer/mise.toml").read_text())["tools"]["npm:basedpyright"]
    return str(tool["version"] if isinstance(tool, dict) else tool)


def run(basedpyright: str, probe_dir: Path) -> list[dict]:
    """basedpyright's diagnostics over MODULES and the probe, from its JSON report."""
    files = [str(LIB / module) for module in MODULES] + [str(probe_dir / PROBE_NAME)]
    config = {"typeCheckingMode": "standard", "pythonVersion": "3.11", "reportMatchNotExhaustive": "error",
              "extraPaths": [str(LIB), str(FAKES)], "include": files}
    (probe_dir / "pyrightconfig.json").write_text(json.dumps(config))
    # English messages whatever the locale (basedpyright localizes them).
    env = {**os.environ, "LC_ALL": "C.UTF-8", "LANG": "C.UTF-8"}
    result = subprocess.run([basedpyright, "-p", str(probe_dir / "pyrightconfig.json"), "--outputjson"],
                            capture_output=True, text=True, timeout=600, cwd=probe_dir, env=env)
    try:
        report = json.loads(result.stdout)
    except json.JSONDecodeError:
        raise SystemExit(f"[check_lane_types] basedpyright gave no JSON report (exit {result.returncode}): "
                         f"{(result.stderr or result.stdout).strip()[-500:]}") from None
    if report.get("summary", {}).get("filesAnalyzed", 0) < len(files):
        raise SystemExit(f"[check_lane_types] basedpyright analyzed {report.get('summary', {}).get('filesAnalyzed')} "
                         f"of {len(files)} files")
    return list(report.get("generalDiagnostics") or [])


def in_ci() -> bool:
    """A CI runner: CI or GITHUB_ACTIONS set to anything but empty, 0 or false."""
    return any(os.environ.get(key, "").strip().lower() not in ("", "0", "false") for key in ("CI", "GITHUB_ACTIONS"))


def main() -> int:
    basedpyright = shutil.which("basedpyright")
    pin = pinned()
    if basedpyright is None:
        missing = ("basedpyright is not on PATH, the lane state machines and the lane backend interface were not "
                   "type-checked")
        if in_ci():
            # CI is where every pull request is checked: a silent skip there would check none.
            print(f"[check_lane_types] FAILED: {missing}; CI installs basedpyright@{pin} "
                  "(npm, .github/workflows/_python-unit.yml)", file=sys.stderr)
            return 1
        # A workstation (or a stripped PATH) without it skips with one note, never failing the local gate.
        print(f"[check_lane_types] SKIP: {missing}; it comes with the opt-in nvim component (basedpyright@{pin}, "
              "npm:basedpyright in installer/mise.toml): `python3 installer/sync.py install --yes --components nvim` "
              "of the Loomatic bootstrap")
        return 0
    version = subprocess.run([basedpyright, "--version"], capture_output=True, text=True, timeout=60).stdout.split()
    found = version[1] if len(version) > 1 else "unknown"
    note = "" if found == pin else f" (pinned {pin})"
    print(f"[check_lane_types] basedpyright {found}{note} over {', '.join(MODULES)}")
    with tempfile.TemporaryDirectory(prefix="lane-types-") as raw:
        probe_dir = Path(raw)
        (probe_dir / PROBE_NAME).write_text(PROBE)
        diagnostics = run(basedpyright, probe_dir)
    probes = [item for item in diagnostics if Path(item.get("file", "")).name == PROBE_NAME]
    real = [item for item in diagnostics if item not in probes]
    for item in real:
        start = item.get("range", {}).get("start", {})
        path = Path(item.get("file", "?"))
        shown = path.relative_to(ROOT) if path.is_relative_to(ROOT) else path
        print(f"{shown}:{start.get('line', 0) + 1}:{start.get('character', 0) + 1}: "
              f"{item.get('severity')} {item.get('rule', '')}: {item.get('message', '').splitlines()[0]}")
    probe_lines = sorted(item.get("range", {}).get("start", {}).get("line", -1) + 1 for item in probes)
    expected = [number for number, line in enumerate(PROBE.splitlines(), 1) if "# probe:" in line]
    if probe_lines != expected or any(item.get("severity") != "error" for item in probes):
        print(f"[check_lane_types] FAILED: the probes must be errors on lines {expected}, got "
              f"{[(item.get('rule'), item.get('range', {}).get('start', {}).get('line', -1) + 1) for item in probes]}: "
              "the check no longer proves exhaustiveness and the backend interface", file=sys.stderr)
        return 1
    if real:
        print(f"[check_lane_types] FAILED: {len(real)} diagnostic(s) in the lane state and backend modules",
              file=sys.stderr)
        return 1
    print(f"[check_lane_types] OK: no diagnostics; the {len(expected)} probes (non-exhaustive matches, a partial "
          "lane backend, a partial provider) were caught")
    return 0


if __name__ == "__main__":
    sys.exit(main())

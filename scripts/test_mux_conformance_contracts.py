#!/usr/bin/env python3
"""Conformance tests for the typed backend interfaces, capability table parity and tool seams (issue #1).

Checks derived from issue #1 and docs/mux.md:
- Both lane backends satisfy the LaneBackend Protocol (and their streams EventStream), verified structurally
  and via basedpyright (scripts/check_lane_types.py), including detecting a class missing a Protocol member.
- mux_shared.Capability and mux_shared.CAPABILITIES match docs/mux.md's "Capability differences" table row by
  row (flag, row heading, Rex yes/no, Herdr yes/no), and every backend object exposes the matching capabilities.
- mux_shared.require_capability exits 69 (EX_UNAVAILABLE) with the gap text when a backend lacks a capability
  and returns quietly when it has it.
- mux_shared.SEAMS and seam_env stay aligned with mux_dispatch.core.TOOLS and RECORD_DIRS.
"""
from __future__ import annotations

import importlib.machinery
import importlib.util
import inspect
import io
import os
import re
import shutil
import sys
import tempfile
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from typing import Any, Protocol

import pytest

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
MUX_LIB = ROOT / "mux/lib"
HERDR_LIB = ROOT / "herdr/lib"
SCRIPTS = ROOT / "scripts"
for _entry in (MUX_LIB, HERDR_LIB, SCRIPTS):
    if str(_entry) not in sys.path:
        sys.path.insert(0, str(_entry))

import check_lane_types  # noqa: E402
import gate_python  # noqa: E402
import mux_layout_plan  # noqa: E402
from mux_dispatch import core as dispatch_core  # noqa: E402
from mux_herdr import job as herdr_job  # noqa: E402
from mux_lane import backend as lane_backend  # noqa: E402
from mux_lane.backend import EventStream, LaneBackend  # noqa: E402
from mux_lane.backend_herdr import HerdrBackend, HerdrStream  # noqa: E402
from mux_lane.backend_rex import RexStream  # noqa: E402
from mux_rex import job as rex_job  # noqa: E402
from mux_rex import layout as rex_layout  # noqa: E402
from mux_rex import service as rex_service  # noqa: E402
from mux_shared import (  # noqa: E402
    BACKEND_LABELS,
    BACKEND_NAMES,
    CAPABILITIES,
    EX_UNAVAILABLE,
    SEAMS,
    SELECT_ENV,
    Capability,
    backend_capabilities,
    capability_gap,
    has_capability,
    require_capability,
    seam,
    seam_env,
)

DOCS_MUX = ROOT / "docs/mux.md"


def _load_script_module(name: str, path: Path) -> Any:
    """Load an executable Python tool script without writing bytecode."""
    loaded = sys.modules.get(name)
    if loaded is not None:
        return loaded
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    assert spec is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    loader.exec_module(module)
    return module


def _protocol_members(proto: type[Protocol]) -> tuple[set[str], set[str]]:
    """(attribute names, method names) declared directly on a typing.Protocol."""
    attrs = set(getattr(proto, "__annotations__", {}).keys())
    methods = {
        name for name, value in proto.__dict__.items()
        if callable(value) and (name in ("__enter__", "__exit__") or not name.startswith("_"))
    }
    return attrs, methods


def _parse_docs_capability_table() -> list[dict[str, str]]:
    """Parse docs/mux.md's '### Capability differences' markdown table."""
    lines = DOCS_MUX.read_text(encoding="utf-8").splitlines()
    heading = "### Capability differences"
    start = next((idx for idx, line in enumerate(lines) if line.strip() == heading), None)
    assert start is not None, f"{heading!r} section not found in {DOCS_MUX}"

    table_lines: list[str] = []
    for line in lines[start + 1:]:
        stripped = line.strip()
        if stripped.startswith("#"):
            break
        if stripped.startswith("|"):
            table_lines.append(stripped)
        elif table_lines:
            break

    assert len(table_lines) >= 3, f"expected markdown table under {heading!r}"
    headers = [cell.strip() for cell in table_lines[0].strip("|").split("|")]
    assert headers[:4] == ["Capability", "Flag", "Rex", "Herdr"], f"unexpected table headers: {headers}"

    rows: list[dict[str, str]] = []
    for raw in table_lines[2:]:
        cells = [cell.strip() for cell in raw.strip("|").split("|")]
        assert len(cells) >= 4, f"malformed capability row: {raw!r}"
        rows.append({
            "capability": cells[0],
            "flag_cell": cells[1],
            "rex": cells[2],
            "herdr": cells[3],
        })
    return rows


# ---------------------------------------------------------------------------
# LaneBackend, EventStream and LayoutBackend Protocol conformance
# ---------------------------------------------------------------------------

@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_lane_backend_satisfies_protocol_structurally(backend: str) -> None:
    instance = lane_backend.named(backend)
    assert instance.name == backend
    assert instance.label == BACKEND_LABELS[backend]
    assert instance.capabilities == CAPABILITIES[backend]
    assert isinstance(instance.unresponsive, str) and instance.unresponsive
    assert isinstance(instance.restores_identity, bool)

    attrs, methods = _protocol_members(LaneBackend)
    assert attrs and methods, "LaneBackend must declare attributes and methods"
    for attr in sorted(attrs):
        assert hasattr(instance, attr), f"{backend} backend missing LaneBackend attribute {attr!r}"
    for method in sorted(methods):
        member = getattr(instance, method, None)
        assert callable(member), f"{backend} backend missing callable LaneBackend method {method!r}"
        proto_sig = inspect.signature(getattr(LaneBackend, method))
        impl_sig = inspect.signature(member)
        # Drop `self` from the Protocol unbound function signature.
        proto_params = list(proto_sig.parameters.values())[1:]
        impl_params = list(impl_sig.parameters.values())
        proto_required = [
            p.name for p in proto_params
            if p.default is inspect.Parameter.empty and p.kind not in (
                inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD
            )
        ]
        impl_required = [
            p.name for p in impl_params
            if p.default is inspect.Parameter.empty and p.kind not in (
                inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD
            )
        ]
        assert len(impl_required) <= len(proto_required), (
            f"{backend}.{method} requires more arguments ({impl_required}) than LaneBackend ({proto_required})"
        )


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_lane_backend_using_switches_current(backend: str) -> None:
    with lane_backend.using(backend):
        assert lane_backend.current_name() == backend
        assert lane_backend.current() is lane_backend.named(backend)


@pytest.mark.parametrize("stream_cls", [HerdrStream, RexStream], ids=["herdr", "rex"])
def test_event_stream_satisfies_protocol(stream_cls: type[Any]) -> None:
    _, methods = _protocol_members(EventStream)
    assert methods == {"__enter__", "__exit__", "next", "wake_on"}
    for method in sorted(methods):
        assert callable(getattr(stream_cls, method, None)), f"{stream_cls.__name__} missing EventStream.{method}"


def test_layout_adapters_satisfy_layout_backend_protocol() -> None:
    herdr_layout_mod = _load_script_module("_conformance_herdr_layout", ROOT / "herdr/bin/herdr-layout")
    attrs, methods = _protocol_members(mux_layout_plan.LayoutBackend)
    assert attrs and methods
    for name, cls in (("herdr", herdr_layout_mod.HerdrLayout), ("rex", rex_layout.RexLayout)):
        for attr in sorted(attrs):
            assert hasattr(cls, attr), f"{name} adapter {cls.__name__} missing LayoutBackend attribute {attr!r}"
        for method in sorted(methods):
            assert callable(getattr(cls, method, None)), f"{name} adapter {cls.__name__} missing {method!r}"


def test_missing_lane_backend_member_is_detected_structurally() -> None:
    """Dropping a single member from a complete backend class is detected against LaneBackend."""
    attrs, methods = _protocol_members(LaneBackend)
    required = attrs | methods

    class Incomplete(HerdrBackend):
        pass

    # Verify the full class passes, and removing a member is caught.
    present_full = {m for m in required if hasattr(Incomplete, m)}
    assert present_full == required

    # Simulate a backend lacking `close_pane`.
    attrs_dict = {m: getattr(HerdrBackend, m) for m in required if m != "close_pane"}
    stripped = type("StrippedBackend", (), attrs_dict)
    missing = required - {m for m in required if hasattr(stripped, m)}
    assert missing == {"close_pane"}


def test_basedpyright_enforces_lane_backend_protocol_and_rejects_missing_member() -> None:
    basedpyright = shutil.which("basedpyright")
    if basedpyright is None:
        if check_lane_types.in_ci():
            pytest.fail("basedpyright must be installed in CI to enforce LaneBackend")
        pytest.skip("basedpyright is not on PATH on this workstation")

    # 1. The real gate passes on the branch head.
    assert check_lane_types.main() == 0

    # 2. Both real backends satisfy LaneBackend with zero diagnostics, while a backend missing a single
    #    Protocol member (`close_pane`) is rejected as a type error.
    probe = """from __future__ import annotations
from mux_lane.backend import EventStream, LaneBackend
from mux_lane.backend_herdr import HerdrBackend, HerdrStream
from mux_lane.backend_rex import RexBackend, RexStream

def real_backends() -> tuple[LaneBackend, LaneBackend]:
    return HerdrBackend(), RexBackend()

def real_streams(h: HerdrStream, r: RexStream) -> tuple[EventStream, EventStream]:
    return h, r

class MissingClosePane:
    name: str = "broken"
    label: str = "Broken"
    unresponsive: str = "timeout"
    restores_identity: bool = False
    capabilities = HerdrBackend.capabilities
    own_pane = HerdrBackend.own_pane
    own_pane_env = HerdrBackend.own_pane_env
    panes = HerdrBackend.panes
    look = HerdrBackend.look
    restore_identity = HerdrBackend.restore_identity
    agent_name = HerdrBackend.agent_name
    named_agent = HerdrBackend.named_agent
    wait_state = HerdrBackend.wait_state
    submit = HerdrBackend.submit
    screen_lines = HerdrBackend.screen_lines
    screen_text = HerdrBackend.screen_text
    send_keys = HerdrBackend.send_keys
    shell_pid = HerdrBackend.shell_pid
    open_lane = HerdrBackend.open_lane
    start_agent = HerdrBackend.start_agent
    notify = HerdrBackend.notify
    events_unavailable = HerdrBackend.events_unavailable
    check_events = HerdrBackend.check_events
    subscribe = HerdrBackend.subscribe

def broken() -> LaneBackend:
    return MissingClosePane()  # expect error: missing close_pane
"""
    with tempfile.TemporaryDirectory(prefix="conformance-types-") as raw:
        probe_dir = Path(raw)
        (probe_dir / check_lane_types.PROBE_NAME).write_text(probe, encoding="utf-8")
        diagnostics = check_lane_types.run(basedpyright, probe_dir)

    probe_diags = [d for d in diagnostics if Path(d.get("file", "")).name == check_lane_types.PROBE_NAME]
    other_diags = [d for d in diagnostics if d not in probe_diags]
    assert not other_diags, f"unexpected diagnostics in lane modules: {other_diags}"
    expected_line = next(n for n, line in enumerate(probe.splitlines(), 1) if "# expect error:" in line)
    probe_lines = [d.get("range", {}).get("start", {}).get("line", -1) + 1 for d in probe_diags]
    assert probe_lines == [expected_line], f"expected error only on line {expected_line}, got {probe_diags}"
    assert "close_pane" in probe_diags[0].get("message", ""), probe_diags[0]


# ---------------------------------------------------------------------------
# Capability table parity (docs/mux.md <-> mux_shared)
# ---------------------------------------------------------------------------

def test_capabilities_enum_matches_docs_mux_table_row_by_row() -> None:
    rows = _parse_docs_capability_table()
    enum_members = list(Capability)
    assert len(rows) == len(enum_members), (
        f"docs/mux.md has {len(rows)} capability rows, Capability enum has {len(enum_members)}"
    )

    for row, cap in zip(rows, enum_members):
        flag_match = re.fullmatch(r"`([a-z0-9-]+)`", row["flag_cell"])
        assert flag_match is not None, f"Flag column must be backtick-wrapped kebab-case, got {row['flag_cell']!r}"
        assert cap.flag == flag_match.group(1), f"flag mismatch: docs={flag_match.group(1)!r} code={cap.flag!r}"
        assert row["capability"].startswith(cap.row), (
            f"Capability.{cap.name}.row ({cap.row!r}) does not match docs cell ({row['capability']!r})"
        )
        assert cap.gap.strip(), f"Capability.{cap.name}.gap must be non-empty"


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_backend_capabilities_match_docs_mux_yes_no_cells(backend: str) -> None:
    rows = _parse_docs_capability_table()
    by_flag = {cap.flag: cap for cap in Capability}

    expected_caps: set[Capability] = set()
    for row in rows:
        flag = row["flag_cell"].strip("`")
        cap = by_flag[flag]
        cell = row[backend]
        match = re.match(r"^(yes|no)(?:$|[:\s(])", cell)
        assert match is not None, f"docs/mux.md {backend!r} cell for {flag!r} must start with 'yes' or 'no': {cell!r}"
        doc_has = match.group(1) == "yes"
        assert has_capability(backend, cap) is doc_has, (
            f"disagreement on {backend}/{flag}: docs says {doc_has}, has_capability says {has_capability(backend, cap)}"
        )
        if doc_has:
            expected_caps.add(cap)

    assert CAPABILITIES[backend] == frozenset(expected_caps)
    assert backend_capabilities(backend) == frozenset(expected_caps)


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_all_tool_backends_expose_matching_capabilities(backend: str) -> None:
    expected = CAPABILITIES[backend]
    assert lane_backend.named(backend).capabilities == expected

    job_backend = herdr_job.Herdr() if backend == "herdr" else rex_job.Rex()
    assert job_backend.capabilities == expected

    herdr_service_mod = _load_script_module("_conformance_herdr_service", ROOT / "herdr/bin/herdr-service")
    service_backend = herdr_service_mod.Herdr() if backend == "herdr" else rex_service.Rex()
    assert service_backend.capabilities == expected


@pytest.mark.parametrize("backend", BACKEND_NAMES)
@pytest.mark.parametrize("cap", list(Capability), ids=lambda c: c.flag)
def test_require_capability_exits_69_with_gap_text_when_missing(backend: str, cap: Capability) -> None:
    out, err = io.StringIO(), io.StringIO()
    if has_capability(backend, cap):
        with redirect_stdout(out), redirect_stderr(err):
            result = require_capability(backend, cap, "mux-test sub", prog="mux-test")
        assert result is None
        assert out.getvalue() == ""
        assert err.getvalue() == ""
    else:
        with redirect_stdout(out), redirect_stderr(err), pytest.raises(SystemExit) as raised:
            require_capability(backend, cap, "mux-test sub", prog="mux-test")
        assert raised.value.code == EX_UNAVAILABLE == 69
        assert out.getvalue() == ""
        stderr = err.getvalue()
        expected_gap = capability_gap(backend, cap, "mux-test sub")
        assert expected_gap in stderr
        assert f"mux-test: {expected_gap}" in stderr
        assert cap.flag in stderr
        assert cap.gap in stderr
        assert BACKEND_LABELS[backend] in stderr
        assert "docs/mux.md" in stderr
        assert "nothing was changed (not a lane result)" in stderr


def test_unknown_backend_raises_key_error_on_capability_lookup() -> None:
    with pytest.raises(KeyError):
        backend_capabilities("tmux")
    with pytest.raises(KeyError):
        has_capability("tmux", Capability.PANE_STATE_HOOK)


# ---------------------------------------------------------------------------
# Seams and dispatcher alignment
# ---------------------------------------------------------------------------

def test_seams_align_with_dispatch_tools_and_record_dirs() -> None:
    assert set(SEAMS) == {"lane", "mux-job", "mux-service", "mux-layout"}
    for tool, per_backend in SEAMS.items():
        assert tool in dispatch_core.TOOLS, f"seam tool {tool!r} missing from mux_dispatch.core.TOOLS"
        assert set(per_backend) == set(BACKEND_NAMES)
        if tool in dispatch_core.RECORD_DIRS:
            for backend in BACKEND_NAMES:
                assert per_backend[backend].records == dispatch_core.RECORD_DIRS[tool][backend]


@pytest.mark.parametrize("tool", sorted(SEAMS))
@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_seam_env_isolates_backend_and_sets_cli_vars(tool: str, backend: str, tmp_path: Path) -> None:
    other = next(b for b in BACKEND_NAMES if b != backend)
    bin_dir = tmp_path / "fakes"
    cmd_dir = tmp_path / "commands"
    base_path = gate_python.system_path()
    base_env: dict[str, str] = {"PATH": base_path, "KEEP_ME": "yes"}
    for var in seam(tool, other).pane_env:
        base_env[var] = "stale-other-pane"

    built = seam_env(tool, backend, bin_dir, base_env, commands_dir=cmd_dir)
    assert built[SELECT_ENV] == backend
    assert built["KEEP_ME"] == "yes"
    path_parts = built["PATH"].split(os.pathsep)
    assert path_parts[:2] == [str(bin_dir), str(cmd_dir)]
    assert path_parts[2:] == base_path.split(os.pathsep)
    for var in seam(tool, other).pane_env:
        assert var not in built, f"seam_env({tool!r}, {backend!r}) left other backend pane var {var!r}"
    spec = seam(tool, backend)
    for var in spec.cli_env:
        assert built[var] == str(bin_dir / spec.cli)

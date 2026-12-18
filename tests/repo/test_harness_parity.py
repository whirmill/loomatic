"""The installer's harness registry and mux's per-kind tables agree (#239, stage 15; owner decision HR-2).

tools/mux keeps its own tables (it never imports the installer: `uses = []`, and it runs from ~/.local/lib/mux), so a
harness added on one side only would install without a lane kind, or start lanes the installer never configures.
mux's tables are read from their source (ast, literal keys and labels only), never imported: no mux code runs here."""
from __future__ import annotations

import ast
from pathlib import Path

from harness.registry import HARNESSES

ROOT = Path(__file__).resolve().parents[2]
MUX = ROOT / "tools/mux/lib"
KINDS = {harness.lane_kind for harness in HARNESSES}
LABELS = {harness.lane_kind: harness.label for harness in HARNESSES}


def table(relative: str, name: str) -> ast.Dict:
    """The dict literal assigned to module-level `name` in tools/mux/lib/<relative>."""
    tree = ast.parse((MUX / relative).read_text(encoding="utf-8"), relative)
    for node in tree.body:
        targets = node.targets if isinstance(node, ast.Assign) else [node.target] if isinstance(node, ast.AnnAssign) \
            else []
        if any(isinstance(target, ast.Name) and target.id == name for target in targets):
            assert isinstance(node.value, ast.Dict), f"{relative} {name} is no dict literal"
            assert all(key is not None for key in node.value.keys), f"{relative} {name} unpacks another dict"
            return node.value
    raise AssertionError(f"{relative} has no module-level {name}")


def keys(relative: str, name: str) -> set[str]:
    return {ast.literal_eval(key) for key in table(relative, name).keys if key is not None}


def test_every_lane_kind_is_a_registry_harness_and_back() -> None:
    for relative, name in (("mux_lane/config.py", "ACCESS"), ("mux_lane/sessions.py", "RESUME_ARGS"),
                           ("mux_notify.py", "HARNESSES")):
        assert keys(relative, name) == KINDS, (relative, name)


def test_the_partial_kind_tables_name_registry_harnesses_only() -> None:
    # A table of the kinds that need something (a trust prompt, lane environment): a subset, never a new kind.
    for relative, name in (("mux_lane/trust.py", "HARNESSES"), ("mux_lane/config.py", "LANE_ENV")):
        assert keys(relative, name) <= KINDS, (relative, name)


def test_the_labels_agree() -> None:
    # The trust prompt's labels are the installer's; the notifier names the product (Claude Code) by the same word.
    trust = table("mux_lane/trust.py", "HARNESSES")
    for key, value in zip(trust.keys, trust.values):
        assert key is not None and isinstance(value, ast.Call), "trust.HARNESSES holds Harness(label, ...) entries"
        assert ast.literal_eval(value.args[0]) == LABELS[ast.literal_eval(key)]
    notify = table("mux_notify.py", "HARNESSES")
    for key, value in zip(notify.keys, notify.values):
        assert key is not None
        assert ast.literal_eval(value).split()[0] == LABELS[ast.literal_eval(key)]


def test_antigravity_is_agy_to_mux() -> None:
    # Owner decision HR-4: the installer key stays antigravity, mux's kind agy.
    assert {harness.key: harness.lane_kind for harness in HARNESSES}["antigravity"] == "agy"

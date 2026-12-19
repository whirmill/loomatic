"""The installer's harness registry (tools/installer/internal/harness, read through `installer/sync __tables`) and
loomux's per-kind tables agree (#239, stage 15; owner decision HR-2).

tools/loomux keeps its own tables (it never imports the installer: `uses = []`, and it runs as the installed loomux
binary), so a harness added on one side only would install without a lane kind, or start lanes the installer never
configures. loomux's tables are read from their Go source (the composite literal of a package-level map variable: its
literal keys and their first string), never built or run here. (Before the loomux switchover, #310, the same tables
were mux's Python ones, read with ast: mux_lane/config.py ACCESS and LANE_ENV, mux_lane/sessions.py RESUME_ARGS,
mux_lane/trust.py HARNESSES and mux_notify.py HARNESSES.)"""
from __future__ import annotations

import re
from pathlib import Path

from loomatic_testkit import go_installer

ROOT = Path(__file__).resolve().parents[2]
LOOMUX = ROOT / "tools/loomux/internal"
HARNESSES = go_installer.tables()["harnesses"]
KINDS = {harness["lane_kind"] for harness in HARNESSES}
LABELS = {harness["lane_kind"]: harness["label"] for harness in HARNESSES}
STRING = re.compile(r'"((?:[^"\\]|\\.)*)"')


def table(relative: str, name: str) -> dict[str, str]:
    """Each literal key of the map literal assigned to package-level `name` in tools/loomux/internal/<relative>, with
    the text of its value (what follows its colon at the map's top level, up to its comma)."""
    text = (LOOMUX / relative).read_text(encoding="utf-8")
    # `var name = map[...]...{` or, inside a `var (...)` block, `\tname = map[...]...{`.
    match = re.search(rf"^(?:var |\t){re.escape(name)}\s*=\s*map\[string\][^{{\n]*\{{", text, re.MULTILINE)
    assert match, f"{relative} has no package-level map literal {name}"
    entries: dict[str, str] = {}
    depth, index, key, start = 1, match.end(), None, match.end()
    while depth:
        char = text[index]
        if char == '"':
            end = STRING.match(text, index).end()
            if depth == 1 and key is None and text[end:].lstrip().startswith(":"):
                key = STRING.match(text, index).group(1)
                start = text.index(":", end) + 1
            index = end
            continue
        if char == "`":
            index = text.index("`", index + 1) + 1
            continue
        if char in "{([":
            depth += 1
        elif char in "})]":
            depth -= 1
        if (char == "," and depth == 1) or depth == 0:
            if key is not None:
                entries[key] = text[start:index].strip()
            key = None
            if depth == 1:
                start = index + 1
        index += 1
    assert entries or "{}" in text[match.end() - 1:match.end() + 1], f"{relative} {name} has no literal key"
    return entries


def first_string(value: str) -> str:
    found = STRING.search(value)
    assert found, value
    return found.group(1)


def test_every_lane_kind_is_a_registry_harness_and_back() -> None:
    for relative, name in (("lane/config.go", "Access"), ("lane/sessions.go", "ResumeArgs"),
                           ("notify/config.go", "harnesses")):
        assert set(table(relative, name)) == KINDS, (relative, name)


def test_the_partial_kind_tables_name_registry_harnesses_only() -> None:
    # A table of the kinds that need something (a trust prompt, lane environment): a subset, never a new kind.
    for relative, name in (("lane/trust.go", "Harnesses"), ("lane/config.go", "LaneEnvByKind")):
        found = table(relative, name)
        assert found and set(found) <= KINDS, (relative, name)


def test_the_labels_agree() -> None:
    # The trust prompt's labels are the installer's; the notifier names the product (Claude Code) by the same word.
    for key, value in table("lane/trust.go", "Harnesses").items():
        assert value.startswith("{"), "trust.Harnesses holds Harness{label, ...} entries"
        assert first_string(value) == LABELS[key]
    for key, value in table("notify/config.go", "harnesses").items():
        assert first_string(value).split()[0] == LABELS[key]


def test_the_table_reader_reads_keys_and_values_at_the_top_level(tmp_path: Path, monkeypatch) -> None:
    # Nested literals, strings with braces or commas and raw strings do not end an entry early.
    (tmp_path / "x").mkdir()
    (tmp_path / "x/x.go").write_text(
        'package x\n\nvar Demo = map[string][][2]string{\n\t"a": {{"K", "v,}"}, {"L", `r{`}},\n\t"b": {},\n}\n'
        'var (\n\tOther = map[string]string{"c": "C d", "e": "E"}\n)\n', encoding="utf-8")
    monkeypatch.setattr(f"{__name__}.LOOMUX", tmp_path)
    assert table("x/x.go", "Demo") == {"a": '{{"K", "v,}"}, {"L", `r{`}}', "b": "{}"}
    assert table("x/x.go", "Other") == {"c": '"C d"', "e": '"E"'}


def test_antigravity_is_agy_to_loomux() -> None:
    # Owner decision HR-4: the installer key stays antigravity, loomux's kind agy.
    assert {harness["key"]: harness["lane_kind"] for harness in HARNESSES}["antigravity"] == "agy"

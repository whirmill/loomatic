#!/usr/bin/env python3
"""Regressions for ownership-safe cleanup of managed Codex skills."""
from __future__ import annotations

import contextlib
import io
import json
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

from bootstrap import BootstrapApp
from bootstrap_app.codex import managed_receipt_names
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())


# Managed skill receipts: a malformed one must never widen what cleanup may delete.
MALFORMED_PAYLOADS: tuple[object, ...] = (
    None, [], "managed_skill_dirs", 1, True, ["managed_skill_dirs"],
    {}, {"managed_skill_dirs": None}, {"managed_skill_dirs": "stale-skill"},
    {"managed_skill_dirs": {"stale-skill": True}}, {"managed_skill_dirs": 7},
)


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def write_receipt(path: Path, text: str | bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    if isinstance(text, bytes):
        path.write_bytes(text)
    else:
        path.write_text(text)


def check_reader() -> None:
    ensure(managed_receipt_names(None) == set(), "null top level must read as no receipt")
    for payload in MALFORMED_PAYLOADS:
        ensure(managed_receipt_names(payload) == set(), f"malformed receipt {payload!r} produced names")
    hostile = ["", ".", "..", "a/b", "../outside", "/abs", "nested\\x", "a\0b", None, 3, ["x"], {"n": 1}, False]
    names = managed_receipt_names({"managed_skill_dirs": [*hostile, "stale-skill", "with.dot", "x-y_z"]})
    ensure(names == {"stale-skill", "with.dot", "x-y_z"}, f"invalid entries survived or valid ones dropped: {names}")
    ensure("/" not in "".join(names) and not any(name in ("", ".", "..") for name in names), "unsafe name kept")
    # Entries are never repaired: a trailing slash is dropped, never stripped into "stale-skill", and a
    # leading space is kept verbatim as its own literal name rather than trimmed into a different one.
    ensure(managed_receipt_names({"managed_skill_dirs": ["stale-skill/"]}) == set(),
           "a trailing-slash entry was normalized into a valid name")
    ensure(managed_receipt_names({"managed_skill_dirs": [" stale-skill"]}) == {" stale-skill"},
           "a leading-space entry was trimmed into a different name")


def app_for(home: Path, *, dry_run: bool = False) -> BootstrapApp:
    return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)


def check_load_from_file(root: Path) -> None:
    app = app_for(root)
    state = root / "receipt.json"
    texts: list[str | bytes] = ["", "{", "null", "[]", '"x"', "[" * 100000, b"\xff\xfe{}"]
    # Oversized integer literals raise a plain ValueError past the interpreter's digit limit. The limit is only
    # read here, never changed, so other tests keep their process-wide setting; a disabled limit (0) skips them.
    digit_limit = sys.get_int_max_str_digits()
    if digit_limit:
        huge = "1" * (digit_limit + 1)
        texts += [f'{{"managed_skill_dirs": ["ok"], "junk": {huge}}}',
                  f'{{"managed_skill_dirs": [{huge}, "ok"]}}']
    for text in texts:
        write_receipt(state, text)
        ensure(app.load_managed_codex_skills(state) == set(), f"unreadable receipt {str(text)[:20]!r} produced names")
    write_receipt(state, json.dumps({"managed_skill_dirs": ["ok", "../escape", ""]}))
    ensure(app.load_managed_codex_skills(state) == {"ok"}, "file reader kept an unsafe entry")


def consumer_fixture(home: Path, base: Path) -> dict[str, Path]:
    """Stale targets for one consumer: valid children, a leaf symlink to outside, and sentinels."""
    outside = home / "outside-tree"
    (outside / "keep").mkdir(parents=True)
    (outside / "keep/file").write_text("keep")
    absolute_victim = home / "absolute-victim"
    absolute_victim.mkdir()
    (absolute_victim / "file").write_text("keep")
    parent_victim = base.parent / "parent-victim"
    parent_victim.mkdir(parents=True)
    (parent_victim / "file").write_text("keep")
    nested = base / "nested" / "child"
    nested.mkdir(parents=True)
    (nested / "file").write_text("keep")
    (base / "stale-skill").mkdir()
    (base / "stale-skill" / "SKILL.md").write_text("stale")
    (base / "stale-file").write_text("stale")
    (base / "stale-link").symlink_to(outside, target_is_directory=True)
    (base / "marker").write_text("base sentinel")
    return {
        "outside": outside, "absolute": absolute_victim, "parent": parent_victim,
        "nested": nested, "base_marker": base / "marker",
    }


def check_consumer(home: Path, name: str, sync: str, base_relative: str, state_relative: str) -> None:
    base = home / base_relative
    fixtures = consumer_fixture(home, base)
    receipt = {"managed_skill_dirs": [
        "stale-skill", "stale-file", "stale-link",
        "", ".", "..", "../parent-victim", "nested/child", str(fixtures["absolute"]), "a\0b", None, 9,
    ]}
    write_receipt(home / state_relative, json.dumps(receipt))
    app = app_for(home)
    app.skip_dependency_install = True
    with contextlib.redirect_stdout(io.StringIO()):
        getattr(app, sync)()
    ensure(not (base / "stale-skill").exists(), f"{name}: valid stale directory survived")
    ensure(not (base / "stale-file").exists(), f"{name}: valid stale file survived")
    ensure(not (base / "stale-link").is_symlink(), f"{name}: leaf symlink was not unlinked")
    ensure((fixtures["outside"] / "keep/file").read_text() == "keep", f"{name}: symlink target was followed")
    ensure(fixtures["base_marker"].read_text() == "base sentinel", f"{name}: the base directory was removed")
    ensure((fixtures["absolute"] / "file").read_text() == "keep", f"{name}: absolute entry was deleted")
    ensure((fixtures["parent"] / "file").read_text() == "keep", f"{name}: parent-relative entry was deleted")
    ensure((fixtures["nested"] / "file").read_text() == "keep", f"{name}: nested entry was deleted")


def check_consumers(root: Path) -> None:
    check_consumer(root / "runtime", "runtime", "sync_codex_skills", ".codex/skills", ".codex/skills/.loomatic-managed.json")


class CodexIntegrityRegressionTests(unittest.TestCase):
    def test_managed_receipts(self) -> None:
        check_reader()
        with tempfile.TemporaryDirectory(prefix="codex-receipt-") as raw:
            root = Path(raw).resolve()
            check_load_from_file(root / "reader")
            check_consumers(root)


if __name__ == "__main__":
    unittest.main()

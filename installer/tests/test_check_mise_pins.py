#!/usr/bin/env python3
"""The runtime checks' pins come from installer/mise.toml (#171) in either form the installer reads (package_lists): a
plain "x.y.z" entry or a table with its version (a key with options, http: or github:). Each check reads its own key
from a copy of installer/mise.toml that spells every key the other way round from the repository's, and from the
repository's own."""
from __future__ import annotations

import importlib.util
import shutil
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import ModuleType
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
CHECKS = ROOT / "installer/checks"
KEYS = {"check_claude_runtime.py": "aqua:anthropics/claude-code", "check_provider_smoke.py": "github:herdrdev/herdr",
        "check_rex_runtime.py": "http:rex", "check_antigravity_runtime.py": "http:antigravity-cli",
        "check_worktrunk_runtime.py": "aqua:max-sixty/worktrunk"}
VERSION = "9.8.7"


def toml_value(value: object) -> str:
    if isinstance(value, str):
        return '"' + value.replace("\\", "\\\\").replace('"', '\\"') + '"'
    if isinstance(value, list):
        return "[" + ", ".join(toml_value(item) for item in value) + "]"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, dict):
        return "{ " + ", ".join(f'"{key}" = {toml_value(item)}' for key, item in value.items()) + " }"
    return str(value)


def mise_toml(flipped: bool) -> str:
    """The checks' keys at VERSION, each in the repository's form, or (flipped) in the other one."""
    tools = tomllib.loads((ROOT / "installer/mise.toml").read_text())["tools"]
    lines = ["[tools]"]
    for key in KEYS.values():
        entry = tools[key]
        table = isinstance(entry, dict)
        if table != flipped:
            options = {**(entry if table else {}), "version": VERSION}
            lines.append(f'"{key}" = {toml_value(options)}')
        else:
            lines.append(f'"{key}" = "{VERSION}"')
    return "\n".join(lines) + "\n"


def copied_check(root: Path, name: str) -> ModuleType:
    """The check loaded from a copy under root (its ROOT), reading root/installer/mise.toml."""
    target = root / "installer/checks" / name
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(CHECKS / name, target)
    spec = importlib.util.spec_from_file_location(f"copied_{name[:-3]}_{id(root)}", target)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class MisePinTests(unittest.TestCase):
    def setUp(self) -> None:
        sys.dont_write_bytecode = True

    def pin(self, root: Path, name: str) -> str:
        """The pin the check holds against: each through its own reader."""
        if name == "check_antigravity_runtime.py":  # its engine import needs the repository's installer/lib
            spec = importlib.util.spec_from_file_location("check_antigravity_runtime_pins", CHECKS / name)
            assert spec is not None and spec.loader is not None
            module = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(module)
            return module.pinned_version(root)
        module = copied_check(root, name)
        if name == "check_provider_smoke.py":
            return module.PINNED
        if name in ("check_rex_runtime.py", "check_worktrunk_runtime.py"):
            return module.PIN
        claude = root / "claude"
        claude.write_text('#!/bin/sh\n[ "$1" = auth ] && echo \'{"loggedIn": true}\' || echo "$PIN (Claude Code)"\n')
        claude.chmod(0o755)
        with patch("shutil.which", return_value=str(claude)), patch.dict("os.environ", {"PIN": VERSION}):
            found, reason = module.pinned_claude()
        self.assertEqual(found, str(claude), reason)
        return reason.removeprefix("claude ")

    def test_each_check_reads_its_pin_in_either_form(self) -> None:
        for flipped in (False, True):
            for name in KEYS:
                with self.subTest(flipped=flipped, check=name), tempfile.TemporaryDirectory() as raw:
                    root = Path(raw).resolve()
                    (root / "installer").mkdir()
                    (root / "installer/mise.toml").write_text(mise_toml(flipped))
                    try:
                        pin = self.pin(root, name)
                    except (KeyError, TypeError) as error:
                        self.fail(f"{name} could not read {KEYS[name]} ({type(error).__name__}: {error})")
                    self.assertEqual(pin, VERSION)


if __name__ == "__main__":
    unittest.main()

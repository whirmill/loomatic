#!/usr/bin/env python3
"""Hermetic regression checks for the Pi-owned browser-debug session helper."""
from __future__ import annotations

import importlib.util
import sys
import json
import os
import unittest
from pathlib import Path
from unittest.mock import patch

SKILL = Path(__file__).resolve().parents[1] / "skills/browser-debug"


def load_helper():
    spec = importlib.util.spec_from_file_location("pi_browser_session", SKILL / "scripts/browser_session.py")
    module = importlib.util.module_from_spec(spec)
    sys.modules["pi_browser_session"] = module  # dataclasses and typing resolve it there
    spec.loader.exec_module(module)
    return module


class PiBrowserHelperTests(unittest.TestCase):
    def test_session_helper_policy(self) -> None:
        module = load_helper()
        argv = module.command("task-abc-smoke", ["open", "http://localhost:1234", "--headed"])
        assert "--idle-timeout=600000" in argv and "--browser=chrome" in argv
        assert any(arg.startswith("--config=") and arg.endswith("owned-browser.json") for arg in argv)
        assert module.command("task-abc-smoke", ["close"]) == ["playwright-cli", "-s=task-abc-smoke", "close"]
        for unsafe in (["show"], ["install", "--skills", "--global"], ["kill-all"], ["close-all"], ["attach", "chrome"],
                       ["open", "--persistent"], ["open", "--idle-timeout=0"], ["open", "-s=other"], ["open", "--config=x.json"]):
            try:
                module.command("task-abc-smoke", unsafe)
            except ValueError:
                continue
            raise AssertionError(f"Unsafe command accepted: {unsafe}")
        for name in ("ab", "bad name", "-leading"):
            try:
                module.command(name, ["snapshot"])
            except ValueError:
                continue
            raise AssertionError(f"Unsafe session name accepted: {name}")
        for value in (0, -1, 3600001):
            try:
                module.command("task-abc-smoke", ["open"], value)
            except ValueError:
                continue
            raise AssertionError("Unbounded idle expiry accepted")
        with patch.dict(os.environ, {"PLAYWRIGHT_MCP_CDP_ENDPOINT": "http://unsafe", "PLAYWRIGHT_CLI_SESSION": "shared", "PWTEST_CLI_GLOBAL_CONFIG": "/unsafe"}):
            env = module.owned_environment("/isolated")
        assert not any(key.startswith("PLAYWRIGHT_MCP_") for key in env)
        assert "PLAYWRIGHT_CLI_SESSION" not in env and env["PWTEST_CLI_GLOBAL_CONFIG"] == "/isolated"
        assert json.loads((SKILL / "scripts/owned-browser.json").read_text()) == {"browser": {"isolated": True}}
        assert "scripts/browser_session.py" in (SKILL / "SKILL.md").read_text()


if __name__ == "__main__":
    unittest.main()

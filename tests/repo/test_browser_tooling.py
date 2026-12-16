#!/usr/bin/env python3
"""Hermetic browser policy and expiry regression checks."""
import importlib.util
import sys
import json
import re
import os
import tomllib
import unittest
from unittest.mock import patch
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SHARED = ROOT / 'skills'  # browser-debug is a shared method skill
spec = importlib.util.spec_from_file_location('session', SHARED / 'browser-debug/scripts/browser_session.py')
module = importlib.util.module_from_spec(spec)
sys.modules['session'] = module  # dataclasses and typing resolve it there
spec.loader.exec_module(module)


def playwright_pin() -> str:
    """The Playwright CLI's one pin: installer/mise.toml's npm: key (#171, 8a), on mise's node."""
    return tomllib.loads((ROOT/'installer/mise.toml').read_text())['tools']['npm:@playwright/cli']['version']


class BrowserToolingTests(unittest.TestCase):
    def test_command_policy_and_idle_expiry(self) -> None:
        argv = module.command('task-abc-smoke', ['open', 'http://localhost:1234', '--headed'])
        assert '--idle-timeout=600000' in argv and '--browser=chrome' in argv
        assert any(a.startswith('--config=') for a in argv)
        assert module.command('task-abc-smoke', ['close']) == ['playwright-cli', '-s=task-abc-smoke', 'close']
        for motion_command in ('set-reduced-motion', 'clear-reduced-motion'):
            assert module.command('task-abc-smoke', [motion_command]) == ['playwright-cli', '-s=task-abc-smoke', motion_command]
        for args in [['show', '--kill'], ['show'], ['install', '--skills', '--global'], ['kill-all'], ['close-all'], ['attach', 'chrome'], ['open', '--persistent'], ['open', '--idle-timeout=0'], ['open', '-s=other'], ['open', '--config=unsafe.json']]:
            try:
                module.command('task-abc-smoke', args)
            except ValueError:
                pass
            else:
                raise AssertionError(f'Unsafe command accepted: {args}')
        for value in [0, -1, 3600001]:
            try:
                module.command('task-abc-smoke', ['open'], value)
            except ValueError:
                pass
            else:
                raise AssertionError('Unbounded idle expiry')

    def test_owned_environment_and_isolated_config(self) -> None:
        with patch.dict(os.environ, {'PLAYWRIGHT_MCP_CDP_ENDPOINT':'http://unsafe', 'PLAYWRIGHT_MCP_USER_DATA_DIR':'/unsafe', 'PLAYWRIGHT_CLI_SESSION':'shared', 'PWTEST_CLI_GLOBAL_CONFIG':'/unsafe'}):
            env = module.owned_environment('/isolated')
        assert not any(k.startswith('PLAYWRIGHT_MCP_') for k in env)
        assert 'PLAYWRIGHT_CLI_SESSION' not in env and env['PWTEST_CLI_GLOBAL_CONFIG'] == '/isolated'
        assert json.loads((SHARED / 'browser-debug/scripts/owned-browser.json').read_text()) == {'browser': {'isolated': True}}

    def test_exact_version_pin(self) -> None:
        # One pin: installer/mise.toml's npm: key names it; the runtime probe, the skill and the helper must agree.
        pin=playwright_pin()
        assert pin=='0.1.25', f'installer/mise.toml pins playwright-cli {pin}: verify the adapter before moving it'
        probe=(ROOT/'installer/checks/check_browser_runtime.py').read_text()
        assert f"=='{pin}'" in probe, f'check_browser_runtime.py does not check the pinned {pin}'
        for path in (SHARED/'browser-debug/SKILL.md',SHARED/'browser-debug/scripts/browser_session.py'):
            found=set(re.findall(r'\b[0-9]+\.[0-9]+\.[0-9]+\b',path.read_text()))
            assert found=={pin}, f'{path.relative_to(ROOT)} names playwright-cli {sorted(found)}, installer/mise.toml pins {pin}'


if __name__ == "__main__":
    unittest.main()

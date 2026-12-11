#!/usr/bin/env python3
"""Hermetic browser policy and expiry regression checks."""
import importlib.util
import sys
import json
import re
import subprocess
import os
import tempfile
import unittest
from unittest.mock import patch
from pathlib import Path

from audit_codex_processes import classify
from bootstrap import BootstrapApp, load_manifest

ROOT = Path(__file__).resolve().parents[1]
SHARED = ROOT / 'skills'  # browser-debug is a shared method skill
spec = importlib.util.spec_from_file_location('session', SHARED / 'browser-debug/scripts/browser_session.py')
module = importlib.util.module_from_spec(spec)
sys.modules['session'] = module  # dataclasses and typing resolve it there
spec.loader.exec_module(module)


def playwright_manifest():
    manifest=load_manifest(ROOT/'config/bootstrap.toml')
    return manifest, manifest['dependencies']['playwright-cli']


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

    def test_sanitized_census_fixtures(self) -> None:
        assert classify('node /cache/@playwright/cli/node_modules/playwright-core/lib/entry/cliDaemon.js task-a') == 'playwright-cli-daemon'
        assert classify('node /cache/playwright-core/lib/entry/dashboardApp.js') == 'playwright-cli-dashboard'
        assert classify('/Applications/Firefox.app/Contents/MacOS/firefox') is None
        assert classify("zsh -lc playwright-cli --json list") is None, "shell command text was mistaken for browser process"

    def test_exact_version_pin(self) -> None:
        _manifest, config = playwright_manifest()
        assert re.search(config['version_regex'],'0.1.25\n')
        # One pin: the manifest's npm package names it; its probe, the skill and the helper must agree.
        pin=config['installers']['default']['package'].rpartition('@')[2]
        assert pin==config['minimum_version'] and re.search(config['version_regex'],pin+'\n'), f'manifest probe drifted from {pin}'
        for path in (SHARED/'browser-debug/SKILL.md',SHARED/'browser-debug/scripts/browser_session.py'):
            found=set(re.findall(r'\b[0-9]+\.[0-9]+\.[0-9]+\b',path.read_text()))
            assert found=={pin}, f'{path.relative_to(ROOT)} names playwright-cli {sorted(found)}, the manifest pins {pin}'
        assert not re.search(config['version_regex'],'0.1.21\n') and not re.search(config['version_regex'],'0.1.23\n')

    def test_focused_nvm_install(self) -> None:
        manifest, config = playwright_manifest()
        with tempfile.TemporaryDirectory() as raw:
            home=Path(raw);(home/'.nvm').mkdir();(home/'.nvm/nvm.sh').write_text('# fixture')
            app=BootstrapApp(repo_root=ROOT,home=home,manifest=manifest,dry_run=False)
            node=home/'.nvm/versions/node/v24.0.0/bin/node';node.parent.mkdir(parents=True)
            node.write_text('#!/bin/sh\nprintf "0.1.25\\n"\n');node.chmod(0o755)
            cli=node.parent/'playwright-cli';cli.write_text('// fixture')
            real_run=app.runner.run
            def fake_run(command, **kwargs):
                if command[0]=='bash':return subprocess.CompletedProcess(command,0,stdout=str(node)+'\n' if kwargs.get('capture_output') else '',stderr='')
                return real_run(command,**kwargs)
            app.runner.run=fake_run
            with patch('shutil.which',return_value=None):
                app.install_npm_global(['@playwright/cli@0.1.25'])
                assert app.is_dependency_present('playwright-cli',config), 'nvm install remained invisible to parent process'
            assert (home/'.local/bin/playwright-cli').is_file()

    def test_stale_nvm_shim_repair(self) -> None:
        manifest, config = playwright_manifest()
        with tempfile.TemporaryDirectory() as raw:
            home=Path(raw);app=BootstrapApp(repo_root=ROOT,home=home,manifest=manifest,dry_run=False)
            shim=home/'.local/bin/playwright-cli';shim.parent.mkdir(parents=True)
            shim.write_text('#!/usr/bin/env bash\n# Managed browser CLI shim by loomatic bootstrap.\nexec /removed/node /removed/cli "$@"\n');shim.chmod(0o755)
            npm=home/'new-node/bin/npm';npm.parent.mkdir(parents=True);npm.write_text('# fixture')
            node=npm.parent/'node';node.write_text('#!/bin/sh\nprintf "0.1.25\\n"\n');node.chmod(0o755)
            global_root=home/'new-node/lib/node_modules';entry=global_root/'@playwright/cli/playwright-cli.js';entry.parent.mkdir(parents=True);entry.write_text('//fixture')
            real_run=app.runner.run
            def fake_run(command,**kwargs):
                if command[0]==str(npm):return subprocess.CompletedProcess(command,0,stdout=str(global_root)+'\n' if command[1]=='root' else '',stderr='')
                return real_run(command,**kwargs)
            app.runner.run=fake_run
            with patch('shutil.which',side_effect=lambda name: str(npm) if name=='npm' else None):
                app.install_npm_global(['@playwright/cli@0.1.25'])
                assert app.is_dependency_present('playwright-cli',config), 'stale managed shim was not repaired'
            assert str(node) in shim.read_text() and '/removed/' not in shim.read_text()
            # The shim came from a sync before the Loomatic rename; the repair writes the new header.
            assert shim.read_text().startswith('#!/usr/bin/env bash\n# Managed browser CLI shim by loomatic bootstrap.\n')


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
"""audit_codex_processes.classify (split out of test_browser_tooling.py, #174): the sanitized census fixtures."""
import unittest

from audit_codex_processes import classify


class BrowserToolingTests(unittest.TestCase):
    def test_sanitized_census_fixtures(self) -> None:
        assert classify('node /cache/@playwright/cli/node_modules/playwright-core/lib/entry/cliDaemon.js task-a') == 'playwright-cli-daemon'
        assert classify('node /cache/playwright-core/lib/entry/dashboardApp.js') == 'playwright-cli-dashboard'
        assert classify('/Applications/Firefox.app/Contents/MacOS/firefox') is None
        assert classify("zsh -lc playwright-cli --json list") is None, "shell command text was mistaken for browser process"


if __name__ == "__main__":
    unittest.main()

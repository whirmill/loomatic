"""The git component installs the agent-aware SSH signer (tools/helpers/bin/agent-aware-ssh-sign, a shell command) as
an executable copy of its source: tools/helpers/tests/test_agent_signing.py's installer test, moved here with the
helpers' switch to Go (#308; the signer's own behavior is tested in tools/helpers/internal/scripts/signing_test.go)."""
from __future__ import annotations

import contextlib
import io
import os
import tempfile
import unittest
from pathlib import Path

from bootstrap import BootstrapApp, load_manifest
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
SIGNER = REPO / "tools/helpers/bin/agent-aware-ssh-sign"


class AgentSignerInstallTests(unittest.TestCase):
    def test_bootstrap_installs_the_signer_as_an_executable(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve() / "home"
            home.mkdir()
            manifest = load_manifest(REPO / "installer/manifest.toml")
            app = BootstrapApp(repo_root=REPO, home=home, manifest=manifest, dry_run=False)
            with contextlib.redirect_stdout(io.StringIO()):
                app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
            installed = home / ".local/bin/agent-aware-ssh-sign"
            self.assertEqual(installed.read_bytes(), SIGNER.read_bytes())
            self.assertTrue(os.access(installed, os.X_OK))


if __name__ == "__main__":
    unittest.main()

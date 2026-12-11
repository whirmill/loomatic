#!/usr/bin/env python3
"""The GPU kits' shared tmux job runner (pi/.pi/agent/packages/pi-gpu-common) reaches a home that enables one kit.

Each opt-in component (azure-llm, vast-llm, colab-qwen) installs into a temporary home on its own; the installed
kit is then loaded with node from that home and reattaches a recorded, finished job through the shared runner. No
network, Azure, Vast, Colab, tmux server or launcher call: tmux is a fake and the job is already over.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True  # importing the kits' source modules must not dirty the checkout
from bootstrap import BootstrapApp  # noqa: E402

REPO = Path(__file__).resolve().parents[1]
MANIFEST = tomllib.loads((REPO / "config/bootstrap.toml").read_text())
COMMON = REPO / "pi/.pi/agent/packages/pi-gpu-common"
# component, Pi package, command, state directory, recorded job (file stem, session), exit marker, finished-job notice
KITS = (
    ("azure-llm", "pi-azure", "azure", "azure-llm", ("job", "azure-llm-1-2"), "azure-llm", "azure prepare: ready"),
    ("vast-llm", "pi-vast", "vast", "vast-llm", ("job", "vast-llm-1-2"), "vast-llm", "vast prepare: ready"),
    ("colab-qwen", "pi-colab", "colab", "colab-qwen", ("job-llm", "colab-qwen-llm-1-2"), "colab-llm",
     "colab prepare: done"),
)
FAKE_TMUX = """#!/usr/bin/env bash
case " $* " in
  *" has-session "*) echo "no server running on fake socket" >&2; exit 1 ;;
  *) echo "unexpected tmux $*" >&2; exit 2 ;;
esac
"""
# Loads an installed kit with a recording Pi API and reattaches the job recorded in its state directory.
DRIVER = r"""
import { pathToFileURL } from "node:url";
const [, , index, command] = process.argv;
const hooks = new Map();
const commands = new Map();
const notices = [];
const switches = [];
const pi = {
  on: (name, handler) => hooks.set(name, handler),
  registerCommand: (name, definition) => commands.set(name, definition),
  setModel: async (model) => { switches.push(model.id); },
};
const ctx = {
  hasUI: true,
  ui: { setWidget() {}, notify: (message, level = "info") => notices.push({ message, level }), confirm: async () => false },
  modelRegistry: { find: (provider, id) => ({ provider, id }) },
};
const kit = await import(pathToFileURL(index).href);
kit.default(pi);
const completions = kit.completions("").map(item => item.value);
await hooks.get("session_start")({}, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await hooks.get("session_shutdown")({}, ctx);
await commands.get(command).handler("log", ctx);
process.stdout.write(JSON.stringify({ commands: [...commands.keys()], hooks: [...hooks.keys()], completions, notices, switches }) + "\n");
process.exit(0);
"""


@unittest.skipUnless(shutil.which("node"), "node loads the installed Pi extension offline")
class OneKitHomeTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="pi-gpu-common-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.fakes = self.root / "fakes"
        self.fakes.mkdir()
        (self.fakes / "tmux").write_text(FAKE_TMUX)
        (self.fakes / "tmux").chmod(0o755)
        self.driver = self.root / "drive.mjs"
        self.driver.write_text(DRIVER)

    def install(self, home: Path, component: str) -> None:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        # The file-only components never run a dependency, network or credential command.
        with contextlib.redirect_stdout(io.StringIO()), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            app.apply_install(components=[component], dependencies=[], skip_dependency_install=True, deps_only=False)

    def test_each_kit_alone_installs_the_shared_runner_and_loads(self) -> None:
        for component, package, command, state, (stem, session), marker, notice in KITS:
            with self.subTest(component=component):
                home = self.root / component / "home with spaces"
                home.mkdir(parents=True)
                # A developer's exported keys or agent dir must never reach these installs.
                with patch.dict(os.environ, {"HOME": str(home), "PI_CODING_AGENT_DIR": "", "VAST_API_KEY": "",
                                             "COLAB_LLM_SESSION": "llm", "COLAB_BIN": ""}):
                    self.install(home, component)
                agent = home / ".pi/agent"
                self.assertEqual(sorted(path.name for path in (agent / "packages").iterdir()), sorted(["pi-gpu-common", package]))
                for source in COMMON.iterdir():
                    self.assertEqual((agent / "packages/pi-gpu-common" / source.name).read_bytes(), source.read_bytes())
                self.assertFalse((agent / "packages/pi-gpu-common/package.json").exists(), "the runner is not a Pi package")
                self.assertIn(f"./packages/{package}", json.loads((agent / "settings.json").read_text())["packages"])

                jobs = home / ".local/state" / state
                jobs.mkdir(parents=True)
                (jobs / f"{stem}.json").write_text(json.dumps({"session": session, "command": "prepare", "args": ["prepare"]}))
                (jobs / f"{stem}.log").write_text(f"preparing\n[{marker}] exit 0\n")
                env = {**os.environ, "HOME": str(home), "PATH": f"{self.fakes}:{os.environ['PATH']}", "COLAB_LLM_SESSION": "llm"}
                result = subprocess.run(["node", str(self.driver), str(agent / "packages" / package / "index.ts"), command],
                                        env=env, text=True, capture_output=True, timeout=60)
                self.assertEqual(result.returncode, 0, result.stderr[-2000:])
                out = json.loads(result.stdout)
                self.assertIn(command, out["commands"])
                self.assertEqual(out["hooks"][:2], ["session_start", "session_shutdown"])
                self.assertIn("status", out["completions"])
                # The reattached job ends through the shared runner: notice, record removed, no model switch.
                self.assertEqual(out["notices"][0], {"message": notice, "level": "info"})
                self.assertEqual(out["switches"], [])
                self.assertFalse((jobs / f"{stem}.json").exists())
                self.assertEqual(out["notices"][1]["message"], f"preparing\n[{marker}] exit 0")


if __name__ == "__main__":
    unittest.main()

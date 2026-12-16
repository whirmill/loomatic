#!/usr/bin/env python3
"""The provider contract (#227): what every GPU provider behind the interface guarantees, pinned on each provider's
real launcher with its fakes (no Vast, Azure or Colab call, no rental, no credential).

- Provision is paid: it needs an explicit confirmation (`--yes`, or a typed answer on a terminal) and, where the
  provider rents by the hour (Vast, Azure), a deadline within the provider's cap; refused, nothing is created.
- Release ends the billing and clears the local record: Vast destroys the instance (disk included) and reads back
  that it is gone; Azure deletes the session's resource group (its automatic backstop deallocates the VM 10 min after
  the deadline); Colab releases the VM (`colab stop`). A destroying release needs a confirmation too.
- The release the Pi command runs (gpu.py plan) is the launcher's own, confirmed where it destroys.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True
import gpu  # noqa: E402
import gpu_install  # noqa: E402
import test_azure_llm as azure_suite  # noqa: E402  (the module, so its tests are not collected twice)
import test_vast_llm as vast_suite  # noqa: E402

REPO = Path(__file__).resolve().parents[3]
VAST_PROFILE, VAST_OFFER = "glm-abl-4xa100", "4242"
AZURE_PROFILE = "qwen4-heretic-fp8-1m-pro6000"


def plan(provider: str, *words: str) -> dict:
    """The Pi command's plan in a home where only PROVIDER's kit is installed."""
    with tempfile.TemporaryDirectory() as temporary:
        home = Path(temporary)
        return gpu.plan(gpu.PROVIDERS[provider], gpu.Context(home, home, {}), words[0], list(words[1:]))


class VastContract(vast_suite.KitTestCase):
    """Vast destroys."""

    def up(self, *extra: str, stdin: str = "") -> subprocess.CompletedProcess[str]:
        if not (self.home / ".local/state/vast-llm/ssh/id_ed25519").exists():
            self.init_key()
        return self.run_kit("up", VAST_PROFILE, VAST_OFFER, *extra, stdin=stdin)

    def test_provision_needs_confirmation_and_a_capped_deadline(self) -> None:
        for extra in (("--hours", "1"), ("--yes",), ("--hours", "73", "--yes"), ("--hours", "0", "--yes")):
            with self.subTest(extra=extra):
                result = self.up(*extra)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("create instance", self.log("vastai.log"))
                self.assertEqual(self.state(), {})
        self.assertIn("confirmation needs a terminal", self.up("--hours", "1").stderr)
        self.assertIn("--hours is required: a deadline between 0 and 72 hours", self.up("--yes").stderr)

    def test_release_destroys_the_instance_and_clears_the_record(self) -> None:
        self.assertEqual(self.up("--hours", "1", "--yes").returncode, 0)
        self.assertEqual(self.state()["id"], "777")
        refused = self.run_kit("down")  # no terminal, no --yes
        self.assertIn("confirmation needs a terminal", refused.stderr)
        self.assertNotIn("destroy instance", self.log("vastai.log"))
        result = self.run_kit("down", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("destroy instance 777 -y --raw", self.log("vastai.log"))
        self.assertIn("destroyed: instance 777 is gone", result.stdout)
        self.assertEqual(self.state(), {})
        self.assertIn("no recorded instance", self.run_kit("down", "--yes").stderr)

    def test_the_pi_command_releases_through_the_launcher(self) -> None:
        action = plan("vast", "down")
        self.assertEqual((action["action"], action["args"], action["stop"]), ("run", ["down", "--yes"], "job"))
        self.assertIn("destroys the recorded instance", action["confirm"]["body"])


class AzureContract(azure_suite.KitTestCase):
    """Azure deletes the session's resource group; its backstop deallocates the VM after the deadline."""

    def test_provision_needs_confirmation_and_a_capped_deadline(self) -> None:
        self.init_key()
        for args in (("--hours", "2"), ("--yes",), ("--hours", "24", "--yes"), ("--hours", "0", "--yes")):
            with self.subTest(args=args):
                result = self.run_kit("up", AZURE_PROFILE, *args)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.az_calls("group create"), [])
                self.assertEqual(self.state(), {})
        self.assertIn("confirmation needs a terminal", self.run_kit("up", AZURE_PROFILE, "--hours", "2").stderr)
        self.assertIn("--hours is required: a deadline between 0 and 23 hours",
                      self.run_kit("up", AZURE_PROFILE, "--yes").stderr)

    def test_provision_sets_the_deallocating_backstop_after_the_deadline(self) -> None:
        result = self.up()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        backstop = self.az_calls("vm auto-shutdown")
        self.assertEqual(len(backstop), 1)
        deadline = int(self.state()["deadline"])
        self.assertIn(f"--time {time.strftime('%H%M', time.gmtime(deadline + 600))}", backstop[0])
        self.assertIn("Azure deallocates the VM at", result.stdout)

    def test_release_deletes_the_resource_group_and_clears_the_record(self) -> None:
        self.record()
        group = self.state()["id"]
        refused = self.run_kit("down")
        self.assertIn("confirmation needs a terminal", refused.stderr)
        self.assertEqual(self.az_calls("group delete"), [])
        result = self.run_kit("down", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"-n {group} --yes --no-wait", self.az_calls("group delete")[0])
        self.assertIn(f"deleted: resource group {group} is gone", result.stdout)
        self.assertEqual(self.state(), {})
        self.assertIn("no recorded session", self.run_kit("down", "--yes").stderr)

    def test_the_pi_command_releases_through_the_launcher(self) -> None:
        action = plan("azure", "down")
        self.assertEqual((action["action"], action["args"], action["stop"]), ("job", ["down", "--yes"], "job"))
        self.assertIn("deletes the session's resource group", action["confirm"]["body"])


class ColabContract(unittest.TestCase):
    """Colab releases the VM (`colab stop`); its CLI provisions only from Pi's confirmed plan or a typed command."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="colab-contract-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.home = self.root / "home with spaces"
        self.home.mkdir()
        self.calls = self.root / "calls"
        environment = patch.dict(os.environ, {"PI_CODING_AGENT_DIR": str(self.home / ".pi/agent")})
        environment.start()
        self.addCleanup(environment.stop)
        gpu_install.apply(gpu_install.plan(REPO, self.home, "colab-llm"), "colab-llm")
        for name, body in (("colab", f'printf "%s\\n" "$*" >> {str(self.calls)!r}; exit 0'),
                           ("ssh", f'printf "ssh %s\\n" "$*" >> {str(self.calls)!r}; exit 7'),
                           ("mux-job", "exit 0")):
            path = self.home / ".local/bin" / name
            path.write_text(f"#!/usr/bin/env bash\n{body}\n")
            path.chmod(0o755)
        self.env = {"PATH": os.environ["PATH"], "HOME": str(self.home), "COLAB_BIN": str(self.home / ".local/bin/colab"),
                    "COLAB_LLM_SESSION": "llm"}

    def run_kit(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([str(self.home / ".local/bin/colab-llm"), *args], env=self.env, capture_output=True,
                              text=True, timeout=60, stdin=subprocess.DEVNULL)

    def test_release_stops_the_vm_and_clears_the_record(self) -> None:
        state = self.home / ".local/state/colab-llm"
        state.mkdir(parents=True)
        (state / "serving-llm").write_text("gpu=T4\nprofile=test-t4\n")
        result = self.run_kit("stop")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.calls.read_text().splitlines()[0], "stop -s llm")
        self.assertFalse((state / "serving-llm").exists())
        self.assertIn("stop requested", result.stdout)

    def test_provision_without_a_kit_key_allocates_nothing(self) -> None:
        self.assertNotEqual(self.run_kit("up", "test-t4").returncode, 0)
        self.assertFalse(self.calls.exists())

    def test_the_pi_command_confirms_provisioning_and_releases_through_the_launcher(self) -> None:
        with tempfile.TemporaryDirectory() as temporary:
            home = Path(temporary)
            (home / ".config/colab-llm").mkdir(parents=True)
            shutil.copy(REPO / "tools/gpu/providers/colab/profiles.json", home / ".config/colab-llm/profiles.json")
            profile = next(iter(json.loads((home / ".config/colab-llm/profiles.json").read_text())["profiles"]))
            ctx = gpu.Context(home, home, {})
            action = gpu.plan(gpu.PROVIDERS["colab"], ctx, "up", [profile])
            self.assertEqual((action["action"], action["args"]), ("job", ["up", profile]))
            self.assertIn("uses compute units", action["confirm"]["body"])
        action = plan("colab", "stop")
        self.assertEqual((action["action"], action["args"], action["confirm"]), ("run", ["stop"], None))


class ContractHygiene(unittest.TestCase):
    """The contract suites leave the environment as they found it."""

    def test_colab_contract_restores_a_previous_pi_agent_dir(self) -> None:
        with patch.dict(os.environ, {"PI_CODING_AGENT_DIR": "/before/the/contract"}):
            case = ColabContract("test_release_stops_the_vm_and_clears_the_record")
            case.setUp()
            self.assertEqual(os.environ.get("PI_CODING_AGENT_DIR"), str(case.home / ".pi/agent"))
            case.doCleanups()
            self.assertEqual(os.environ.get("PI_CODING_AGENT_DIR"), "/before/the/contract")


if __name__ == "__main__":
    unittest.main()

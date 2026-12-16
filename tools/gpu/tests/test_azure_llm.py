#!/usr/bin/env python3
"""Hermetic azure-llm checks: fake az/ssh/scp, a local fake Retail Prices API and IMDS/ARM, temporary HOME;
no network, credentials, Azure calls or paid resources."""
from __future__ import annotations

import contextlib
import io
import json
import os
import shlex
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
import unittest
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

REPO = Path(__file__).resolve().parents[3]
KIT = REPO / "tools/gpu/providers/azure"
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
sys.dont_write_bytecode = True  # importing the shared source profiles below must not dirty their checkouts
import azure_profiles  # noqa: E402
import gpu_install  # noqa: E402
from bootstrap import BootstrapApp  # noqa: E402

SUB = "00000000-1111-2222-3333-444444444444"
SUB_NAME = "Example Dev"
CALLER = "203.0.113.7"

FAKE_AZ = r"""#!/usr/bin/env bash
# Logs every call; answers from $FAKE/responses. A VM "evicted" by the fake ssh is gone; a deleted group is gone.
# Like az: the output format is -o/--output, else AZURE_CORE_OUTPUT (else json), and only json and tsv parse; a
# configured default group (AZURE_DEFAULTS_GROUP) scopes resource list; list-skus hides restricted sizes without --all.
printf '%s\n' "$*" >> "$FAKE/az.log"
printf '%s\n' "${AZURE_DEFAULTS_GROUP:-}" >> "$FAKE/az-defaults.log"
fmt=${AZURE_CORE_OUTPUT:-json} prev='' all=''
for arg in "$@"; do
  case "$prev" in -o|--output) fmt=$arg ;; esac
  [ "$arg" != --all ] || all=1
  prev=$arg
done
emit() {  # emit JSON: what az prints for that value in $fmt
  case "$fmt" in
    json) printf '%s\n' "$1" ;;
    tsv) python3 -I -c 'import json, sys; v = json.loads(sys.argv[1]); print(str(v).lower() if isinstance(v, bool) else v)' "$1" ;;
    none) : ;;
    *) printf 'Result\n--------\n%s\n' "$1" | sed 's/true/True/; s/false/False/' ;;  # table, yaml...: not JSON
  esac
}
case "$1 $2" in
  "account show") [ -f "$FAKE/responses/account.json" ] || exit 1; emit "$(cat "$FAKE/responses/account.json")" ;;
  "vm list-skus")
    if [ -n "$all" ]; then emit "$(cat "$FAKE/responses/skus.json")"
    else emit "$(python3 -I -c 'import json, sys; print(json.dumps([r for r in json.load(sys.stdin) if not any(x.get("type") == "Location" for x in r.get("restrictions") or [])]))' < "$FAKE/responses/skus.json")"; fi ;;
  "vm list-usage") emit "$(cat "$FAKE/responses/usage.json")" ;;
  "group create"|"network nsg"|"vm auto-shutdown"|"group update") : ;;
  "vm create")
    [ -z "${FAKE_VM_CREATE_FAIL:-}" ] || { echo "ERROR: SkuNotAvailable" >&2; exit 1; }
    touch "$FAKE/vm-created"
    [ -z "${FAKE_VM_CREATE_WARN:-}" ] || echo "WARNING: a notice az writes on stderr while the VM is created" >&2
    if [ -n "${FAKE_VM_CREATE_GARBLED:-}" ]; then echo "{ not json"; else emit "$(cat "$FAKE/responses/vm-create.json")"; fi ;;
  "vm show")
    [ -z "${FAKE_VM_SHOW_FAIL:-}" ] || { echo "ERROR: (ResourceNotFound) not yet" >&2; exit 3; }
    case "$*" in
      *"--query publicIps"*) emit '"198.51.100.21"' ;;
      *"--query identity.principalId"*) emit '"99999999-aaaa-bbbb-cccc-dddddddddddd"' ;;
      *) echo "unexpected vm show: $*" >&2; exit 9 ;;
    esac ;;
  "role assignment") exit "${FAKE_ROLE_RC:-0}" ;;
  "vm get-instance-view")
    if [ -n "${FAKE_VIEW_FLAKY:-}" ] || [ -f "$FAKE/view-flaky" ]; then echo "ERROR: Connection aborted" >&2; exit 1; fi
    if [ -n "${FAKE_VIEW_ERROR:-}" ]; then echo "$FAKE_VIEW_ERROR" >&2; exit 1; fi
    if [ -f "$FAKE/vm-evicted" ] || [ -f "$FAKE/deleted" ]; then printf 'ERROR: (ResourceNotFound) The Resource was not found.\nCode: ResourceNotFound\n' >&2; exit 3; fi
    emit "$(cat "$FAKE/responses/instance-view.json")" ;;
  "group exists")
    if [ -f "$FAKE/deleted" ] && [ -z "${FAKE_GROUP_STAYS:-}" ]; then emit false
    elif [ -f "$FAKE/group-gone" ]; then emit false
    else emit true; fi ;;
  "group delete") touch "$FAKE/deleted" ;;
  "resource list")
    [ -z "${FAKE_LIST_FAIL:-}" ] || { echo "ERROR: (AuthorizationFailed)" >&2; exit 1; }
    if [ -n "${AZURE_DEFAULTS_GROUP:-}" ] && ! [[ " $* " == *" -g "* || " $* " == *" --resource-group "* ]]; then
      echo "ERROR: (ResourceGroupNotFound) Resource group '$AZURE_DEFAULTS_GROUP' could not be found." >&2; exit 3
    fi
    emit "$(cat "$FAKE/responses/resources.json")" ;;
  *) echo "unexpected az call: $*" >&2; exit 9 ;;
esac
"""

FAKE_SSH = r"""#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/ssh.log"
case "$*" in
  *"-O exit"*) exit 0 ;;
  *"arm-guard-azure.sh"*) [ -z "${FAKE_ARM_FAIL:-}" ] || { echo "supervisord did not start"; exit 7; } ;;
  *probe.sh*)
    if [ -n "${FAKE_EVICT:-}" ]; then touch "$FAKE/vm-evicted"; exit 255; fi
    if [ -n "${FAKE_LOSE_SSH:-}" ]; then touch "$FAKE/view-flaky"; exit 255; fi
    cat "$FAKE/responses/probe.txt" ;;
  *"azure_guard.py"*"--status"*) exit "${FAKE_GUARD_RC:-0}" ;;
  *"cloud-init status"*) exit "${FAKE_CLOUDINIT_RC:-0}" ;;
  *"nvidia-smi -L"*) echo "GPU 0: NVIDIA RTX PRO 6000 Blackwell Server Edition (UUID: GPU-x)" ;;
  *"v1/chat/completions"*) echo "200 1.5" ;;
  *"status vast_llm"*) echo "vast_llm RUNNING pid 42, uptime 0:01:00" ;;
  *nvidia-smi*) exit 255 ;;
esac
exit 0
"""

FAKE_SCP = r"""#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/scp.log"
mkdir -p "$FAKE/pushed"
for arg in "$@"; do [ -f "$arg" ] && cp "$arg" "$FAKE/pushed/"; done
exit 0
"""

PROBE_READY = "build=done\ndownload=done\nmodel_bytes=111958454159\nserver=ready\nguard=RUNNING\n"
# az vm list-skus --all rows (trimmed): the zones the size is offered in, and a Zone restriction for this subscription.
SKUS = [{"name": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "locations": ["northeurope"],
         "locationInfo": [{"location": "northeurope", "zones": ["3", "2"], "zoneDetails": []}],
         "restrictions": [{"type": "Zone", "reasonCode": "NotAvailableForSubscription", "values": ["northeurope"],
                           "restrictionInfo": {"locations": ["northeurope"], "zones": ["3"]}}]},
        {"name": "Standard_NC24lds_xl_RTXPRO6000BSE_v6", "locations": ["northeurope"],
         "locationInfo": [{"location": "northeurope", "zones": ["2"], "zoneDetails": []}], "restrictions": []}]
USAGE = [{"name": {"value": "lowPriorityCores"}, "currentValue": 0, "limit": 100},
         {"name": {"value": "cores"}, "currentValue": 0, "limit": 100},
         {"name": {"value": "StandardNCdsRTXPRO6000BSEv6XLFamily"}, "currentValue": 0, "limit": 72},
         {"name": {"value": "StandardNCADSA100v4Family"}, "currentValue": 0, "limit": 0}]
RUNNING_VIEW = {"instanceView": {"statuses": [{"code": "ProvisioningState/succeeded"}, {"code": "PowerState/running"}]}}

# Retail Prices API rows as the public API returns them (northeurope, trimmed to the fields the kit reads).
PRICE_ITEMS = [
    {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6", "productName": "Virtual Machines NCdsxlRTX6kv6",
     "retailPrice": 2.062, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
    {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6",
     "retailPrice": 0.381058, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
    {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6",
     "retailPrice": 0.5, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-06-01T00:00:00Z"},
    {"armSkuName": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "skuName": "NC36dsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6 Windows",
     "retailPrice": 0.687086, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
    {"armSkuName": "Standard_NC24ads_A100_v4", "skuName": "Standard_NC24ads_A100_v4 Low Priority", "productName": "NCads A100 v4 Series Linux",
     "retailPrice": 0.882, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2022-06-01T00:00:00Z"},
    {"armSkuName": "Standard_NC24ads_A100_v4", "skuName": "Standard_NC24ads_A100_v4", "productName": "NCads A100 v4 Series Linux",
     "retailPrice": 4.408, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2022-06-01T00:00:00Z"},
    {"armSkuName": "Standard_NC24ads_A100_v4", "skuName": "Standard_NC24ads_A100_v4 Spot", "productName": "NCads A100 v4 Series Linux",
     "retailPrice": 0.814598, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-06-01T00:00:00Z"},
    {"armSkuName": "Standard_NC72lds_xl_RTXPRO6000BSE_v6", "skuName": "NC72ldsxlRTX6kv6 Spot", "productName": "Virtual Machines NCdsxlRTX6kv6",
     "retailPrice": 0.586186, "unitOfMeasure": "1 Hour", "type": "Consumption", "effectiveStartDate": "2026-10-01T00:00:00Z"},
]
DISK_ITEMS = [{"skuName": "P15 LRS", "productName": "Premium SSD Managed Disks", "meterName": "P15 LRS Disk Mount",
               "retailPrice": 2.19, "unitOfMeasure": "1/Month"},
              {"skuName": "P15 LRS", "productName": "Premium SSD Managed Disks", "meterName": "P15 LRS Disk",
               "retailPrice": 73.0, "unitOfMeasure": "1/Month"}]


def closed_port(test: unittest.TestCase) -> int:
    holder = socket.socket()
    test.addCleanup(holder.close)
    holder.bind(("127.0.0.1", 0))
    return holder.getsockname()[1]


def serve(test: unittest.TestCase, handler: type[BaseHTTPRequestHandler]) -> int:
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    test.addCleanup(server.server_close)
    test.addCleanup(server.shutdown)
    return server.server_address[1]


def prices_server(test: unittest.TestCase, queries: list[str]) -> str:
    """A fake Retail Prices API: VM rows on two pages, disk rows on one."""
    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            query = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query)
            queries.append(query.get("$filter", ["page2"])[0])
            port = self.server.server_address[1]
            if "page=2" in self.path:
                page = {"Items": PRICE_ITEMS[4:], "NextPageLink": None}
            elif "Virtual Machines" in query.get("$filter", [""])[0]:
                page = {"Items": PRICE_ITEMS[:4], "NextPageLink": f"http://127.0.0.1:{port}/prices?page=2"}
            else:
                page = {"Items": DISK_ITEMS, "NextPageLink": None}
            data = json.dumps(page).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *args: object) -> None:
            pass
    return f"http://127.0.0.1:{serve(test, Handler)}/prices"


class KitTestCase(unittest.TestCase):
    """Temporary HOME, fake az/ssh/scp, a pinned subscription and helpers; no tests of its own."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="azure-llm-tests-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.home = self.root / "home with spaces"
        self.home.mkdir()
        self.fake = self.root / "fake"
        (self.fake / "responses").mkdir(parents=True)
        # The checkout launcher uses python3 -I for profiles; -I ignores PYTHONDONTWRITEBYTECODE, so
        # route its helper calls through a test-only -B wrapper to keep shared source libs bytecode-free.
        python_bin = self.root / "python-bin"
        python_bin.mkdir()
        python3 = python_bin / "python3"
        python3.write_text(f"#!/bin/sh\nexec {shlex.quote(sys.executable)} -B \"$@\"\n")
        python3.chmod(0o755)
        for name, body in (("az", FAKE_AZ), ("ssh", FAKE_SSH), ("scp", FAKE_SCP)):
            path = self.fake / name
            path.write_text(body)
            path.chmod(0o755)
        spaced = self.root / "bin with spaces"
        spaced.mkdir()
        (spaced / "az").symlink_to(self.fake / "az")
        self.respond("account.json", {"id": SUB, "name": SUB_NAME, "state": "Enabled", "isDefault": False})
        self.respond("skus.json", SKUS)
        self.respond("usage.json", USAGE)
        self.respond("vm-create.json", {"publicIpAddress": "198.51.100.20", "powerState": "VM running",
                                        "identity": {"systemAssignedIdentity": "99999999-aaaa-bbbb-cccc-dddddddddddd"}})
        self.respond("instance-view.json", RUNNING_VIEW)
        self.respond("resources.json", [{"type": "Microsoft.Storage/storageAccounts", "name": "other", "resourceGroup": "keep-me", "tags": {}}])
        (self.fake / "responses/probe.txt").write_text(PROBE_READY)
        self.config = self.home / ".config/azure-llm/config.toml"
        self.pin(SUB, SUB_NAME)
        self.port = closed_port(self)
        self.prices: list[str] = []
        self.env = {"HOME": str(self.home), "PATH": f"{python_bin}:{os.environ['PATH']}",
                    "PYTHONDONTWRITEBYTECODE": "1", "FAKE": str(self.fake),
                    "AZURE_LLM_AZ": str(self.root / "bin with spaces/az"), "AZURE_LLM_SSH": str(self.fake / "ssh"),
                    "AZURE_LLM_SCP": str(self.fake / "scp"), "AZURE_LLM_POLL": "0", "AZURE_LLM_PORT": str(self.port),
                    "AZURE_LLM_CALLER_IP": CALLER, "AZURE_LLM_PRICES_URL": prices_server(self, self.prices)}

    def pin(self, sub: str, name: str, extra: str = "") -> None:
        self.config.parent.mkdir(parents=True, exist_ok=True)
        self.config.write_text(f'subscription = "{sub}"\nsubscription_name = "{name}"\n{extra}')

    def respond(self, name: str, value: object) -> None:
        (self.fake / "responses" / name).write_text(json.dumps(value))

    def run_kit(self, *args: str, stdin: str = "", **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([str(KIT / "azure-llm"), *args], env={**self.env, **env}, input=stdin, text=True,
                              capture_output=True, timeout=120)

    def log(self, name: str) -> str:
        path = self.fake / name
        return path.read_text() if path.exists() else ""

    def az_calls(self, verb: str) -> list[str]:
        return [line for line in self.log("az.log").splitlines() if line.startswith(verb)]

    def state(self) -> dict[str, str]:
        path = self.home / ".local/state/azure-llm/session"
        if not path.exists():
            return {}
        return dict(line.split("=", 1) for line in path.read_text().splitlines())

    def init_key(self) -> None:
        if (self.home / ".local/state/azure-llm/ssh/id_ed25519").exists():
            return
        result = self.run_kit("init-key")
        self.assertEqual(result.returncode, 0, result.stderr)

    def up(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        self.init_key()
        return self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes", *args, **env)

    def record(self, **values: str) -> None:
        """A recorded session, as up leaves it, without running up."""
        state = self.home / ".local/state/azure-llm"
        (state / "ssh").mkdir(parents=True, exist_ok=True)
        fields = {"id": "azure-llm-qwen4-heretic-fp8-1m-pro6000-20261205-120000", "subscription": SUB, "region": "northeurope",
                  "profile": "qwen4-heretic-fp8-1m-pro6000", "size": "Standard_NC36ds_xl_RTXPRO6000BSE_v6",
                  "priority": "spot", "dph": "0.4331", "deadline": str(int(time.time()) + 3600), "extra": "",
                  "idle": "30", "user": "azureuser", "ip": "198.51.100.20", "identity": "1", **values}
        (state / "session").write_text("".join(f"{k}={v}\n" for k, v in fields.items()))
        (state / "ssh/config").write_text("Host azure-llm\n")


class ProfileTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="azure-llm-profiles-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)

    def test_repository_profiles_are_valid_and_follow_their_vast_profile(self) -> None:
        doc = azure_profiles.load(KIT / "profiles.json")
        for name, profile in doc["profiles"].items():
            for size in profile["vm_sizes"]:
                env = azure_profiles.env(doc, name, size)
                base = doc["vast"]["profiles"][profile["vast_profile"]]
                self.assertEqual(env["VM_SIZE"], size)
                self.assertEqual(env["SERVED"], base.get("served", base["model"]))
                self.assertEqual(int(env["CTX_PER_SLOT"]), base["ctx_per_slot"])
                if env["RUNTIME_KIND"] == "llama.cpp":  # only the size's GPU arch is built
                    self.assertEqual(env["CUDA_ARCH"], doc["vm_sizes"][size]["cuda_arch"])
                self.assertNotIn("latest", env["IMAGE"])
        self.assertEqual(doc["region"], "northeurope")

    def test_vllm_fp8_profile_rents_only_sizes_with_enough_host_ram(self) -> None:
        doc = azure_profiles.load(KIT / "profiles.json")
        base = doc["vast"]["profiles"]["qwen4-heretic-fp8-1m-1xpro6000"]
        for size in doc["profiles"]["qwen4-heretic-fp8-1m-pro6000"]["vm_sizes"]:
            self.assertGreaterEqual(doc["vm_sizes"][size]["memory_gb"], base["min_container_ram_gb"])

    def test_invalid_profiles_fail_closed(self) -> None:
        good = json.loads((KIT / "profiles.json").read_text())
        cases = {
            "unknown vast profile": lambda d: d["profiles"]["qwen4-heretic-q8-1m-a100"].update(vast_profile="nope"),
            "unknown size": lambda d: d["profiles"]["qwen4-heretic-q8-1m-a100"].update(vm_sizes=["Standard_NC999"]),
            "no sizes": lambda d: d["profiles"]["qwen4-heretic-q8-1m-a100"].update(vm_sizes=[]),
            "duplicate size": lambda d: d["profiles"]["qwen4-heretic-q8-1m-a100"].update(
                vm_sizes=["Standard_NC24ads_A100_v4", "Standard_NC24ads_A100_v4"]),
            "GPU arch outside the profile": lambda d: d["profiles"]["qwen4-heretic-q8-1m-a100"].update(vast_profile="qwen4-heretic-q8-1x48gb"),
            "host RAM under the profile's floor": lambda d: d["profiles"]["qwen4-heretic-fp8-1m-pro6000"].update(
                vm_sizes=["Standard_NC24lds_xl_RTXPRO6000BSE_v6"]),
            "GPU count mismatch": lambda d: d["vm_sizes"]["Standard_NC24ads_A100_v4"].update(gpus=2),
            "unpinned image": lambda d: d.update(image="microsoft-dsvm:ubuntu-hpc:2404:latest"),
            "root admin": lambda d: d.update(admin_user="root"),
            "bad region": lambda d: d.update(region="North Europe"),
            "two arches on one size": lambda d: d["vm_sizes"]["Standard_NC24ads_A100_v4"].update(cuda_arch="80;90"),
            "bad default": lambda d: d.update(default="nope"),
            "boolean RAM": lambda d: d["vm_sizes"]["Standard_NC24ads_A100_v4"].update(memory_gb=True),
        }
        for label, mutate in cases.items():
            with self.subTest(label):
                doc = json.loads(json.dumps(good))
                mutate(doc)
                path = self.root / "profiles.json"
                path.write_text(json.dumps(doc))
                with self.assertRaises(ValueError):
                    azure_profiles.load(path)

    def test_runtime_override_is_azure_scoped_and_keeps_the_kind(self) -> None:
        doc = azure_profiles.load(KIT / "profiles.json")
        with patch.dict(os.environ, {"VAST_LLM_RUNTIME": "vllm-0.32.0"}):
            # A stray vast-llm override never changes an Azure session.
            self.assertEqual(azure_profiles.env(doc, "qwen4-heretic-q8-1m-pro6000")["RUNTIME_KIND"], "llama.cpp")
            self.assertEqual(os.environ["VAST_LLM_RUNTIME"], "vllm-0.32.0")
        with patch.dict(os.environ, {"AZURE_LLM_RUNTIME": "vllm-0.32.0"}), self.assertRaises(ValueError) as caught:
            azure_profiles.env(doc, "qwen4-heretic-q8-1m-pro6000")
        self.assertIn("AZURE_LLM_RUNTIME", str(caught.exception))

    def test_pi_provider_lists_azure_models_with_aliases(self) -> None:
        doc = azure_profiles.load(KIT / "profiles.json")
        provider = azure_profiles.provider(doc, "18082")
        self.assertEqual(provider["baseUrl"], "http://127.0.0.1:18082/v1")
        ids = {model["id"]: model for model in provider["models"]}
        self.assertIn("qwen4-35b-a3b-heretic-q8-1m", ids)
        self.assertIn("qwen4-35b-a3b-heretic-fp8-1m-lane", ids)
        self.assertEqual(ids["qwen4-35b-a3b-heretic-fp8-1m-lane"]["contextWindow"], 262144)
        self.assertTrue(all("(Azure)" in model["name"] for model in provider["models"]))

    def test_retail_rows_give_linux_spot_and_on_demand_newest_meter(self) -> None:
        prices = azure_profiles.vm_prices(PRICE_ITEMS)
        self.assertEqual(prices["Standard_NC36ds_xl_RTXPRO6000BSE_v6"], {"regular": 2.062, "spot": 0.381058})
        self.assertEqual(prices["Standard_NC24ads_A100_v4"], {"regular": 4.408, "spot": 0.814598})  # Low Priority skipped
        self.assertEqual(azure_profiles.disk_tier(180), "P15")
        self.assertAlmostEqual(azure_profiles.disk_price(DISK_ITEMS, "P15") or 0, 0.1)

    def test_vm_state_and_leftovers_parse_az_output(self) -> None:
        self.assertEqual(azure_profiles.vm_state(RUNNING_VIEW), "running")
        self.assertEqual(azure_profiles.vm_state({"instanceView": {"statuses": [{"code": "PowerState/deallocated"}]}}), "deallocated")
        self.assertEqual(azure_profiles.vm_state({"instanceView": {"statuses": [{"code": "ProvisioningState/deleting"}]}}), "deleting")
        rows = [{"type": "Microsoft.Network/publicIPAddresses", "name": "pip", "resourceGroup": "AZURE-LLM-X"},
                {"type": "Microsoft.Compute/disks", "name": "osdisk", "resourceGroup": "elsewhere", "tags": {"azure-llm-session": "azure-llm-x"}},
                {"type": "Microsoft.Network/networkInterfaces", "name": "nic", "resourceGroup": "other"}]
        self.assertEqual(azure_profiles.leftovers(rows, "azure-llm-x"),
                         ["Microsoft.Network/publicIPAddresses pip", "Microsoft.Compute/disks osdisk"])

    def test_backstop_time_is_ten_minutes_after_the_deadline_in_utc(self) -> None:
        self.assertEqual(azure_profiles.guard_time(1764936000, now=1764936000 - 3600), "1210")  # 2025-12-05 12:00 UTC

    def test_backstop_never_fires_before_the_deadline_at_the_longest_session(self) -> None:
        # The daily UTC time fires next at its first occurrence after it is set: never before the deadline, and
        # at most the backstop delay (plus the minute it is truncated to) after it.
        def next_firing(hhmm: str, after: int) -> int:
            day = after - after % 86400
            at = day + int(hhmm[:2]) * 3600 + int(hhmm[2:]) * 60
            return at if at > after else at + 86400
        for now in (1764936000, 1764936000 + 37, 1764979199, 1765000000):
            for hours in (0.1, 1, 12.5, 22.99, azure_profiles.MAX_HOURS):
                with self.subTest(now=now, hours=hours):
                    deadline = now + int(hours * 3600)
                    firing = next_firing(azure_profiles.guard_time(deadline, now=now), now)
                    self.assertGreaterEqual(firing, deadline)
                    self.assertLessEqual(firing, deadline + azure_profiles.BACKSTOP_DELAY_S)
        with self.assertRaises(ValueError):  # 24 h would wrap to minutes after the start
            azure_profiles.guard_time(1764936000 + 24 * 3600, now=1764936000)
        self.assertLess(azure_profiles.MAX_HOURS * 3600 + azure_profiles.BACKSTOP_DELAY_S, 24 * 3600 - 1800)

    def test_sku_check_picks_an_unrestricted_offered_zone(self) -> None:
        size = "Standard_NC36ds_xl_RTXPRO6000BSE_v6"
        self.assertEqual(azure_profiles.sku_check(SKUS, size, "northeurope"), "2")  # 3 is restricted
        self.assertEqual(azure_profiles.sku_check(SKUS, size, "NorthEurope"), "2")
        regional = [{"name": size, "locationInfo": [{"location": "swedencentral", "zones": []}], "restrictions": []}]
        self.assertEqual(azure_profiles.sku_check(regional, size, "swedencentral"), "")  # no zones: none passed
        every = [{**SKUS[0], "restrictions": [{"type": "Zone", "reasonCode": "NotAvailableForSubscription",
                                               "restrictionInfo": {"zones": ["2", "3"]}}]}]
        with self.assertRaisesRegex(ValueError, "restricted in every zone"):
            azure_profiles.sku_check(every, size, "northeurope")
        located = [{**SKUS[0], "restrictions": [{"type": "Location", "reasonCode": "NotAvailableForSubscription"}]}]
        with self.assertRaisesRegex(ValueError, "NotAvailableForSubscription"):
            azure_profiles.sku_check(located, size, "northeurope")
        with self.assertRaisesRegex(ValueError, "not offered"):
            azure_profiles.sku_check([], size, "northeurope")

    def test_profiles_pin_no_zone(self) -> None:
        good = json.loads((KIT / "profiles.json").read_text())
        self.assertFalse(any("zones" in size for size in good["vm_sizes"].values()))
        good["vm_sizes"]["Standard_NC24ads_A100_v4"]["zones"] = ["2"]
        path = self.root / "profiles.json"
        path.write_text(json.dumps(good))
        with self.assertRaisesRegex(ValueError, "zones are read from az vm list-skus"):
            azure_profiles.load(path)

    def test_price_pages_never_leave_the_api_host(self) -> None:
        links: list[str] = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                data = json.dumps({"Items": [], "NextPageLink": links[0]}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args: object) -> None:
                pass
        port = serve(self, Handler)
        for link in ("file:///etc/passwd", f"https://127.0.0.1:{port}/prices?page=2", "http://198.51.100.1/prices?page=2"):
            with self.subTest(link), patch.object(azure_profiles, "PRICES_URL", f"http://127.0.0.1:{port}/prices"):
                links[:] = [link]
                with self.assertRaisesRegex(ValueError, "another host"):
                    azure_profiles.fetch_items("serviceName eq 'Virtual Machines'")

    def test_port_error_names_the_azure_variable(self) -> None:
        doc = azure_profiles.load(KIT / "profiles.json")
        with self.assertRaisesRegex(ValueError, "AZURE_LLM_PORT"):
            azure_profiles.provider(doc, "0")

    def test_production_names_are_refused_abbreviated_too(self) -> None:
        pinned = {"SUBSCRIPTION": SUB, "SUBSCRIPTION_NAME": "x"}
        for name in ("Contoso Prod", "PROD", "contoso-prod-eu", "my_prod", "Production"):
            with self.subTest(name), self.assertRaisesRegex(ValueError, "production"):
                azure_profiles.check_account({"id": SUB, "name": name, "state": "Enabled"}, {**pinned, "SUBSCRIPTION_NAME": name})
        for name in ("Product Dev", "Example Dev", "Reproducibility"):
            with self.subTest(name):
                azure_profiles.check_account({"id": SUB, "name": name, "state": "Enabled"}, {**pinned, "SUBSCRIPTION_NAME": name})

    def test_cloud_init_prepares_what_the_shared_scripts_need(self) -> None:
        doc = azure_profiles.load(KIT / "profiles.json")
        text = azure_profiles.cloud_init(doc)
        self.assertTrue(text.startswith("#cloud-config\n"))
        for package in ("supervisor", "python3-venv", "cmake", "build-essential"):
            self.assertIn(package, text)
        self.assertIn("/var/lib/azure-llm-ready", text)
        self.assertIn("[/usr/local/sbin/azure-llm-workspace, azureuser]", text)
        script = self.root / "workspace.sh"
        script.write_text(azure_profiles.WORKSPACE)
        self.assertEqual(subprocess.run(["bash", "-n", str(script)]).returncode, 0)


class SubscriptionTests(KitTestCase):
    """The pinned subscription: every az call names it, and the kit refuses to create anything without it or in
    a production subscription."""

    def assert_refused(self, result: subprocess.CompletedProcess[str], needle: str) -> None:
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(needle, result.stderr)
        self.assertIn("nothing was created", result.stderr)
        for verb in ("group create", "network nsg", "vm create", "role assignment"):
            self.assertEqual(self.az_calls(verb), [], verb)
        self.assertEqual(self.state(), {})

    def test_missing_config_refuses_before_any_az_call(self) -> None:
        self.config.unlink()
        result = self.up()
        self.assert_refused(result, "no subscription pinned")
        self.assertEqual(self.log("az.log"), "")

    def test_empty_template_refuses(self) -> None:
        self.config.write_text((KIT / "config.example.toml").read_text())
        self.assert_refused(self.up(), "set subscription and subscription_name")
        self.assertEqual(self.log("az.log"), "")

    def test_production_name_in_config_refuses_before_any_az_call(self) -> None:
        for name in ("Contoso Production", "PRODUCTION", "prod-Production-eu", "Contoso Prod"):
            with self.subTest(name):
                self.pin(SUB, name)
                self.assert_refused(self.up(), "refusing a production subscription")
                self.assertEqual(self.log("az.log"), "")

    def test_production_name_reported_by_azure_refuses(self) -> None:
        self.respond("account.json", {"id": SUB, "name": "Contoso Production", "state": "Enabled"})
        self.assert_refused(self.up(), "refusing a production subscription")

    def test_other_subscription_or_renamed_one_refuses(self) -> None:
        self.respond("account.json", {"id": "99999999-1111-2222-3333-444444444444", "name": SUB_NAME, "state": "Enabled"})
        self.assert_refused(self.up(), "another subscription than the pinned one")
        self.respond("account.json", {"id": SUB, "name": "Renamed", "state": "Enabled"})
        self.assert_refused(self.up(), "is now named")

    def test_non_guid_or_unparsable_config_refuses(self) -> None:
        self.pin("Example Dev", SUB_NAME)
        self.assert_refused(self.up(), "must be the subscription ID")
        self.config.write_text("subscription = [")
        self.assert_refused(self.up(), "not valid TOML")

    def test_logged_out_az_refuses(self) -> None:
        (self.fake / "responses/account.json").unlink()
        self.assert_refused(self.up(), "az login")

    def test_every_az_call_names_the_pinned_subscription(self) -> None:
        result = self.up()
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.log("az.log").splitlines()
        self.assertGreater(len(calls), 8)
        for call in calls:
            self.assertIn(f"--subscription {SUB}", call)
        self.assertEqual(self.state()["subscription"], SUB)

    def test_every_az_call_names_its_output_and_ignores_configured_defaults(self) -> None:
        # A user's core.output (table, yaml, none...) or default group never changes what the kit parses or scopes.
        defaults = {"AZURE_CORE_OUTPUT": "table", "AZURE_DEFAULTS_GROUP": "other-rg", "AZURE_DEFAULTS_LOCATION": "westus"}
        self.respond("resources.json", [])
        result = self.up(**defaults)
        self.assertEqual(result.returncode, 0, result.stderr)
        result = self.run_kit("status", **defaults)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(": running,", result.stdout)
        result = self.run_kit("down", "--yes", **defaults)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("no disk, NIC, public IP or other resource of the session is left", result.stdout)
        calls = self.log("az.log").splitlines()
        self.assertIn("group exists", "\n".join(calls))
        for call in calls:
            self.assertRegex(call, r" -o (json|tsv|none) ", call)
        self.assertEqual(set(self.log("az-defaults.log").splitlines()), {""})

    def test_status_and_down_refuse_a_session_of_another_subscription(self) -> None:
        self.record(subscription="99999999-1111-2222-3333-444444444444")
        for command in ("status", "down"):
            result = self.run_kit(command, "--yes") if command == "down" else self.run_kit(command)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("another subscription", result.stderr)
        self.assertEqual(self.az_calls("group delete"), [])


class LauncherTests(KitTestCase):
    def test_offers_reads_public_prices_without_az(self) -> None:
        result = self.run_kit("offers", "qwen4-heretic-fp8-1m-pro6000", "3")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.log("az.log"), "")
        line = next(line for line in result.stdout.splitlines() if line.startswith("Standard_NC36ds_xl"))
        self.assertIn("0.381", line)
        self.assertIn("2.062", line)
        self.assertIn("P15 Premium SSD for 180 GB at $0.100/h", result.stdout)
        self.assertTrue(any("northeurope" in query and "Standard_NC72lds_xl_RTXPRO6000BSE_v6" in query for query in self.prices))
        self.assertIn("page2", self.prices)  # NextPageLink followed

    def test_offers_follows_the_config_region(self) -> None:
        self.pin(SUB, SUB_NAME, 'region = "swedencentral"\n')
        result = self.run_kit("offers")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("in swedencentral", result.stdout)

    def test_up_requires_a_short_deadline_the_key_and_confirmation(self) -> None:
        for hours in ("", "0", "0.0", "23.01", "24", "25", "abc"):
            with self.subTest(hours):
                result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", *(["--hours", hours] if hours else []), "--yes")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("between 0 and 23 hours", result.stderr)
        result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes")
        self.assertIn("init-key", result.stderr)
        self.init_key()
        result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2")
        self.assertIn("confirmation needs a terminal", result.stderr)
        self.assertEqual(self.az_calls("group create"), [])

    def test_up_spot_creates_one_tagged_group_with_ssh_from_the_caller_only(self) -> None:
        result = self.up()
        self.assertEqual(result.returncode, 0, result.stderr)
        state = self.state()
        group = state["id"]
        self.assertTrue(group.startswith("azure-llm-qwen4-heretic-fp8-1m-pro6000-"))
        self.assertEqual(state["priority"], "spot")
        create = self.az_calls("group create")[0]
        self.assertIn(f"-n {group} -l northeurope", create)
        self.assertIn(f"azure-llm-session={group}", create)
        rule = self.az_calls("network nsg rule create")[0]
        self.assertIn(f"--source-address-prefixes {CALLER}/32", rule)
        self.assertIn("--destination-port-ranges 22", rule)
        vm = self.az_calls("vm create")[0]
        for flag in ("--priority Spot --eviction-policy Delete --max-price -1", "--size Standard_NC36ds_xl_RTXPRO6000BSE_v6",
                     "--zone 2", "--image microsoft-dsvm:ubuntu-hpc:2404:24.04.2026110201", "--nsg azure-llm-nsg",
                     "--os-disk-delete-option Delete", "--nic-delete-option Delete", "--assign-identity [system]",
                     "--authentication-type ssh", "--os-disk-size-gb 180", "--security-type Standard"):
            self.assertIn(flag, vm)
        role = self.az_calls("role assignment create")[0]
        self.assertIn(f"--role Contributor --scope /subscriptions/{SUB}/resourceGroups/{group}", role)
        self.assertEqual(len(self.az_calls("vm auto-shutdown")), 1)
        self.assertIn("--all", self.az_calls("vm list-skus")[0])
        self.assertEqual(state["zone"], "2")
        ssh = self.log("ssh.log")
        self.assertIn(f"arm-guard-azure.sh /subscriptions/{SUB}/resourceGroups/{group} azure-llm {state['deadline']} 30", ssh)
        self.assertIn("guard: armed", result.stdout)
        self.assertIn("ready: azure/qwen4-35b-a3b-heretic-fp8-1m", result.stdout)
        self.assertIn("azure/qwen4-35b-a3b-heretic-fp8-1m-orch azure/qwen4-35b-a3b-heretic-fp8-1m-lane", result.stdout)
        pushed = {path.name for path in (self.fake / "pushed").iterdir()}
        self.assertLessEqual({"setup.sh", "serve.sh", "probe.sh", "sv.sh", "fetch.py", "watch.py", "azure_guard.py",
                              "arm-guard-azure.sh", "setup.env", "serve.env", "manifest.json"}, pushed)
        self.assertNotIn("guard.py", pushed)  # the shared watch, never Vast's guard, on an Azure VM
        self.assertIn("qwen4-35b-a3b-heretic-fp8-1m-orch", (self.fake / "pushed/serve.env").read_text())
        config = (self.home / ".local/state/azure-llm/ssh/config").read_text()
        self.assertIn("HostName 198.51.100.20", config)
        self.assertIn("User azureuser", config)

    def test_up_on_demand_rents_regular_priority(self) -> None:
        result = self.up("--on-demand")
        self.assertEqual(result.returncode, 0, result.stderr)
        vm = self.az_calls("vm create")[0]
        self.assertIn("--priority Regular", vm)
        self.assertNotIn("Spot", vm)
        self.assertNotIn("--eviction-policy", vm)
        self.assertEqual(self.state()["priority"], "regular")
        self.assertNotIn("spot: Azure may evict", result.stdout)

    def test_spot_price_cap_and_its_limits(self) -> None:
        self.init_key()
        for price in ("0", "0.0", "-2", "abc"):
            with self.subTest(price):
                result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--max-price", price, "--yes")
                self.assertIn("--max-price takes USD per hour above 0", result.stderr)
        self.assertEqual(self.log("az.log"), "")  # refused before any az call
        result = self.up("--max-price", "0.5")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("--max-price 0.5", self.az_calls("vm create")[0])
        result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--on-demand", "--max-price", "1", "--yes")
        self.assertIn("for spot VMs only", result.stderr)

    def test_longest_session_sets_a_backstop_after_its_deadline(self) -> None:
        self.init_key()
        result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "23", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        deadline = int(self.state()["deadline"])
        self.assertLessEqual(deadline - time.time(), 23 * 3600)
        self.assertIn(f"--time {time.strftime('%H%M', time.gmtime(deadline + 600))}", self.az_calls("vm auto-shutdown")[0])

    def test_vm_create_stderr_is_never_parsed(self) -> None:
        result = self.up(FAKE_VM_CREATE_WARN="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("[azure-llm] az: WARNING: a notice az writes on stderr", result.stderr)
        self.assertEqual(self.state()["ip"], "198.51.100.20")
        self.assertIn("guard: armed", result.stdout)

    def test_unreadable_create_output_reads_the_vm_back_or_deletes_it(self) -> None:
        # The VM exists and bills: its IP comes from az vm show, and the guard is armed as usual.
        result = self.up(FAKE_VM_CREATE_GARBLED="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state()["ip"], "198.51.100.21")
        self.assertTrue(self.az_calls("role assignment create"))
        self.assertIn("guard: armed", result.stdout)
        # Nor can az show it: never left running unguarded, the session is deleted and read back empty.
        (self.home / ".local/state/azure-llm/session").unlink()
        self.respond("resources.json", [])
        result = self.up(FAKE_VM_CREATE_GARBLED="1", FAKE_VM_SHOW_FAIL="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("its public IP could not be read: the session was deleted", result.stderr)
        self.assertEqual(len(self.az_calls("group delete")), 1)
        self.assertEqual(self.state(), {})

    def test_llama_profile_builds_only_the_size_arch(self) -> None:
        self.init_key()
        result = self.run_kit("up", "qwen4-heretic-q8-1m-pro6000", "--hours", "1", "--size",
                              "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("CUDA_ARCH=120", (self.fake / "pushed/setup.env").read_text())
        self.assertIn("--size Standard_NC36ds_xl_RTXPRO6000BSE_v6", self.az_calls("vm create")[0])
        (self.home / ".local/state/azure-llm/session").unlink()
        result = self.run_kit("up", "qwen4-heretic-q8-1m-pro6000", "--hours", "1", "--size", "Standard_NC24ads_A100_v4", "--yes")
        self.assertIn("runs on", result.stderr)

    def test_unavailable_size_or_missing_quota_creates_nothing(self) -> None:
        # az hides restricted sizes without --all: the reason shows only because up asks for all of them.
        self.respond("skus.json", [{"name": "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "locationInfo": [{"location": "northeurope", "zones": ["2"]}],
                                    "restrictions": [{"type": "Location", "reasonCode": "NotAvailableForSubscription",
                                                      "restrictionInfo": {"locations": ["northeurope"]}}]}])
        result = self.up()
        self.assertIn("NotAvailableForSubscription", result.stderr)
        self.assertEqual(self.az_calls("group create"), [])
        self.respond("skus.json", [{**SKUS[0], "restrictions": [{"type": "Zone", "reasonCode": "NotAvailableForSubscription",
                                                                 "restrictionInfo": {"zones": ["2", "3"]}}]}])
        result = self.up()
        self.assertIn("restricted in every zone", result.stderr)
        self.assertEqual(self.az_calls("group create"), [])
        self.respond("skus.json", SKUS)
        self.respond("usage.json", [{**row, "limit": 3} if row["name"]["value"] == "lowPriorityCores" else row for row in USAGE])
        result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes")
        self.assertIn("quota lowPriorityCores has 3 free vCPUs, the size needs 36", result.stderr)
        self.assertEqual(self.az_calls("group create"), [])
        self.assertEqual(self.state(), {})

    def test_on_demand_checks_the_family_quota(self) -> None:
        self.respond("usage.json", [{**row, "limit": 0} if row["name"]["value"].startswith("StandardNCds") else row for row in USAGE])
        self.assertEqual(self.up().returncode, 0)  # spot draws on the low-priority quota only
        (self.home / ".local/state/azure-llm/session").unlink()
        result = self.run_kit("up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--on-demand", "--yes")
        self.assertIn("quota StandardNCdsRTXPRO6000BSEv6XLFamily has 0 free vCPUs", result.stderr)

    def test_failed_vm_create_points_to_down(self) -> None:
        result = self.up(FAKE_VM_CREATE_FAIL="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("SkuNotAvailable", result.stderr)
        self.assertIn("azure-llm down", result.stderr)
        self.assertTrue(self.state()["id"].startswith("azure-llm-"))  # recorded: down removes the group

    def test_up_fails_closed_when_guard_cannot_authenticate(self) -> None:
        """fable-b #7 & carbon-b F10: an unguarded paid Azure VM must not exit 0 or report ready."""
        cases = (
            ("missing role assignment", {"FAKE_ROLE_RC": "1", "FAKE_GUARD_RC": "1"}),
            ("identity status check fails", {"FAKE_GUARD_RC": "1"}),
        )
        for label, extra in cases:
            with self.subTest(label):
                for path in (self.home / ".local/state/azure-llm/session", self.fake / "deleted",
                             self.fake / "az.log", self.fake / "ssh.log"):
                    if path.exists():
                        path.unlink()
                self.respond("resources.json", [])
                result = self.up(**extra)
                self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertNotIn("ready:", result.stdout)
                self.assertNotIn("setup.sh", self.log("ssh.log"))
                self.assertIn("guard", (result.stdout + result.stderr).lower())
                deleted = bool(self.az_calls("group delete"))
                if not deleted:
                    self.assertTrue(self.state().get("id"),
                                    "an unguarded VM must either be deleted or remain recorded for azure-llm down")

    def test_failed_guard_arming_stops(self) -> None:
        result = self.up(FAKE_ARM_FAIL="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("guard: arming failed on the VM: supervisord did not start", result.stderr)

    def test_spot_eviction_during_setup_is_reported_and_cleaned(self) -> None:
        self.respond("resources.json", [])
        result = self.up(FAKE_EVICT="1", AZURE_LLM_LOST_MIN="0")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Azure evicted the spot VM", result.stdout)
        self.assertIn("the VM was evicted or deleted before the model answered", result.stderr)
        self.assertEqual(len(self.az_calls("group delete")), 1)
        self.assertEqual(self.state(), {})

    def test_status_reports_eviction_and_a_gone_group(self) -> None:
        self.record()
        (self.fake / "vm-evicted").touch()
        result = self.run_kit("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(": vm-gone,", result.stdout)
        self.assertIn("Azure evicted the spot VM (policy Delete)", result.stdout)
        self.assertEqual(self.az_calls("group delete"), [])  # status only reports
        (self.fake / "group-gone").touch()
        result = self.run_kit("status")
        self.assertIn("the guard deleted it", result.stdout)

    def test_an_az_error_is_never_read_as_an_eviction(self) -> None:
        self.record()
        result = self.run_kit("status", FAKE_VIEW_FLAKY="1")
        self.assertIn(": unknown,", result.stdout)
        self.assertNotIn("evicted", result.stdout)
        # Other "...NotFound" errors (subscription, host) are not the VM or its group being gone.
        (self.fake / "group-gone").touch()
        for error in ("ERROR: (SubscriptionNotFound) The subscription could not be found.", "ERROR: HostNotFound: management.azure.com",
                      "ERROR: (ParentResourceNotFound) Code: ParentResourceNotFound"):
            with self.subTest(error):
                result = self.run_kit("status", FAKE_VIEW_ERROR=error)
                self.assertIn(": unknown,", result.stdout)
                self.assertTrue(self.state())
        self.assertEqual(self.az_calls("group exists"), [])
        (self.fake / "group-gone").unlink()
        # Lost over SSH during up while az cannot read the VM: report and stop, never delete.
        (self.home / ".local/state/azure-llm/session").unlink()
        result = self.up(FAKE_LOSE_SSH="1", AZURE_LLM_LOST_MIN="0")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("has not answered over SSH", result.stderr)
        self.assertIn("(Azure: unknown", result.stderr)
        self.assertEqual(self.az_calls("group delete"), [])
        self.assertTrue(self.state())

    def test_status_reports_a_deallocated_vm_as_still_billing_storage(self) -> None:
        self.record()
        self.respond("instance-view.json", {"instanceView": {"statuses": [{"code": "PowerState/deallocated"}]}})
        result = self.run_kit("status")
        self.assertIn("the disk and public IP still bill", result.stdout)

    def test_down_deletes_the_group_and_reads_back_nothing_is_left(self) -> None:
        self.record()
        group = self.state()["id"]
        result = self.run_kit("down", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        delete = self.az_calls("group delete")[0]
        self.assertIn(f"-n {group} --yes --no-wait --force-deletion-types Microsoft.Compute/virtualMachines", delete)
        self.assertTrue(self.az_calls("group exists"))
        self.assertTrue(self.az_calls("resource list"))
        self.assertIn("no disk, NIC, public IP or other resource of the session is left", result.stdout)
        self.assertEqual(self.state(), {})

    def test_down_keeps_the_record_when_something_is_left(self) -> None:
        self.record()
        group = self.state()["id"]
        self.respond("resources.json", [{"type": "Microsoft.Network/publicIPAddresses", "name": "azure-llmPublicIP",
                                         "resourceGroup": "else", "tags": {"azure-llm-session": group}}])
        result = self.run_kit("down", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Microsoft.Network/publicIPAddresses azure-llmPublicIP", result.stderr)
        self.assertEqual(self.state()["id"], group)

    def test_down_checks_the_whole_subscription_or_says_it_could_not(self) -> None:
        self.record()
        group = self.state()["id"]
        # A configured default group never narrows the leftover check: a tagged disk elsewhere is still found.
        self.respond("resources.json", [{"type": "Microsoft.Compute/disks", "name": "osdisk", "resourceGroup": "elsewhere",
                                         "tags": {"azure-llm-session": group}}])
        result = self.run_kit("down", "--yes", AZURE_DEFAULTS_GROUP="other-rg")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Microsoft.Compute/disks osdisk", result.stderr)
        self.assertNotIn("-g other-rg", self.log("az.log"))
        self.assertTrue(self.state())
        # A failed list is reported as unverified, never as an empty list of leftovers.
        result = self.run_kit("down", "--yes", FAKE_LIST_FAIL="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("could not list the subscription's resources to check for leftovers", result.stderr)
        self.assertNotIn("these resources of the session remain", result.stderr)
        self.assertTrue(self.state())

    def test_down_keeps_the_record_while_the_group_still_exists(self) -> None:
        self.record()
        result = self.run_kit("down", "--yes", FAKE_GROUP_STAYS="1", AZURE_LLM_DELETE_POLLS="2")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("still exists", result.stderr)
        self.assertTrue(self.state())

    def test_down_needs_confirmation_and_a_session(self) -> None:
        result = self.run_kit("down", "--yes")
        self.assertIn("no recorded session", result.stderr)
        self.record()
        result = self.run_kit("down")
        self.assertIn("confirmation needs a terminal", result.stderr)
        self.assertEqual(self.az_calls("group delete"), [])

    def test_extend_moves_guard_backstop_and_tag_within_24_hours(self) -> None:
        self.record()
        deadline = int(self.state()["deadline"])
        result = self.run_kit("extend", "2", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(int(self.state()["deadline"]), deadline + 7200)
        self.assertIn(f"azure-llm {deadline + 7200}", self.log("ssh.log"))
        self.assertIn(f"--time {azure_profiles.guard_time(deadline + 7200)}", self.az_calls("vm auto-shutdown")[0])
        self.assertIn(f"tags.azure-llm-deadline={deadline + 7200}", self.az_calls("group update")[0])
        for hours in ("24", "0", "0.0", "-1"):
            with self.subTest(hours):
                result = self.run_kit("extend", hours, "--yes")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("within 23 h", result.stderr)
        # 1 h left + 22.5 h would pass 23 h from now: refused before anything moves.
        result = self.run_kit("extend", "22.5", "--yes")
        self.assertIn("the deadline stays within 23 h from now", result.stderr)
        self.assertEqual(int(self.state()["deadline"]), deadline + 7200)

    def test_extend_with_an_unknown_price_says_so(self) -> None:
        self.record(dph="?")
        result = self.run_kit("extend", "1", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("extend by 1 h: price unknown", result.stdout)
        self.assertNotIn("$0.00", result.stdout)

    def test_idle_updates_the_guard(self) -> None:
        self.record()
        result = self.run_kit("idle", "0")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state()["idle"], "0")
        self.assertIn("never when idle", result.stdout)

    def test_allow_ip_moves_the_ssh_rule(self) -> None:
        self.record()
        result = self.run_kit("allow-ip", AZURE_LLM_CALLER_IP="192.0.2.9")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("--source-address-prefixes 192.0.2.9/32", self.az_calls("network nsg rule update")[0])

    def test_quota_lists_spot_and_regular_per_size(self) -> None:
        result = self.run_kit("quota", "qwen4-heretic-q8-1m-a100")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Standard_NC24ads_A100_v4 spot: ok", result.stdout)
        self.assertIn("Standard_NC24ads_A100_v4 regular: quota StandardNCADSA100v4Family has 0 free vCPUs", result.stdout)

    def test_pi_sync_is_additive(self) -> None:
        agent = self.home / ".pi/agent"
        agent.mkdir(parents=True)
        (agent / "models.json").write_text(json.dumps({"providers": {"zai": {"apiKey": "keep-me"},
                                                                     "azure": {"apiKey": "mine"}}}))
        result = self.run_kit("pi-sync")
        self.assertEqual(result.returncode, 0, result.stderr)
        providers = json.loads((agent / "models.json").read_text())["providers"]
        self.assertEqual(providers["zai"], {"apiKey": "keep-me"})
        self.assertEqual(providers["azure"]["apiKey"], "mine")
        self.assertEqual(providers["azure"]["baseUrl"], f"http://127.0.0.1:{self.port}/v1")

    def test_logs_rejects_non_numeric_line_count_without_calling_ssh(self) -> None:
        """carbon-b F14: azure-llm logs must validate its line count instead of interpolating shell metacharacters."""
        self.record()
        for bad in ("40; touch /tmp/pwn", "$(id)", "abc", "-5", "10 20"):
            with self.subTest(bad=bad):
                res = self.run_kit("logs", bad)
                self.assertNotEqual(res.returncode, 0, f"accepted invalid line count {bad!r}")
                self.assertEqual(self.log("ssh.log"), "", f"ssh called for invalid line count {bad!r}")
        ok = self.run_kit("logs", "25")
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertIn("tail -n 25 /workspace/vast-llm/logs/server.log", self.log("ssh.log"))


class RemoteTests(unittest.TestCase):
    """tools/gpu/providers/azure/remote: the guard against a local fake IMDS + ARM, and the arming script."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="azure-guard-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.calls: list[tuple[str, str, str]] = []
        self.delete_status = 202
        self.events: list[dict[str, object]] = []
        self.token = "secret-token"
        tests = self

        class Handler(BaseHTTPRequestHandler):
            def reply(self, status: int, body: object) -> None:
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def handle_one(self, method: str) -> None:
                tests.calls.append((method, self.path, self.headers.get("Authorization", "") or self.headers.get("Metadata", "")))
                if self.path.startswith("/metadata/identity/oauth2/token"):
                    if self.headers.get("Metadata") != "true" or not tests.token:
                        return self.reply(400, {})
                    return self.reply(200, {"access_token": tests.token, "expires_in": "3599"})
                if self.path.startswith("/metadata/scheduledevents"):
                    return self.reply(200, {"DocumentIncarnation": 1, "Events": tests.events})
                if self.path == "/metrics":
                    return self.reply(503, {})
                if self.headers.get("Authorization") != f"Bearer {tests.token}":
                    return self.reply(401, {})
                if method == "GET" and self.path.startswith(f"/subscriptions/{SUB}/resourceGroups/azure-llm-x?"):
                    return self.reply(200, {"name": "azure-llm-x", "location": "northeurope"})
                if method == "DELETE":
                    return self.reply(tests.delete_status, {})
                return self.reply(404, {})

            def do_GET(self) -> None:
                self.handle_one("GET")

            def do_DELETE(self) -> None:
                self.handle_one("DELETE")

            def log_message(self, *args: object) -> None:
                pass

        port = serve(self, Handler)
        self.deadline = self.root / "deadline"
        self.group = f"/subscriptions/{SUB}/resourceGroups/azure-llm-x"
        self.env = {"PATH": os.environ["PATH"], "HOME": str(self.root),
                    "AZURE_LLM_GUARD_IMDS": f"http://127.0.0.1:{port}", "AZURE_LLM_GUARD_ARM": f"http://127.0.0.1:{port}",
                    "VAST_LLM_GUARD_DEADLINE": str(self.deadline), "VAST_LLM_GUARD_IDLE": str(self.root / "idle"),
                    "VAST_LLM_GUARD_METRICS": f"http://127.0.0.1:{port}/metrics", "VAST_LLM_GUARD_POLL": "0.05"}
        # On the VM, the shared watch.py is pushed next to azure_guard.py.
        self.remote = self.root / "remote"
        self.remote.mkdir()
        shutil.copy(REPO / "tools/gpu/remote/watch.py", self.remote)
        shutil.copy(KIT / "remote/azure_guard.py", self.remote)

    def guard(self, *args: str, group: str | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, "-I", str(self.remote / "azure_guard.py"), group or self.group, "azure-llm", *args],
                              env=self.env, text=True, capture_output=True, timeout=60)

    def logged(self, result: subprocess.CompletedProcess[str], action: str) -> dict[str, object]:
        return [json.loads(line) for line in result.stdout.splitlines() if f'"{action}"' in line][-1]

    def test_deletes_the_group_at_the_deadline_without_printing_the_token(self) -> None:
        self.deadline.write_text(str(int(time.time()) - 1))
        result = self.guard()
        self.assertEqual(result.returncode, 0, result.stderr)
        deletes = [(path, auth) for method, path, auth in self.calls if method == "DELETE"]
        self.assertEqual(deletes, [(f"{self.group}?api-version=2021-04-01&forceDeletionTypes=Microsoft.Compute/virtualMachines",
                                    "Bearer secret-token")])
        self.assertEqual(self.logged(result, "delete_group")["reason"], "deadline")
        self.assertNotIn("secret-token", result.stdout + result.stderr)

    def test_scheduled_preempt_deletes_the_group_before_the_deadline(self) -> None:
        self.deadline.write_text(str(int(time.time()) + 600))
        self.events = [{"EventId": "e1", "EventType": "Preempt", "Resources": ["azure-llm"], "NotBefore": "soon"}]
        result = self.guard()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.logged(result, "delete_group")["reason"], "spot-eviction")
        self.assertEqual(self.logged(result, "eviction_scheduled")["event"], "e1")

    def test_other_events_or_vms_do_not_trigger(self) -> None:
        self.deadline.write_text(str(int(time.time()) + 1))
        self.events = [{"EventId": "e2", "EventType": "Freeze", "Resources": ["azure-llm"]},
                       {"EventId": "e3", "EventType": "Preempt", "Resources": ["someone-else"]}]
        self.assertEqual(self.logged(self.guard(), "delete_group")["reason"], "deadline")

    def test_failed_delete_says_the_vm_still_bills(self) -> None:
        self.deadline.write_text("0")
        self.delete_status = 403
        result = self.guard()
        self.assertEqual(result.returncode, 1)
        self.assertEqual([m for m, *_ in self.calls if m == "DELETE"], ["DELETE"] * 3)
        self.assertIn("the VM still bills", result.stdout)

    def test_status_reads_its_group_with_the_managed_identity(self) -> None:
        result = self.guard("--status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('"reads_this_group": true', result.stdout)
        self.token = ""
        result = self.guard("--status")
        self.assertEqual(result.returncode, 1)
        self.assertIn('"reads_this_group": false', result.stdout)

    def test_bad_arguments_are_refused(self) -> None:
        result = self.guard(group="/subscriptions/x/resourceGroups/y; rm -rf /")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("usage", result.stderr)
        self.assertEqual(self.calls, [])

    def arm(self, *args: str) -> subprocess.CompletedProcess[str]:
        work = self.root / "work"
        (work / "supervisor").mkdir(parents=True, exist_ok=True)
        # A stand-in for vast-llm's sv.sh: no supervisord in the test.
        (work / "sv.sh").write_text('sv() { echo "$*" >> "$VAST_LLM_WORKDIR/sv.log"; [ "$1" != status ] || echo "vast_llm_guard RUNNING"; }\nsv_up() { :; }\n')
        return subprocess.run(["bash", str(KIT / "remote/arm-guard-azure.sh"), *args], env={**self.env, "VAST_LLM_WORKDIR": str(work)},
                              text=True, capture_output=True, timeout=30)

    def test_arming_writes_deadline_idle_and_the_azure_guard_program(self) -> None:
        result = self.arm(self.group, "azure-llm", "1765000000", "30")
        self.assertEqual(result.returncode, 0, result.stderr)
        work = self.root / "work"
        self.assertEqual((work / "deadline").read_text().strip(), "1765000000")
        self.assertEqual((work / "idle").read_text().strip(), "30")
        conf = (work / "supervisor/vast-llm-guard.conf").read_text()
        self.assertIn(f"azure_guard.py {self.group} azure-llm", conf)
        self.assertIn("[program:vast_llm_guard]", conf)
        for bad in (("/subscriptions/x/resourceGroups/y", "azure-llm", "1"), (self.group, "a b", "1"), (self.group, "azure-llm", "soon")):
            with self.subTest(bad):
                self.assertEqual(self.arm(*bad).returncode, 2)


class ComponentTests(unittest.TestCase):
    """The opt-in bootstrap component: file-only install of launcher, kit, config template and /azure package."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="azure-component-")
        self.addCleanup(temporary.cleanup)
        self.home = Path(temporary.name).resolve() / "home with spaces"
        self.home.mkdir()
        self.env = patch.dict(os.environ, {"HOME": str(self.home), "PI_CODING_AGENT_DIR": "", "AZURE_LLM_PORT": "18082"})
        self.env.start()
        self.addCleanup(self.env.stop)

    def install(self) -> None:
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        # Fail if the file-only component attempts any dependency, network or credential command.
        with contextlib.redirect_stdout(io.StringIO()), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            app.apply_install(components=["azure-llm"], dependencies=[], skip_dependency_install=True, deps_only=False)

    def test_opt_in_and_declared(self) -> None:
        component = MANIFEST["components"]["azure-llm"]
        self.assertEqual(component["kind"], "sync_gpu_kit")
        for platform in ("darwin", "linux", "default"):
            self.assertNotIn("azure-llm", MANIFEST["defaults"]["components"][platform])
        baseline = json.loads((REPO / "dotfiles/pi/.pi/agent/settings.json").read_text())
        self.assertIn({"source": "./packages/pi-gpu", "extensions": []}, baseline["packages"])  # the kits' package (#174)

    def test_install_is_file_only_idempotent_and_seeds_an_empty_pin(self) -> None:
        agent = self.home / ".pi/agent"
        agent.mkdir(parents=True)
        (agent / "models.json").write_text(json.dumps({"providers": {"zai": {"apiKey": "keep-me"}}}))
        self.install()
        code = self.home / ".local/share/azure-llm"
        for name, (source, executable) in gpu_install.files("azure-llm").items():
            self.assertEqual((code / name).read_bytes(), (REPO / source).read_bytes(), name)
            self.assertEqual(bool((code / name).stat().st_mode & 0o111), executable, name)
        # The generic layer's files, never another provider's code (no cross-provider reach-over).
        self.assertFalse((code / "lib/vast_profiles.py").exists())
        self.assertFalse((code / "remote/guard.py").exists())
        for name in gpu_install.PACKAGE:
            self.assertEqual((agent / "packages/pi-gpu" / name).read_bytes(),
                             (REPO / "pi-packages/pi-gpu" / name).read_bytes())
        # The shared runner its index.ts imports comes with the kit (pi-packages/pi-gpu/test/test_one_kit_home.py loads it).
        self.assertEqual((agent / "packages/pi-gpu/gpu-job.ts").read_bytes(),
                         (REPO / "pi-packages/pi-gpu/gpu-job.ts").read_bytes())
        settings = json.loads((agent / "settings.json").read_text())
        self.assertIn({"source": "./packages/pi-gpu", "extensions": ["index.ts"]}, settings["packages"])
        models = json.loads((agent / "models.json").read_text())["providers"]
        self.assertEqual(models["zai"], {"apiKey": "keep-me"})
        self.assertEqual(models["azure"]["baseUrl"], "http://127.0.0.1:18082/v1")
        config = self.home / ".config/azure-llm/config.toml"
        self.assertEqual(stat.S_IMODE(config.stat().st_mode), 0o600)
        self.assertEqual(tomllib.loads(config.read_text()), {"subscription": "", "subscription_name": ""})
        self.assertFalse((self.home / ".local/state/azure-llm").exists())
        self.assertEqual(gpu_install.plan(REPO, self.home, "azure-llm"), [])
        # The user's pin is never overwritten.
        config.write_text(f'subscription = "{SUB}"\nsubscription_name = "{SUB_NAME}"\n')
        self.install()
        self.assertIn(SUB, config.read_text())
        # The installed launcher works without the checkout (its own copies of the generic layer's pieces).
        result = subprocess.run([str(self.home / ".local/bin/azure-llm"), "profiles"], env={**os.environ, "PATH": os.environ["PATH"]},
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("qwen4-heretic-fp8-1m-pro6000", result.stdout)
        result = subprocess.run([sys.executable, "-I", str(code / "lib/azure_profiles.py"), "manifest", "qwen4-heretic-q8-1m-a100"],
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_default_pi_sync_keeps_the_azure_package_enabled(self) -> None:
        self.install()
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            app.apply_install(components=["pi"], dependencies=[], skip_dependency_install=True, deps_only=False)
        settings = json.loads((self.home / ".pi/agent/settings.json").read_text())
        self.assertIn({"source": "./packages/pi-gpu", "extensions": ["index.ts"]}, settings["packages"])
        self.assertNotIn({"source": "./packages/pi-gpu", "extensions": []}, settings["packages"])

    def test_modified_installed_file_is_preserved(self) -> None:
        self.install()
        launcher = self.home / ".local/share/azure-llm/azure-llm"
        launcher.write_text("# mine\n")
        with self.assertRaises(ValueError):
            gpu_install.plan(REPO, self.home, "azure-llm")


PI_GPU_INDEX = REPO / "pi-packages/pi-gpu/index.ts"
# mux backend --json answers rex; mux-job's `run` runs the job in the foreground (as the real one, from its own
# environment: the job sees only what the runner's allowlist passes), `status` answers from the recorded state.
FAKE_MUX = r"""#!/usr/bin/env bash
echo '{"backend": "rex"}'
"""
FAKE_MUX_JOB = r"""#!/usr/bin/env bash
dir=${FAKE_MUX_DIR:?}; mkdir -p "$dir"
action=$1 name=$2; shift 2
case "$action" in
  run) if [ -f "$dir/$name.state" ] && [ "$(cat "$dir/$name.state")" = running ]; then
         echo "mux-job run: $name is still running" >&2
         exit 1
       fi
       while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done; shift
       "$@" >"$dir/$name.out" 2>&1; echo done >"$dir/$name.state" ;;
  status) [ -f "$dir/$name.state" ] || { echo "mux-job status: no job named $name" >&2; exit 1; }
          printf '{"jobs": [{"name": "%s", "state": "%s"}]}\n' "$name" "$(cat "$dir/$name.state")" ;;
  stop) [ -f "$dir/$name.state" ] || { echo "$name: no such job"; exit 1; }
        if [ -n "${FAKE_MUX_STOP_FAIL:-}" ]; then echo "$name: failed to stop" >&2; exit 1; fi
        echo stopped >"$dir/$name.state" ;;
esac
"""
FAKE_LAUNCHER = r"""#!/usr/bin/env bash
# Its knobs are AZURE_LLM_* so that they reach a job (the runner passes the kit's prefix, not FAKE_*).
echo "fake azure-llm $*" >> "$AZURE_LLM_FAKE_LOG"
exit "${AZURE_LLM_FAKE_RC:-0}"
"""
PI_AZURE_DRIVER = r"""
import { pathToFileURL } from "node:url";
const [, , index, command] = process.argv;
const handlers = new Map();
const commands = new Map();
const notices = [];
const switches = [];
const pi = {
  on: (name, handler) => handlers.set(name, handler),
  registerCommand: (name, definition) => commands.set(name, definition),
  setModel: async (model) => { switches.push(model.id); },
};
const ctx = {
  hasUI: true,
  cwd: process.cwd(),
  ui: { setWidget() {}, notify: (message, level = "info") => notices.push({ message, level }), confirm: async () => true },
  modelRegistry: { find: (provider, id) => (provider === "azure" && id ? { provider, id } : undefined) },
};
(await import(pathToFileURL(index).href)).default(pi);
await commands.get("gpu").handler(`azure ${command}`, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await new Promise(resolve => setTimeout(resolve, 300));
await handlers.get("session_shutdown")({}, ctx);
process.stdout.write(JSON.stringify({ notices, switches }) + "\n");
process.exit(0);
"""


@unittest.skipUnless(shutil.which("node"), "node runs the Pi extension offline")
class AzurePiExtensionTests(unittest.TestCase):
    """/gpu azure with offline fakes: up passes spot or on-demand to the launcher and switches to the profile's served
    model only on success."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="azure-pi-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.home = self.root / "home"
        self.fakes = self.root / "fakes"
        for path in (self.home / ".local/bin", self.fakes):
            path.mkdir(parents=True)
        for path, body in ((self.home / ".local/bin/azure-llm", FAKE_LAUNCHER), (self.fakes / "mux", FAKE_MUX),
                           (self.fakes / "mux-job", FAKE_MUX_JOB)):
            path.write_text(body)
            path.chmod(0o755)
        # The installed kit /gpu finds: its Python member (the provider interface) next to its receipt.
        code = self.home / ".local/share/azure-llm"
        (code / "lib").mkdir(parents=True)
        shutil.copy(REPO / "tools/gpu/lib/gpu.py", code / "lib/gpu.py")
        (code / ".loomatic-managed.json").write_text("{}")
        self.calls = self.root / "calls.log"
        self.driver = self.root / "drive-azure.mjs"
        self.driver.write_text(PI_AZURE_DRIVER)

    def run_extension(self, command: str, *, rc: str = "0", **extra_env: str) -> dict:
        env = {**os.environ, "HOME": str(self.home), "PATH": f"{self.fakes}:{os.environ['PATH']}",
               "AZURE_LLM_PROFILES": str(KIT / "profiles.json"), "AZURE_LLM_VAST_PROFILES": str(REPO / "tools/gpu/providers/vast/profiles.json"),
               "AZURE_LLM_FAKE_RC": rc, "AZURE_LLM_FAKE_LOG": str(self.calls),
               "FAKE_MUX_DIR": str(self.root / "mux"), **extra_env}
        result = subprocess.run(["node", str(self.driver), str(PI_GPU_INDEX), command], env=env,
                                text=True, capture_output=True, timeout=90)
        self.assertEqual(result.returncode, 0, result.stderr[-2000:])
        return json.loads(result.stdout)

    def test_up_spot_switches_to_the_served_model_on_success(self) -> None:
        out = self.run_extension("up qwen4-heretic-fp8-1m-pro6000 2")
        self.assertEqual(out["switches"], ["qwen4-35b-a3b-heretic-fp8-1m"])
        self.assertEqual(self.calls.read_text().strip(), "fake azure-llm up qwen4-heretic-fp8-1m-pro6000 --hours 2 --yes")

    def test_up_on_demand_with_a_size(self) -> None:
        self.run_extension("up qwen4-heretic-q8-1m-pro6000 1 --on-demand --size Standard_NC36ds_xl_RTXPRO6000BSE_v6")
        self.assertEqual(self.calls.read_text().strip(), "fake azure-llm up qwen4-heretic-q8-1m-pro6000 --hours 1 "
                                                         "--on-demand --size Standard_NC36ds_xl_RTXPRO6000BSE_v6 --yes")

    def test_failed_up_keeps_the_model(self) -> None:
        out = self.run_extension("up qwen4-heretic-fp8-1m-pro6000 2", rc="1")
        self.assertEqual(out["switches"], [])
        self.assertEqual([item["level"] for item in out["notices"]], ["warning"])

    def test_down_runs_as_a_tracked_job(self) -> None:
        out = self.run_extension("down")
        self.assertEqual(self.calls.read_text().strip(), "fake azure-llm down --yes")
        log = (self.home / ".local/state/azure-llm/job.log").read_text()
        self.assertIn("[azure-llm] exit 0", log)  # ran under the job wrapper (mux-job), not a timed execFile
        self.assertEqual([item["level"] for item in out["notices"]], ["info"])
        out = self.run_extension("down", rc="1")
        self.assertEqual([item["level"] for item in out["notices"]], ["warning"])

    def test_down_keeps_running_job_record_and_still_runs_down_when_stop_fails(self) -> None:
        """fable-b #8: /gpu azure down must keep job.json while mux-job stop fails and still run azure-llm down --yes."""
        state = self.home / ".local/state/azure-llm"
        state.mkdir(parents=True, exist_ok=True)
        job_path = state / "job.json"
        job_path.write_text(json.dumps({
            "run": "azure-llm-1-2",
            "job": "azure-llm",
            "backend": "rex",
            "command": "up",
            "args": ["up", "qwen4-heretic-fp8-1m-pro6000", "--hours", "2", "--yes"],
        }))
        mux_dir = self.root / "mux"
        mux_dir.mkdir(parents=True, exist_ok=True)
        (mux_dir / "azure-llm.state").write_text("running\n")
        self.run_extension("down", FAKE_MUX_STOP_FAIL="1")
        self.assertTrue(job_path.exists(), "running job record must not be deleted before mux-job stop succeeds")
        self.assertTrue(self.calls.exists(), "azure-llm down --yes must still execute when mux-job run is busy")
        self.assertIn("fake azure-llm down --yes", self.calls.read_text())

    def test_bad_up_is_refused_without_calling_the_launcher(self) -> None:
        for command in ("up nope 2", "up qwen4-heretic-fp8-1m-pro6000 30", "up qwen4-heretic-fp8-1m-pro6000 24",
                        "up qwen4-heretic-fp8-1m-pro6000 23.5", "extend 24", "extend 0", "up qwen4-heretic-fp8-1m-pro6000 2 --size Standard_NC24ads_A100_v4",
                        "up qwen4-heretic-fp8-1m-pro6000 2 --fast"):
            with self.subTest(command):
                out = self.run_extension(command)
                self.assertEqual([item["level"] for item in out["notices"]], ["error"])
        self.assertFalse(self.calls.exists())


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
"""Hermetic vast-llm checks: fake vastai/ssh/scp, temporary HOME; no network, credentials or paid resources."""
from __future__ import annotations

import contextlib
import io
import json
import os
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

REPO = Path(__file__).resolve().parents[3]
KIT = REPO / "tools/gpu/providers/vast"
FP8 = "qwen4-heretic-fp8-1m-1xpro6000"  # the profile with orchestrator and lane Pi aliases
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
sys.dont_write_bytecode = True  # importing source modules below must not dirty either checkout lib
import vast_profiles  # noqa: E402
import gpu_install  # noqa: E402
from bootstrap import BootstrapApp  # noqa: E402
import bytecode_snapshot  # noqa: E402

REMOTE = REPO / "tools/gpu/remote"  # the shared instance scripts
LIBS = (REPO / "tools/gpu/lib", REPO / "tools/gpu/providers/colab/lib", KIT / "lib")

FAKE_VASTAI = r"""#!/usr/bin/env bash
# Logs every call; answers from $FAKE/responses/<subcommand>.json.
printf '%s\n' "$*" >> "$FAKE/vastai.log"
case "$1 $2" in
  "search offers") cat "$FAKE/responses/offers.json" ;;
  "create instance")
    if [ -n "${FAKE_CREATE_FAIL:-}" ]; then echo "${FAKE_CREATE_ERR:-Read timed out}" >&2; exit 1; fi
    cat "$FAKE/responses/create.json" ;;
  "show instance") cat "$FAKE/responses/instance.json" ;;
  "show instances")
    if [ -n "${FAKE_SHOW_INSTANCES_FAIL:-}" ]; then echo "API unreachable" >&2; exit 1; fi
    if [ -n "${FAKE_SHOW_INSTANCES_RAW:-}" ]; then printf '%s\n' "$FAKE_SHOW_INSTANCES_RAW"; exit 0; fi
    cat "$FAKE/responses/instances.json" ;;
  "destroy instance")
    if [ -n "${FAKE_DESTROY_FAIL:-}" ]; then echo "destroy API error" >&2; exit 1; fi
    echo '{"success": true}' ;;
  "attach ssh"*) echo '{"success": true}' ;;
  "ssh-url "*) echo 'ssh://root@ssh9.vast.example:41234' ;;
  *) echo "unexpected vastai call: $*" >&2; exit 9 ;;
esac
"""

FAKE_SSH = r"""#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/ssh.log"
case "$*" in
  *"bash /workspace/vast-llm/arm-guard.sh"*)
    # supervisorctl reports errors on stdout (first real run: no supervisord in SSH launch mode)
    if [ -n "${FAKE_ARM_FAIL:-}" ]; then echo "unix:///var/run/supervisor.sock no such file"; exit 7; fi ;;
  *probe.sh*) cat "$FAKE/responses/probe.txt" ;;
  *"guard.py"*"--status"*) exit "${FAKE_GUARD_RC:-0}" ;;
  *"v1/chat/completions"*) echo "200 11.234" ;;
  *"status vast_llm"*)  # one line of responses/sv-status.txt per call, the last one repeated
    if [ -f "$FAKE/responses/sv-status.txt" ]; then
      n=$(( $(cat "$FAKE/sv-calls" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$FAKE/sv-calls"
      total=$(wc -l < "$FAKE/responses/sv-status.txt")
      sed -n "$(( n < total ? n : total ))p" "$FAKE/responses/sv-status.txt"
    fi ;;
  *nvidia-smi*) cat "$FAKE/responses/snapshot.txt" 2>/dev/null || exit 255 ;;
  *"-f"*"-L"*)
    if [ -n "${FAKE_TUNNEL_STDERR:-}" ]; then echo "$FAKE_TUNNEL_STDERR" >&2; fi ;;
esac
exit 0
"""

FAKE_SCP = r"""#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/scp.log"
mkdir -p "$FAKE/pushed"
for arg in "$@"; do [ -f "$arg" ] && cp "$arg" "$FAKE/pushed/"; done
exit 0
"""

PROBE_READY = "build=done\ndownload=done\nmodel_bytes=199707322304\nserver=ready\nguard=RUNNING\n"


def closed_port(test: unittest.TestCase) -> int:
    """A port on 127.0.0.1 where nothing listens, held for the test: a bound socket that never listens refuses
    every connection, and no other process can bind the port meanwhile (a port freed and reused races)."""
    holder = socket.socket()
    test.addCleanup(holder.close)
    holder.bind(("127.0.0.1", 0))
    return holder.getsockname()[1]


class KitTestCase(unittest.TestCase):
    """Temporary HOME, fake vastai/ssh/scp and helpers; no tests of its own."""

    def setUp(self) -> None:
        self.bytecode = bytecode_snapshot.snapshot(*LIBS)
        temporary = tempfile.TemporaryDirectory(prefix="vast-llm-tests-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.home = self.root / "home with spaces"
        self.home.mkdir()
        self.fake = self.root / "fake"
        (self.fake / "responses").mkdir(parents=True)
        # vast-llm uses python3 -I for its source helpers. Isolated mode ignores PYTHONDONTWRITEBYTECODE,
        # so put a test-only -B wrapper first in PATH to keep helper imports from writing into the checkout.
        python_bin = self.root / "python-bin"
        python_bin.mkdir()
        python3 = python_bin / "python3"
        python3.write_text(f"#!/bin/sh\nexec {shlex.quote(sys.executable)} -B \"$@\"\n")
        python3.chmod(0o755)
        for name, body in (("vastai", FAKE_VASTAI), ("ssh", FAKE_SSH), ("scp", FAKE_SCP)):
            path = self.fake / name
            path.write_text(body)
            path.chmod(0o755)
        self.respond("offers.json", [{"id": 4242, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920,
                                      "dph_total": 5.5, "inet_down": 2000, "reliability": 0.995,
                                      "cuda_max_good": 12.8, "geolocation": "US"}])
        self.respond("create.json", {"success": True, "new_contract": 777})
        self.respond("instance.json", {"id": 777, "actual_status": "running", "dph_total": 5.5})
        self.respond("instances.json", [])
        (self.fake / "responses/probe.txt").write_text(PROBE_READY)
        self.port = closed_port(self)  # the tunnel's port: nothing listens until a test serves on its own
        self.env = {"HOME": str(self.home), "PATH": f"{python_bin}:{os.environ['PATH']}", "FAKE": str(self.fake),
                    "VAST_LLM_VASTAI": str(self.fake / "vastai"), "VAST_LLM_SSH": str(self.fake / "ssh"),
                    "VAST_LLM_SCP": str(self.fake / "scp"), "VAST_LLM_POLL": "0", "VAST_LLM_PORT": str(self.port)}

    def tearDown(self) -> None:
        # What this test wrote, not what an ordinary run (a bootstrap install) left before it.
        self.assertEqual(bytecode_snapshot.written(self.bytecode, *LIBS), [],
                         "Vast tests must not write bytecode into the checkout")

    def respond(self, name: str, value: object) -> None:
        (self.fake / "responses" / name).write_text(json.dumps(value))

    def run_kit(self, *args: str, stdin: str = "") -> subprocess.CompletedProcess[str]:
        return subprocess.run([str(KIT / "vast-llm"), *args], env=self.env, input=stdin, text=True,
                              capture_output=True, timeout=60)

    def log(self, name: str) -> str:
        path = self.fake / name
        return path.read_text() if path.exists() else ""

    def state(self) -> dict[str, str]:
        path = self.home / ".local/state/vast-llm/instance"
        if not path.exists():
            return {}
        return dict(line.split("=", 1) for line in path.read_text().splitlines())

    def init_key(self) -> None:
        result = self.run_kit("init-key")
        self.assertEqual(result.returncode, 0, result.stderr)



class VastLlmTests(KitTestCase):
    # --- profiles -------------------------------------------------------------------------------

    def test_repository_profiles_are_valid_and_consistent(self) -> None:
        doc = vast_profiles.load(KIT / "profiles.json")
        for name in doc["profiles"]:
            env = vast_profiles.env(doc, name)
            manifest = vast_profiles.manifest(doc, name)
            self.assertEqual(int(env["MODEL_BYTES"]), sum(item["bytes"] for item in manifest["files"]))
            self.assertIn(env["MODEL_ENTRY"], {item["path"] for item in manifest["files"]})
            self.assertEqual(int(env["CTX"]) % int(env["SLOTS"]), 0)

    def test_invalid_profiles_fail_closed(self) -> None:
        good = json.loads((KIT / "profiles.json").read_text())
        good_catalog = json.loads((REPO / "tools/gpu/catalog/catalog.json").read_text())
        profile = next(iter(good["profiles"]))
        model = good["profiles"][profile]["model"]
        catalog_cases = {
            "unpinned revision": lambda c: c["models"][model].update(revision="main"),
            "bad checksum": lambda c: c["models"][model]["files"][0].update(sha256="x"),
            "path escape": lambda c: c["models"][model]["files"][0].update(path="../etc/passwd"),
            "entry outside files": lambda c: c["models"][model].update(entry="other.gguf"),
            "no Pi name": lambda c: c["models"][model]["pi"].pop("name"),
        }
        for label, mutate in catalog_cases.items():
            with self.subTest(label):
                catalog = json.loads(json.dumps(good_catalog))
                mutate(catalog)
                path = self.root / "catalog.json"
                path.write_text(json.dumps(catalog))
                with self.assertRaises(ValueError):
                    vast_profiles.load(KIT / "profiles.json", path)
        cases = {
            "models outside the catalog": lambda d: d.update(models={}),
            "unknown model": lambda d: d["profiles"][profile].update(model="nope"),
            "reserved server flag": lambda d: d["profiles"][profile]["server_args"].extend(["--host", "0.0.0.0"]),
            "disk too small": lambda d: d["profiles"][profile].update(disk_gb=10),
            "unknown runtime": lambda d: d["profiles"][profile].update(runtime="nightly"),
            "bad arch list": lambda d: d["profiles"][profile].update(cuda_arch="86;foo"),
            "vllm reserved flag": lambda d: d["profiles"]["huihui-nvfp4-1xa100"]["server_args"].extend(["--max-model-len", "4096"]),
            "vllm without uv pin": lambda d: d["runtimes"]["vllm-0.32.0"].pop("uv"),
            "unknown runtime kind": lambda d: d["runtimes"]["vllm-0.32.0"].update(kind="tgi"),
            "server_env injection": lambda d: d["profiles"]["huihui-nvfp4-1m-1xa100-80"]["server_env"].update(X="1; rm -rf /"),
            "served name of two models": lambda d: d["profiles"]["awq-1xa100"].update(served="huihui-qwen3.8-abl-nvfp4"),
            "zero bandwidth floor": lambda d: d["profiles"][profile].update(min_inet_down=0),
            "text bandwidth floor": lambda d: d["profiles"][profile].update(min_inet_down="2000"),
            "boolean bandwidth floor": lambda d: d["profiles"][profile].update(min_inet_down=True),
            "alias on llama.cpp": lambda d: d["profiles"]["qwen4-heretic-q8-1m-1x80gb"].update(
                pi_aliases=[{"suffix": "lane", "label": "lane", "context_window": 262144}]),
            "alias window above the slot": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(context_window=1048577),
            "zero alias window": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(context_window=0),
            "boolean alias window": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(context_window=True),
            "text alias window": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(context_window="262144"),
            "uppercase alias suffix": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(suffix="Lane"),
            "alias suffix with a space": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(suffix="la ne"),
            "alias suffix with a dash": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(suffix="la-ne"),
            "alias label injection": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(label="lane; rm"),
            "alias without label": lambda d: d["profiles"][FP8]["pi_aliases"][1].pop("label"),
            "alias extra key": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(id="x"),
            "duplicate alias suffix": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(suffix="orch"),
            "empty alias list": lambda d: d["profiles"][FP8].update(pi_aliases=[]),
            "alias list not a list": lambda d: d["profiles"][FP8].update(pi_aliases={"suffix": "lane"}),
            "alias that is a served name of the same model": lambda d: d["profiles"].update(
                {"fp8-lane-copy": {**{k: v for k, v in d["profiles"][FP8].items() if k != "pi_aliases"},
                                   "served": "qwen4-35b-a3b-heretic-fp8-1m-lane"}}),
            "alias that is another model's served name": lambda d: d["profiles"]["huihui-fp8v2-1m-1xpro6000"].update(
                served="qwen4-35b-a3b-heretic-fp8",
                pi_aliases=[{"suffix": "1m", "label": "copy", "context_window": 262144}]),
            # Neon 1: an explicit null must not pass as "no aliases" and crash served_names() later.
            "null alias list": lambda d: d["profiles"][FP8].update(pi_aliases=None),
            # Neon 3: profiles sharing a served name declare identical pi_aliases (or none).
            "same served name, alias with another label": lambda d: d["profiles"].update(
                {"fp8-copy": {**json.loads(json.dumps(d["profiles"][FP8])),
                              "pi_aliases": [{"suffix": "orch", "label": "orchestrator", "context_window": 1048576},
                                             {"suffix": "lane", "label": "worker", "context_window": 262144}]}}),
            "same served name, alias with another window": lambda d: d["profiles"].update(
                {"fp8-copy": {**json.loads(json.dumps(d["profiles"][FP8])),
                              "pi_aliases": [{"suffix": "orch", "label": "orchestrator", "context_window": 1048576},
                                             {"suffix": "lane", "label": "lane", "context_window": 131072}]}}),
            "same served name without the aliases": lambda d: d["profiles"].update(
                {"fp8-copy": {k: v for k, v in d["profiles"][FP8].items() if k != "pi_aliases"}}),
            # Neon 4: served must be a string; counts must be whole numbers, not booleans.
            "null served name": lambda d: d["profiles"][profile].update(served=None),
            "numeric served name": lambda d: d["profiles"][profile].update(served=7),
            "boolean disk_gb": lambda d: d["profiles"][profile].update(disk_gb=True),
            "boolean ctx_per_slot": lambda d: d["profiles"][profile].update(ctx_per_slot=True),
            "boolean slots": lambda d: d["profiles"][profile].update(slots=True),
            # Neon 5: plain words separated by single spaces; a window Pi can show in k.
            "alias label with a trailing space": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(label="lane "),
            "alias label with doubled spaces": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(label="big  lane"),
            "alias label over 32 characters": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(label="l" * 33),
            "alias window under 1024": lambda d: d["profiles"][FP8]["pi_aliases"][1].update(context_window=1023),
            # Opus 1 / Neon 2: the container RAM floor is a positive whole number of GB.
            "zero container RAM": lambda d: d["profiles"][FP8].update(min_container_ram_gb=0),
            "text container RAM": lambda d: d["profiles"][FP8].update(min_container_ram_gb="96"),
            "boolean container RAM": lambda d: d["profiles"][FP8].update(min_container_ram_gb=True),
            "fractional container RAM": lambda d: d["profiles"][FP8].update(min_container_ram_gb=95.5),
        }
        for label, mutate in cases.items():
            with self.subTest(label):
                doc = json.loads(json.dumps(good))
                mutate(doc)
                path = self.root / "profiles.json"
                path.write_text(json.dumps(doc))
                with self.assertRaises(ValueError):
                    vast_profiles.load(path)

    def test_vllm_nightly_wheels_runtime(self) -> None:
        good = json.loads((KIT / "profiles.json").read_text())
        commit = "68a112a427a1fce0dfd9448b6ace7e43ba76e5d2"
        sha = "6e43a6dfb7d8d92cfcc504a7a2dbb6e6b87fbeb2e98e0717abdafde56b9ff413"
        nightly = {"kind": "vllm", "version": "0.35.0rc1.dev305+g68a112a42", "wheels": commit,
                   "wheels_sha256": sha, "uv": "0.13.0"}
        doc_data = json.loads(json.dumps(good))
        doc_data["runtimes"]["vllm-nightly"] = nightly
        path = self.root / "profiles.json"
        path.write_text(json.dumps(doc_data))
        doc = vast_profiles.load(path)
        plain_env = vast_profiles.env(doc, "huihui-nvfp4-1xa100")
        self.assertEqual(plain_env["VLLM_WHEELS"], "")
        self.assertEqual(plain_env["VLLM_WHEEL_SHA256"], "")
        os.environ["VAST_LLM_RUNTIME"] = "vllm-nightly"
        self.addCleanup(os.environ.pop, "VAST_LLM_RUNTIME", None)
        env = vast_profiles.env(doc, "huihui-nvfp4-1xa100")
        self.assertEqual(env["VLLM_WHEELS"], commit)
        self.assertEqual(env["VLLM_WHEEL_SHA256"], sha)
        self.assertEqual(env["VLLM_VERSION"], nightly["version"])
        bad_cases = {
            "short wheels commit": lambda r: r.update(wheels="68a112a42"),
            "mismatched +g hash": lambda r: r.update(version="0.35.0rc1.dev305+gdeadbeef0"),
            "missing version with wheels": lambda r: r.pop("version"),
            "plain version with wheels": lambda r: r.update(version="0.35.0"),
            "missing wheels_sha256": lambda r: r.pop("wheels_sha256"),
            "empty wheels_sha256": lambda r: r.update(wheels_sha256=""),
            "short wheels_sha256": lambda r: r.update(wheels_sha256=sha[:63]),
            "uppercase wheels_sha256": lambda r: r.update(wheels_sha256=sha.upper()),
            "non-hex wheels_sha256": lambda r: r.update(wheels_sha256="z" * 64),
        }
        for label, mutate in bad_cases.items():
            with self.subTest(label):
                bad = json.loads(json.dumps(doc_data))
                mutate(bad["runtimes"]["vllm-nightly"])
                path.write_text(json.dumps(bad))
                with self.assertRaises(ValueError):
                    vast_profiles.load(path)
        with self.subTest("missing version without wheels"):
            bad = json.loads(json.dumps(good))
            bad["runtimes"]["vllm-0.32.0"].pop("version")
            path.write_text(json.dumps(bad))
            with self.assertRaises(ValueError):
                vast_profiles.load(path)
        with self.subTest("wheels_sha256 without wheels"):
            bad = json.loads(json.dumps(good))
            bad["runtimes"]["vllm-0.32.0"]["wheels_sha256"] = sha
            path.write_text(json.dumps(bad))
            with self.assertRaises(ValueError):
                vast_profiles.load(path)
        # Opus 3: the wheel pin is vLLM's; on llama.cpp it would only mislabel the runtime.
        for label, fields in (("wheels on llama.cpp", {"wheels": commit, "wheels_sha256": sha}),
                              ("wheels alone on llama.cpp", {"wheels": commit}),
                              ("wheels_sha256 alone on llama.cpp", {"wheels_sha256": sha})):
            with self.subTest(label):
                bad = json.loads(json.dumps(good))
                bad["runtimes"]["llama.cpp-v1.1.1"].update(fields)
                path.write_text(json.dumps(bad))
                with self.assertRaises(ValueError):
                    vast_profiles.load(path)

    def test_runtime_label_follows_the_runtime_kind_first(self) -> None:
        # Opus 3: a stray VLLM_WHEELS never turns a llama.cpp build into "nightly wheel".
        script = (f"source <(sed -n '/^runtime_label() {{/,/^}}/p' {json.dumps(str(KIT / 'vast-llm'))}); "
                  "RUNTIME=r CUDA_ARCH='86;89'; "
                  "RUNTIME_KIND=llama.cpp VLLM_WHEELS=abcdef0123456789; runtime_label; "
                  "RUNTIME_KIND=vllm; runtime_label; VLLM_WHEELS=''; runtime_label")
        result = subprocess.run(["bash", "-c", script], capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines(), ["r (build sm_86,sm_89)", "r (nightly wheel abcdef012345, prebuilt)",
                                                      "r (pip, prebuilt)"])

    def test_pi_aliases_are_extra_served_names_of_one_profile(self) -> None:
        doc = vast_profiles.load(KIT / "profiles.json")
        self.assertEqual([n for n, p in doc["profiles"].items() if "pi_aliases" in p], [FP8])
        env = vast_profiles.env(doc, FP8)
        self.assertEqual(env["SERVED"], "qwen4-35b-a3b-heretic-fp8-1m")
        self.assertEqual(env["SERVED_ALIASES"], "qwen4-35b-a3b-heretic-fp8-1m-orch qwen4-35b-a3b-heretic-fp8-1m-lane")
        self.assertEqual(vast_profiles.env(doc, "qwen4-heretic-q8-1m-1x80gb")["SERVED_ALIASES"], "")
        # A window equal to the slot is allowed; the same suffixes on another vLLM profile give other names.
        data = json.loads((KIT / "profiles.json").read_text())
        data["profiles"]["huihui-fp8v2-1m-1xpro6000"]["pi_aliases"] = [{"suffix": "lane", "label": "lane", "context_window": 1010000}]
        path = self.root / "profiles.json"
        path.write_text(json.dumps(data))
        other = vast_profiles.load(path)
        self.assertEqual(vast_profiles.env(other, "huihui-fp8v2-1m-1xpro6000")["SERVED_ALIASES"], "huihui-qwen3.8-abl-fp8-v2-1m-lane")
        # Neon 1: served_names() and provider() treat a null list (never loaded: load() rejects it) as none.
        self.assertEqual(vast_profiles.served_names({"model": "m", "pi_aliases": None}), ["m"])
        nulled = json.loads(json.dumps(doc))
        nulled["profiles"][FP8]["pi_aliases"] = None
        ids = [m["id"] for m in vast_profiles.provider(nulled, "18081")["models"]]
        self.assertNotIn("qwen4-35b-a3b-heretic-fp8-1m-lane", ids)
        # Neon 3: the same served name on other hardware with identical aliases is one Pi model per name.
        data = json.loads((KIT / "profiles.json").read_text())
        data["profiles"]["fp8-copy"] = {**json.loads(json.dumps(data["profiles"][FP8])), "ctx_per_slot": 524288,
                                        "pi_aliases": [{"suffix": "orch", "label": "orchestrator", "context_window": 524288},
                                                       {"suffix": "lane", "label": "lane", "context_window": 262144}]}
        path.write_text(json.dumps(data))
        with self.assertRaises(ValueError):  # identical means identical, windows included
            vast_profiles.load(path)
        data["profiles"]["fp8-copy"]["pi_aliases"] = data["profiles"][FP8]["pi_aliases"]
        data["profiles"]["fp8-copy"]["ctx_per_slot"] = 1048576
        path.write_text(json.dumps(data))
        twin = vast_profiles.load(path)
        models = [m for m in vast_profiles.provider(twin, "18081")["models"] if m["id"].startswith("qwen4-35b-a3b-heretic-fp8-1m")]
        self.assertEqual([m["id"] for m in models], ["qwen4-35b-a3b-heretic-fp8-1m", "qwen4-35b-a3b-heretic-fp8-1m-orch",
                                                     "qwen4-35b-a3b-heretic-fp8-1m-lane"])
        self.assertEqual(models[2]["name"], "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) lane 256k")
        # Neon 5: plain multi-word labels pass; an alias named like the bare model id still shows its window.
        data = json.loads((KIT / "profiles.json").read_text())
        data["profiles"][FP8]["pi_aliases"][1]["label"] = "Lane 2 of 7"
        data["profiles"][FP8]["pi_aliases"][1]["context_window"] = 1024
        path.write_text(json.dumps(data))
        labelled = {m["id"]: m for m in vast_profiles.provider(vast_profiles.load(path), "18081")["models"]}
        self.assertTrue(labelled["qwen4-35b-a3b-heretic-fp8-1m-lane"]["name"].endswith(" Lane 2 of 7 1k"))
        data = json.loads((KIT / "profiles.json").read_text())
        data["profiles"][FP8]["served"] = "qwen4-35b-a3b-heretic"  # its alias -bf16 is the bare model id
        data["profiles"][FP8]["pi_aliases"] = [{"suffix": "bf16", "label": "worker", "context_window": 262144}]
        path.write_text(json.dumps(data))
        labelled = {m["id"]: m for m in vast_profiles.provider(vast_profiles.load(path), "18081")["models"]}
        self.assertEqual(data["profiles"][FP8]["model"], "qwen4-35b-a3b-heretic-bf16")
        self.assertTrue(labelled["qwen4-35b-a3b-heretic-bf16"]["name"].endswith(" worker 256k"),
                        labelled["qwen4-35b-a3b-heretic-bf16"]["name"])

    def test_runtime_override_keeps_the_runtime_kind(self) -> None:
        doc = vast_profiles.load(KIT / "profiles.json")
        os.environ["VAST_LLM_RUNTIME"] = "llama.cpp-v0.7.0"
        self.addCleanup(os.environ.pop, "VAST_LLM_RUNTIME", None)
        with self.assertRaises(ValueError):  # safetensors never go to llama.cpp
            vast_profiles.env(doc, "huihui-nvfp4-1xa100")
        os.environ["VAST_LLM_RUNTIME"] = "vllm-0.32.0"
        with self.assertRaises(ValueError):  # GGUF never goes to vLLM
            vast_profiles.env(doc, "swift-q8-1x48gb")

    def test_long_context_models_are_separate_in_pi(self) -> None:
        doc = vast_profiles.load(KIT / "profiles.json")
        models = {m["id"]: m for m in vast_profiles.provider(doc, "18081")["models"]}
        self.assertEqual(models["huihui-qwen3.8-abl-nvfp4"]["contextWindow"], 131072)
        self.assertEqual(models["huihui-qwen3.8-abl-nvfp4-1m"]["contextWindow"], 1010000)
        self.assertTrue(models["huihui-qwen3.8-abl-nvfp4-1m"]["name"].endswith(" 1M"))
        self.assertEqual(models["glm-5.3-flash-abl-1m"]["contextWindow"], 1048576)
        self.assertEqual(models["swift-1.5-abl-bf16-768k"]["contextWindow"], 786432)
        self.assertTrue(models["swift-1.5-abl-bf16-768k"]["name"].endswith(" 768k"))
        self.assertEqual(models["qwen4-35b-a3b-heretic-q8"]["contextWindow"], 131072)
        self.assertEqual(models["qwen4-35b-a3b-heretic-q8-1m"]["contextWindow"], 1048576)
        self.assertEqual(models["qwen4-35b-a3b-heretic-fp8-1m"]["contextWindow"], 1048576)
        self.assertEqual(models["qwen4-35b-a3b-heretic-fp8-1m"]["name"],
                         "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) 1M")
        # Orchestrator and lane aliases of the same server: same base URL, own window and name, other fields shared.
        orch, lane = models["qwen4-35b-a3b-heretic-fp8-1m-orch"], models["qwen4-35b-a3b-heretic-fp8-1m-lane"]
        self.assertEqual(orch["contextWindow"], 1048576)
        self.assertEqual(orch["name"], "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) orchestrator 1M")
        self.assertEqual(lane["contextWindow"], 262144)
        self.assertEqual(lane["name"], "Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) lane 256k")
        base = models["qwen4-35b-a3b-heretic-fp8-1m"]
        for alias in (orch, lane):
            self.assertEqual({k: v for k, v in alias.items() if k not in ("id", "name", "contextWindow")},
                             {k: v for k, v in base.items() if k not in ("id", "name", "contextWindow")})
        ids = list(models)
        self.assertEqual(ids[ids.index("qwen4-35b-a3b-heretic-fp8-1m"):][:3], ["qwen4-35b-a3b-heretic-fp8-1m",
                         "qwen4-35b-a3b-heretic-fp8-1m-orch", "qwen4-35b-a3b-heretic-fp8-1m-lane"])
        self.assertEqual(len(models), 33)

    def test_every_downloaded_model_has_a_profile(self) -> None:
        doc = vast_profiles.load(KIT / "profiles.json")
        vast = {p["model"] for p in doc["profiles"].values()}
        colab = {p["model"] for p in json.loads((REPO / "tools/gpu/providers/colab/profiles.json").read_text())["profiles"].values()}
        self.assertEqual(vast | colab, set(doc["models"]))  # the catalog holds no unused model
        self.assertEqual(len(vast), 16)  # 13 with a local copy on the external volume, plus the three Qwen4 models
        self.assertIn("swift-1.5-uncensored-nvfp4", vast & colab)  # defined once, used by both kits

    def test_runtime_override_must_be_declared(self) -> None:
        doc = vast_profiles.load(KIT / "profiles.json")
        name = doc["default"]
        os.environ["VAST_LLM_RUNTIME"] = "unsloth-glm5next-compat"
        self.addCleanup(os.environ.pop, "VAST_LLM_RUNTIME", None)
        self.assertEqual(vast_profiles.env(doc, name)["RUNTIME_COMMIT"], doc["runtimes"]["unsloth-glm5next-compat"]["commit"])
        os.environ["VAST_LLM_RUNTIME"] = "nightly"
        with self.assertRaises(ValueError):
            vast_profiles.env(doc, name)

    def test_pi_sync_is_additive(self) -> None:
        agent = self.home / ".pi/agent"
        agent.mkdir(parents=True)
        (agent / "auth.json").write_text("not json: must never be read")
        existing = {"providers": {"vast-glm": {"baseUrl": "http://127.0.0.1:18081/v1", "models": [{"id": "glm-5.3-flash"}]},
                                  "vast": {"models": [{"id": "glm-5.3-flash-abl", "maxTokens": 2048}]}}}
        (agent / "models.json").write_text(json.dumps(existing))
        result = self.run_kit("pi-sync")
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = json.loads((agent / "models.json").read_text())
        self.assertEqual(merged["providers"]["vast-glm"], existing["providers"]["vast-glm"])
        model = merged["providers"]["vast"]["models"][0]
        self.assertEqual(model["maxTokens"], 2048)  # local value kept
        self.assertEqual(model["contextWindow"], 131072)
        self.assertEqual(merged["providers"]["vast"]["baseUrl"], f"http://127.0.0.1:{self.port}/v1")
        self.assertEqual((agent / "auth.json").read_text(), "not json: must never be read")
        again = self.run_kit("pi-sync")
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertEqual(json.loads((agent / "models.json").read_text()), merged)

    # --- paid actions ----------------------------------------------------------------------------

    def test_offers_is_read_only_and_uses_profile_query(self) -> None:
        result = self.run_kit("offers", "glm-abl-4xa100", "5")
        self.assertEqual(result.returncode, 0, result.stderr)
        call = self.log("vastai.log")
        self.assertIn("search offers num_gpus=4", call)
        self.assertIn("-o dph_total --limit 200 --storage 300 --raw", call)
        self.assertNotIn("create", call)
        self.assertIn("4242", result.stdout)
        self.assertIn("READY", result.stdout)

    def test_offers_rank_by_setup_plus_use_cost(self) -> None:
        # Cheaper per hour but on a slow line: 200 GB of GLM take most of an hour to arrive.
        self.respond("offers.json", [
            {"id": 1, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 500},
            {"id": 2, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000}])
        result = self.run_kit("offers", "glm-abl-4xa100", "5", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        rows = [line.split() for line in result.stdout.splitlines() if line.strip()[:1].isdigit()]
        self.assertEqual([row[0] for row in rows], ["2", "1"])
        self.assertNotEqual(self.run_kit("offers", "glm-abl-4xa100", "5", "soon").returncode, 0)
        default = self.run_kit("offers")
        self.assertEqual(default.returncode, 0, default.stderr)
        self.assertIn("offers for glm-abl-4xrtx6000d", default.stdout)
        self.assertIn("gpu_name=RTX_6000D", self.log("vastai.log"))

    def test_offers_count_the_per_gb_download_price(self) -> None:
        # Vast bills inbound traffic per GB: 55.6 GB of BF16 weights cost ~1.9 $ on a 10-minute rental (live).
        self.respond("offers.json", [
            {"id": 1, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 10000,
             "inet_down_cost": 0.03},
            {"id": 2, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000,
             "inet_down_cost": 0}])
        result = self.run_kit("offers", "glm-abl-4xa100", "5", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        rows = [line.split() for line in result.stdout.splitlines() if line.strip()[:1].isdigit()]
        self.assertEqual([row[0] for row in rows], ["2", "1"])  # ~6 $ of download outweighs 0.5 $/h
        self.assertEqual([row[3] for row in rows], ["0.00", "5.99"])  # 199.7 GB x 0.03 $/GB
        self.assertIn("$ DL", result.stdout)
        self.init_key()
        self.respond("offers.json", [{"id": 4242, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920,
                                      "dph_total": 5.5, "inet_down": 2000, "inet_down_cost": 0.01}])
        up = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertEqual(up.returncode, 0, up.stderr)
        self.assertIn("plus about $2.00 to download the model (199.7 GB at $0.0100/GB)", up.stdout + up.stderr)

    def test_offers_rank_by_time_to_ready(self) -> None:
        # Over 8 hours of use the cheaper, slower line wins on cost; the faster one is ready ~13 minutes sooner.
        self.respond("offers.json", [
            {"id": 1, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.0, "inet_down": 2000},
            {"id": 2, "num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "dph_total": 5.5, "inet_down": 10000}])
        ids = lambda result: [line.split()[0] for line in result.stdout.splitlines() if line.strip()[:1].isdigit()]  # noqa: E731
        cost = self.run_kit("offers", "glm-abl-4xa100", "5", "8")
        self.assertEqual(cost.returncode, 0, cost.stderr)
        self.assertEqual(ids(cost), ["1", "2"])
        header = next(line for line in cost.stdout.splitlines() if "OFFER" in line).split()
        self.assertEqual(header[:3], ["OFFER", "READY", "$"])  # time to ready comes right after the ID
        for args in (("glm-abl-4xa100", "5", "8", "--by", "time"), ("--by", "time", "glm-abl-4xa100", "5", "8")):
            fast = self.run_kit("offers", *args)
            self.assertEqual(fast.returncode, 0, fast.stderr)
            self.assertEqual(ids(fast), ["2", "1"])
            self.assertIn("ranked by READY", fast.stdout)
        for bad in (("--by", "speed"), ("--by",), ("glm-abl-4xa100", "5", "8", "extra"), ("--min-net", "fast")):
            self.assertNotEqual(self.run_kit("offers", *bad).returncode, 0, bad)
        rows = [{"id": 1, "dph_total": 1.0, "inet_down": 500}, {"id": 2, "dph_total": 1.0, "inet_down": 900}]
        with self.assertRaises(ValueError):
            vast_profiles.offer_table(rows, vast_profiles.load(), "glm-abl-4xa100", 2, 5, "speed")

    def test_offers_apply_the_profile_bandwidth_floor(self) -> None:
        doc = vast_profiles.load()
        big = [name for name, p in doc["profiles"].items() if p["model"] in ("glm-5.3-flash-abl", "deepseek-v4-flash-abl")]
        self.assertTrue(big and all(doc["profiles"][name].get("min_inet_down") == 2000 for name in big))
        self.assertIn("inet_down>=2000", vast_profiles.search_query(doc, "glm-abl-4xa100"))
        self.assertNotIn("inet_down>=1000", vast_profiles.search_query(doc, "glm-abl-4xa100"))
        self.assertEqual(vast_profiles.search_query(doc, "swift-q8-1x48gb"), doc["profiles"]["swift-q8-1x48gb"]["offer"])
        self.assertEqual(vast_profiles.search_query(doc, "glm-abl-4xa100", 0), doc["profiles"]["glm-abl-4xa100"]["offer"])
        self.assertEqual(vast_profiles.search_query(doc, "glm-abl-4xa100", 800), doc["profiles"]["glm-abl-4xa100"]["offer"])
        doc["profiles"]["glm-abl-4xa100"]["offer"] = "num_gpus=4"
        self.assertEqual(vast_profiles.search_query(doc, "glm-abl-4xa100"), "num_gpus=4 inet_down>=2000")
        for args, expected in ((("glm-abl-4xa100",), "inet_down>=2000"), (("glm-abl-4xa100", "--min-net", "0"), "inet_down>=1000"),
                               (("glm-abl-4xa100", "--min-net", "5000"), "inet_down>=5000"),
                               (("swift-q8-1x48gb",), "inet_down>=500")):
            with self.subTest(args):
                (self.fake / "vastai.log").unlink(missing_ok=True)
                result = self.run_kit("offers", *args)
                self.assertEqual(result.returncode, 0, result.stderr)
                call = self.log("vastai.log")
                self.assertIn(expected, call)
                self.assertEqual(call.count("inet_down>="), 1)
                self.assertEqual("bandwidth floor raised" in result.stdout, expected in ("inet_down>=2000", "inet_down>=5000"))

    def test_offers_show_pcie_and_container_ram_for_experts_in_host_ram(self) -> None:
        self.respond("offers.json", [
            {"id": 61740869, "num_gpus": 1, "gpu_name": "RTX PRO 6000 WS", "gpu_ram": 97887, "dph_total": 2.539,
             "inet_down": 6635, "cpu_cores_effective": 96, "pcie_bw": 54.2, "cpu_ram": 257814, "gpu_frac": 0.5},
            {"id": 62584358, "num_gpus": 1, "gpu_name": "RTX PRO 6000 Max-Q", "gpu_ram": 97887, "dph_total": 1.763,
             "inet_down": 883, "cpu_cores_effective": 24, "pcie_bw": 13.0, "cpu_ram": 257671, "gpu_frac": 1.0}])
        moe = self.run_kit("offers", "glm-moe-1xpro6000", "5", "--by", "time")
        self.assertEqual(moe.returncode, 0, moe.stderr)
        self.assertIn("PCIe GB/s", moe.stdout)
        self.assertIn("RAM GB", moe.stdout)
        rows = {line.split()[0]: line.split() for line in moe.stdout.splitlines() if line.strip()[:1].isdigit()}
        self.assertEqual(list(rows), ["61740869", "62584358"])
        self.assertEqual(rows["61740869"][-3:-1], ["54.2", "126"])  # half the host's 252 GB with gpu_frac 0.5
        self.assertEqual(rows["62584358"][-3:-1], ["13.0", "252"])
        plain = self.run_kit("offers", "glm-abl-4xa100", "5")
        self.assertNotIn("PCIe", plain.stdout)

    def test_container_ram_floor_hides_and_refuses_small_slices(self) -> None:
        # Opus 1 / Neon 2: `cpu_ram>=96` is the host's RAM; the FP8 profile pins ~70.5 GB of n-gram table in the
        # container's share (cpu_ram x gpu_frac), so a 1-GPU slice of a 128 GB host (~32 GB) must not be rented.
        doc = vast_profiles.load()
        self.assertEqual(doc["profiles"][FP8]["min_container_ram_gb"], 96)
        self.assertIn("cpu_ram>=96", doc["profiles"][FP8]["offer"])
        pro = {"num_gpus": 1, "gpu_name": "RTX PRO 6000 S", "gpu_ram": 97887, "inet_down": 5000, "reliability": 0.99}
        small = {**pro, "id": 1, "machine_id": 9, "dph_total": 1.2, "cpu_ram": 131072, "gpu_frac": 0.25}
        large = {**pro, "id": 2, "machine_id": 10, "dph_total": 1.6, "cpu_ram": 524288, "gpu_frac": 0.25}
        unknown = {**pro, "id": 3, "machine_id": 11, "dph_total": 1.1}
        self.respond("offers.json", [small, large, unknown])
        listed = self.run_kit("offers", FP8, "5")
        self.assertEqual(listed.returncode, 0, listed.stderr)
        rows = [line.split() for line in listed.stdout.splitlines() if line.strip()[:1].isdigit()]
        self.assertEqual([row[0] for row in rows], ["2"])
        self.assertEqual(rows[0][-2], "128")  # a quarter of the 512 GB host
        self.assertIn("RAM GB", listed.stdout)
        self.assertNotIn("PCIe", listed.stdout)
        self.assertIn("2 offers hidden: the container's RAM share, cpu_ram x gpu_frac, is under the profile's 96 GB",
                      listed.stdout)
        plain = self.run_kit("offers", "qwen4-heretic-q8-1m-1x80gb", "5")  # no floor: no column, nothing hidden
        self.assertNotIn("RAM GB", plain.stdout)
        self.assertNotIn("hidden", plain.stdout)
        self.init_key()
        refused = self.run_kit("up", FP8, "1", "--hours", "1", "--yes")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("offer 1 gives the container about 32 GB of RAM (cpu_ram x gpu_frac), under the 96 GB", refused.stderr)
        self.assertNotIn("create instance", self.log("vastai.log"))
        # Re-listed on the same machine as a smaller slice: still refused.
        self.respond("offers.json", [{**small, "id": 5, "machine_id": 10, "dph_total": 1.6}])
        relisted = self.run_kit("up", FP8, "2", "--hours", "1", "--yes")
        self.assertNotEqual(relisted.returncode, 0)
        self.assertIn("does not match profile", relisted.stderr)
        self.assertNotIn("create instance", self.log("vastai.log"))
        self.respond("offers.json", [small, large])
        rented = self.run_kit("up", FP8, "2", "--hours", "1", "--yes")
        self.assertEqual(rented.returncode, 0, rented.stdout + rented.stderr)
        self.assertIn("create instance 2 ", self.log("vastai.log"))
        # Without a floor the picker keeps its old behaviour.
        self.assertEqual(vast_profiles.pick_offer([small], 1, FP8, None)[0], small)
        self.assertEqual(vast_profiles.pick_offer([small], 1, FP8, None, 96)[0], None)

    def test_up_requires_deadline_key_and_confirmation(self) -> None:
        no_hours = self.run_kit("up", "glm-abl-4xa100", "4242", "--yes")
        self.assertNotEqual(no_hours.returncode, 0)
        self.assertIn("--hours is required", no_hours.stderr)
        no_key = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "2", "--yes")
        self.assertNotEqual(no_key.returncode, 0)
        self.assertIn("init-key", no_key.stderr)
        self.init_key()
        unconfirmed = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "2", stdin="4242\n")
        self.assertNotEqual(unconfirmed.returncode, 0)
        self.assertIn("needs a terminal", unconfirmed.stderr)
        self.assertNotIn("create instance", self.log("vastai.log"))
        self.assertEqual(self.state(), {})

    def test_up_refuses_offer_outside_profile(self) -> None:
        self.init_key()
        result = self.run_kit("up", "glm-abl-4xa100", "999", "--hours", "1", "--yes")  # 4242 is listed, 999 is not
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("does not match profile", result.stderr)
        self.respond("offers.json", [])
        empty = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(empty.returncode, 0)
        self.assertNotIn("create instance", self.log("vastai.log"))

    def test_up_takes_the_same_machine_when_vast_relists_the_offer(self) -> None:
        # A real run saw the same machine's offer come back from the search under a different offer ID.
        offer = {"num_gpus": 4, "gpu_name": "A100 SXM4", "gpu_ram": 81920, "inet_down": 2000}
        self.respond("offers.json", [{**offer, "id": 4242, "machine_id": 9, "dph_total": 5.5},
                                     {**offer, "id": 5000, "machine_id": 10, "dph_total": 4.0}])
        self.assertEqual(self.run_kit("offers", "glm-abl-4xa100", "5").returncode, 0)
        self.init_key()
        self.respond("offers.json", [{**offer, "id": 4243, "machine_id": 9, "dph_total": 5.6},
                                     {**offer, "id": 5000, "machine_id": 10, "dph_total": 4.0}])
        dearer = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(dearer.returncode, 0)
        self.assertIn("does not match profile", dearer.stderr)
        self.assertEqual(self.log("vastai.log").count("search offers"), 1 + 3)  # offers, then three tries
        other_profile = self.run_kit("up", "glm-abl-mtp-4xrtx6000d", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(other_profile.returncode, 0)
        self.assertNotIn("create instance", self.log("vastai.log"))
        self.respond("offers.json", [{**offer, "id": 4243, "machine_id": 9, "dph_total": 5.5},
                                     {**offer, "id": 5000, "machine_id": 10, "dph_total": 4.0}])
        result = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("offer 4242 is now listed as offer 4243 on the same machine 9", result.stderr)
        self.assertIn("create instance 4243 ", self.log("vastai.log"))
        self.assertEqual(self.state()["offer"], "4243")

    def test_up_builds_llama_cpp_for_the_rented_gpu_only(self) -> None:
        self.init_key()
        offer = {"id": 4242, "num_gpus": 1, "gpu_name": "RTX A6000", "gpu_ram": 49140, "dph_total": 0.5,
                 "inet_down": 800, "cpu_cores_effective": 4.6}
        self.respond("offers.json", [{**offer, "compute_cap": 860}])
        result = self.run_kit("up", "swift-q8-1x48gb", "4242", "--hours", "1", "--yes")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.state()["arch"], "86")
        self.assertIn("CUDA_ARCH=86\n", (self.fake / "pushed/setup.env").read_text())
        self.assertIn("build sm_86)", result.stdout)
        self.assertIn("4 CPU cores", result.stdout)
        self.assertEqual(self.run_kit("down", "--yes").returncode, 0)
        self.respond("offers.json", [{**offer, "compute_cap": 750}])  # not in the profile: keep its list
        result = self.run_kit("up", "swift-q8-1x48gb", "4242", "--hours", "1", "--yes")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.state()["arch"], "")
        self.assertIn("CUDA_ARCH=86\\;89", (self.fake / "pushed/setup.env").read_text())

    def test_setup_estimate_follows_the_offer_cpu_share(self) -> None:
        doc = vast_profiles.load()
        few, many = (vast_profiles.setup_minutes(doc, "swift-q8-1x48gb", 3000, cores) for cores in (4.6, 64))
        self.assertGreater(few - many, 15)  # the 4.6-core A6000 of 2026-10-28 vs a 64-core A40 share
        self.assertEqual(vast_profiles.setup_minutes(doc, "swift-q8-1x48gb", 3000, 0),
                         vast_profiles.setup_minutes(doc, "swift-q8-1x48gb", 3000, 32))
        self.assertEqual(*(vast_profiles.setup_minutes(doc, "huihui-nvfp4-1xa100", 800, cores) for cores in (4, 64)))
        self.respond("offers.json", [
            {"id": 1, "num_gpus": 1, "gpu_name": "RTX A6000", "gpu_ram": 49140, "dph_total": 0.50, "inet_down": 800,
             "cpu_cores_effective": 4.6},
            {"id": 2, "num_gpus": 1, "gpu_name": "A40", "gpu_ram": 46068, "dph_total": 0.55, "inet_down": 800,
             "cpu_cores_effective": 64}])
        result = self.run_kit("offers", "swift-q8-1x48gb", "5", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(" CPU ", result.stdout)
        rows = [line.split() for line in result.stdout.splitlines() if line.strip()[:1].isdigit()]
        self.assertEqual([row[0] for row in rows], ["2", "1"])

    def test_status_without_instance_does_not_warn_about_billing(self) -> None:
        result = self.run_kit("status")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no recorded instance", result.stderr)
        self.assertNotIn("may still be billing", result.stdout + result.stderr)

    def test_up_rents_arms_guard_prepares_and_tunnels(self) -> None:
        self.init_key()
        before = int(time.time())
        result = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1.5", "--yes", "--", "--n-cpu-moe", "2")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        state = self.state()
        self.assertEqual(state["id"], "777")
        self.assertEqual(state["profile"], "glm-abl-4xa100")
        self.assertTrue(before + 5400 <= int(state["deadline"]) <= int(time.time()) + 5400)
        calls = self.log("vastai.log").splitlines()
        # Vast's search ignores `id=`: the launcher searches the profile and picks the ID itself.
        self.assertTrue(calls[0].startswith("search offers num_gpus=4") and "id=" not in calls[0])
        # The bandwidth floor filters only the listing: up searches the plain profile query.
        self.assertIn("inet_down>=1000", calls[0])
        create = next(c for c in calls if c.startswith("create instance"))
        self.assertIn("create instance 4242 --image vastai/base-image:cuda-12.8.1-cudnn-devel-ubuntu22.04 --disk 300 --ssh", create)
        self.assertIn("--cancel-unavail", create)
        self.assertIn("--onstart-cmd [ -f /workspace/vast-llm/supervisord.conf ] && supervisord -c", create)
        self.assertEqual(sum(c.startswith("create instance") for c in calls), 1)
        ssh = self.log("ssh.log")
        self.assertIn(f"arm-guard.sh 777 {state['deadline']}", ssh)
        self.assertIn("guard.py 777 --status", ssh)
        self.assertIn("setup.sh", ssh)
        self.assertIn("serve.sh", ssh)
        self.assertIn(f"-L 127.0.0.1:{self.port}:127.0.0.1:18081 vast-llm", ssh)
        pushed = self.log("scp.log")
        for name in ("setup.sh", "serve.sh", "probe.sh", "arm-guard.sh", "guard.py", "fetch.py", "manifest.json", "serve.env"):
            self.assertIn(name, pushed)
        config = (self.home / ".local/state/vast-llm/ssh/config").read_text()
        self.assertIn("HostName ssh9.vast.example", config)
        self.assertIn("Port 41234", config)
        self.assertIn("StrictHostKeyChecking accept-new", config)
        self.assertIn("ready: vast/glm-5.3-flash-abl", result.stdout)
        again = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(again.returncode, 0)
        self.assertIn("already recorded", again.stderr)

    def test_up_fails_closed_when_instance_guard_cannot_authenticate(self) -> None:
        """fable-b #7 & carbon-b F10: an unguarded paid Vast rental must not exit 0 or report ready."""
        self.init_key()
        self.env["FAKE_GUARD_RC"] = "1"
        result = self.run_kit("up", "glm-abl-8x4090", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("ready:", result.stdout)
        self.assertNotIn("setup.sh", self.log("ssh.log"))
        self.assertIn("guard", (result.stdout + result.stderr).lower())
        destroyed = "destroy instance 777" in self.log("vastai.log")
        if not destroyed:
            self.assertEqual(self.state().get("id"), "777",
                             "an unguarded instance must either be destroyed or remain recorded for vast-llm down")

    def test_failed_create_checks_instances_before_claiming_nothing_rented(self) -> None:
        """fable-b #7: a failed vastai create instance must query show instances instead of assuming nothing rented."""
        self.init_key()
        with self.subTest("instance created despite create error"):
            self.respond("instances.json", [{"id": 888, "label": "vast-llm-glm-abl-4xa100", "actual_status": "loading"}])
            self.env["FAKE_CREATE_FAIL"] = "1"
            result = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("show instances", self.log("vastai.log"))
            self.assertNotIn("nothing rented", (result.stdout + result.stderr).lower())
            self.assertIn("888", result.stdout + result.stderr)
        with self.subTest("show instances also fails"):
            for path in (self.fake / "vastai.log", self.home / ".local/state/vast-llm/instance"):
                if path.exists():
                    path.unlink()
            self.env["FAKE_SHOW_INSTANCES_FAIL"] = "1"
            result = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("show instances", self.log("vastai.log"))
            self.assertNotIn("nothing rented", (result.stdout + result.stderr).lower())

    def test_guard_arming_failure_is_reported_not_silent(self) -> None:
        self.init_key()
        self.env["FAKE_ARM_FAIL"] = "1"
        result = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("guard: arming failed on the instance: unix:///var/run/supervisor.sock no such file", result.stderr)
        self.assertNotIn("setup.sh", self.log("ssh.log"))  # nothing else runs on an unguarded instance
        self.assertEqual(self.state()["id"], "777")

    def test_failed_build_stops_with_log_hint(self) -> None:
        self.init_key()
        (self.fake / "responses/probe.txt").write_text("build=failed\ndownload=running\nbuild_tail=nvcc fatal\n")
        result = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("build failed: nvcc fatal", result.stderr)
        self.assertEqual(self.state()["id"], "777")  # still recorded: down remains possible

    def test_up_warms_the_server_up_after_boot(self) -> None:
        self.init_key()
        result = self.run_kit("up", "glm-moe-1xpro6000", "4242", "--hours", "1", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("warm-up: first request answered in 11.2 s", result.stdout + result.stderr)
        call = next(line for line in self.log("ssh.log").splitlines() if "chat/completions" in line)
        self.assertIn('"model":"glm-5.3-flash-abl"', call)
        self.run_kit("down", "--yes")
        self.env["VAST_LLM_WARMUP"] = "0"
        (self.fake / "ssh.log").unlink()
        quiet = self.run_kit("up", "glm-moe-1xpro6000", "4242", "--hours", "1", "--yes")
        self.assertEqual(quiet.returncode, 0, quiet.stderr)
        self.assertNotIn("chat/completions", self.log("ssh.log"))

    def test_stalled_download_stops_instead_of_waiting_the_setup_limit(self) -> None:
        self.init_key()
        (self.fake / "responses/probe.txt").write_text("build=running\ndownload=running\nmodel_bytes=500000000\n")
        self.env["VAST_LLM_STALL_MIN"] = "0"
        result = self.run_kit("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("download stalled: 0.5 GB in the last 0 min, under the 3000 MB", result.stderr)
        self.assertEqual(self.state()["id"], "777")  # still recorded: down remains possible

    def test_instance_that_stops_answering_ends_the_wait(self) -> None:
        self.init_key()
        (self.fake / "responses/probe.txt").write_text("")  # ssh refused: the guard destroyed the instance
        self.env["VAST_LLM_LOST_MIN"] = "0"
        result = self.run_kit("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("instance 777 has not answered over SSH for 0 min (Vast status: running;", result.stderr)

    def test_server_restart_loop_stops_instead_of_waiting_the_load_limit(self) -> None:
        self.init_key()
        (self.fake / "responses/probe.txt").write_text("build=done\ndownload=done\nserver=down\n")
        (self.fake / "responses/sv-status.txt").write_text(
            "".join(f"vast_llm                         RUNNING   pid {pid}, uptime 0:00:{s}\n"
                    for pid, s in ((101, 15), (101, 40), (202, 12), (303, 11))))
        result = self.run_kit("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("crashed and was restarted 2 times while loading", result.stderr)
        self.assertIn("grep -aE", self.log("ssh.log"))  # the error lines of the server log are shown
        self.assertEqual(self.state()["id"], "777")  # still recorded: down remains possible

    def test_exited_server_stops_the_wait(self) -> None:
        self.init_key()
        (self.fake / "responses/probe.txt").write_text("build=done\ndownload=done\nserver=down\n")
        (self.fake / "responses/sv-status.txt").write_text("vast_llm                         EXITED    Nov 27 01:31 PM\n")
        result = self.run_kit("up", "swift-nvfp4-1xa100", "4242", "--hours", "1", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("the server exited", result.stderr)

    def test_idle_limit_defaults_to_30_and_can_change(self) -> None:
        self.init_key()
        bad = self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--idle", "soon", "--yes")
        self.assertNotEqual(bad.returncode, 0)
        self.assertNotIn("create instance", self.log("vastai.log"))
        self.assertEqual(self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes").returncode, 0)
        deadline = self.state()["deadline"]
        self.assertIn(f"arm-guard.sh 777 {deadline} 30", self.log("ssh.log"))
        result = self.run_kit("idle", "15")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"arm-guard.sh 777 {deadline} 15", self.log("ssh.log"))
        self.assertEqual(self.state()["idle"], "15")
        self.assertIn("after 15 min idle", result.stdout)
        self.assertNotEqual(self.run_kit("idle", "-1").returncode, 0)

    def test_extend_moves_remote_and_local_deadline(self) -> None:
        self.init_key()
        self.assertEqual(self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes").returncode, 0)
        old = int(self.state()["deadline"])
        result = self.run_kit("extend", "2", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(int(self.state()["deadline"]), old + 7200)
        self.assertIn(f"arm-guard.sh 777 {old + 7200}", self.log("ssh.log"))
        too_far = self.run_kit("extend", "100", "--yes")
        self.assertNotEqual(too_far.returncode, 0)

    def test_down_destroys_recorded_instance_and_reads_back(self) -> None:
        self.init_key()
        self.assertEqual(self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes").returncode, 0)
        self.respond("instances.json", [{"id": 777}])
        stuck = self.run_kit("down", "--yes")
        self.assertNotEqual(stuck.returncode, 0)
        self.assertIn("still listed", stuck.stderr)
        self.assertEqual(self.state()["id"], "777")
        self.respond("instances.json", [{"id": 5}])
        done = self.run_kit("down", "--yes")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("destroy instance 777 -y --raw", self.log("vastai.log"))
        self.assertEqual(self.state(), {})

    def test_down_without_instance_or_confirmation_does_nothing(self) -> None:
        self.assertNotEqual(self.run_kit("down", "--yes").returncode, 0)
        self.init_key()
        self.assertEqual(self.run_kit("up", "glm-abl-4xa100", "4242", "--hours", "1", "--yes").returncode, 0)
        unconfirmed = self.run_kit("down", stdin="777\n")
        self.assertNotEqual(unconfirmed.returncode, 0)
        self.assertNotIn("destroy instance", self.log("vastai.log"))

    def test_down_keeps_state_and_fails_when_vast_api_cannot_verify(self) -> None:
        """fable-b #1: failing or unparseable `vastai show instances` must never be treated as destroyed."""
        self.init_key()
        state_file = self.home / ".local/state/vast-llm/instance"
        ssh_cfg = self.home / ".local/state/vast-llm/ssh/config"
        state_file.parent.mkdir(parents=True, exist_ok=True)
        cases = (
            ("show instances exits non-zero", {"FAKE_SHOW_INSTANCES_FAIL": "1"}),
            ("destroy and show instances fail", {"FAKE_DESTROY_FAIL": "1", "FAKE_SHOW_INSTANCES_FAIL": "1"}),
            ("show instances returns non-JSON", {"FAKE_SHOW_INSTANCES_RAW": "<html>502 Bad Gateway</html>"}),
            ("show instances returns non-list JSON", {"FAKE_SHOW_INSTANCES_RAW": '{"error": "unauthorized"}'}),
        )
        for label, extra_env in cases:
            with self.subTest(label):
                state_file.write_text("id=777\nprofile=glm-abl-4xa100\noffer=4242\ndph=5.5\ndeadline=9999999999\n")
                ssh_cfg.write_text("Host vast-llm\n  HostName ssh9.vast.example\n")
                old = {k: self.env.get(k) for k in extra_env}
                self.env.update(extra_env)
                try:
                    res = self.run_kit("down", "--yes")
                finally:
                    for k, v in old.items():
                        if v is None:
                            self.env.pop(k, None)
                        else:
                            self.env[k] = v
                self.assertNotEqual(res.returncode, 0, res.stdout + res.stderr)
                self.assertNotIn("destroyed:", res.stdout)
                self.assertNotIn("is gone", res.stdout)
                self.assertEqual(self.state().get("id"), "777")
                self.assertTrue(ssh_cfg.exists(), "SSH config must be kept while destroy is unverified")

    def test_tunnel_ssh_master_does_not_inherit_launcher_stdio(self) -> None:
        """fable-b #3: flow.sh tunnel_up's persistent ssh -f master must not inherit the launcher's stdout/stderr."""
        self.init_key()
        state_file = self.home / ".local/state/vast-llm/instance"
        ssh_cfg = self.home / ".local/state/vast-llm/ssh/config"
        state_file.parent.mkdir(parents=True, exist_ok=True)
        state_file.write_text("id=777\nprofile=glm-abl-4xa100\n")
        ssh_cfg.write_text("Host vast-llm\n  HostName ssh9.vast.example\n")
        self.env["FAKE_TUNNEL_STDERR"] = "channel 3: open failed: connect failed"
        res = self.run_kit("tunnel")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertNotIn("channel 3: open failed: connect failed", res.stdout + res.stderr)

    def test_logs_rejects_non_numeric_line_count_without_calling_ssh(self) -> None:
        """carbon-b F14: vast-llm logs must validate its line count instead of interpolating shell metacharacters."""
        self.init_key()
        state_file = self.home / ".local/state/vast-llm/instance"
        ssh_cfg = self.home / ".local/state/vast-llm/ssh/config"
        state_file.parent.mkdir(parents=True, exist_ok=True)
        state_file.write_text("id=777\nprofile=glm-abl-4xa100\n")
        ssh_cfg.write_text("Host vast-llm\n  HostName ssh9.vast.example\n")
        for bad in ("40; touch /tmp/pwn", "$(id)", "abc", "-5", "10 20"):
            with self.subTest(bad=bad):
                res = self.run_kit("logs", bad)
                self.assertNotEqual(res.returncode, 0, f"accepted invalid line count {bad!r}")
                self.assertEqual(self.log("ssh.log"), "", f"ssh called for invalid line count {bad!r}")
        ok = self.run_kit("logs", "25")
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertIn("tail -n 25 /workspace/vast-llm/logs/server.log", self.log("ssh.log"))


FAKE_SERVER = r"""#!/usr/bin/env python3
import json, os, sys
open(os.environ["ARGV_OUT"], "w").write(json.dumps({
    "argv": sys.argv[1:],
    "long": os.environ.get("VLLM_ALLOW_LONG_MAX_MODEL_LEN"),
    "env": {k: os.environ.get(k) for k in ("VLLM_ALLOW_LONG_MAX_MODEL_LEN", "FLASHINFER_CUDA_ARCH_LIST", "VLLM_USE_RUST_FRONTEND")},
}))
"""


class ServeScriptTests(KitTestCase):
    """Launcher -> serve.env -> remote/serve.sh -> run-server.sh: the server receives exactly the profile's argv."""

    def serve(self, profile: str, extra: list[str], cpu_max: str = "", drop: tuple[str, ...] = ()) -> tuple[list[str], Path]:
        self.init_key()
        result = self.run_kit("up", profile, "4242", "--hours", "1", "--yes", "--", *extra)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.up_stdout = result.stdout
        work = self.root / "workspace with spaces"
        for sub in ("logs", "model", "vllm/bin", "runtime/build/bin", "bin"):
            (work / sub).mkdir(parents=True, exist_ok=True)
        for name in ("serve.sh", "sv.sh"):
            (work / name).write_bytes((REMOTE / name).read_bytes())
        pushed = (self.fake / "pushed/serve.env").read_text().splitlines(keepends=True)
        (work / "serve.env").write_text("".join(line for line in pushed if line.split("=", 1)[0] not in drop))
        (work / "logs/build.done").write_text("x")
        (work / "logs/download.done").write_text("x")
        for server in (work / "vllm/bin/vllm", work / "runtime/build/bin/llama-server"):
            server.write_text(FAKE_SERVER)
            server.chmod(0o755)
        fakes = {"nvidia-smi": 'printf "0\\n1\\n"', "supervisord": "exit 0",
                 "supervisorctl": 'echo "$*" >> "$(dirname "$0")/supervisorctl.log"; echo "vast_llm RUNNING"'}
        for name, body in fakes.items():
            (work / "bin" / name).write_text(f"#!/usr/bin/env bash\n{body}\n")
            (work / "bin" / name).chmod(0o755)
        env = {"PATH": f"{work / 'bin'}:{os.environ['PATH']}", "VAST_LLM_WORKDIR": str(work), "HOME": str(self.home),
               "VAST_LLM_CPU_MAX": str(self.root / "cpu.max")}  # absent unless cpu_max is given
        if cpu_max:
            (self.root / "cpu.max").write_text(cpu_max + "\n")
        result = subprocess.run(["bash", str(work / "serve.sh")], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        argv_out = self.root / "argv.json"
        result = subprocess.run(["bash", str(work / "run-server.sh")], env={**env, "ARGV_OUT": str(argv_out)},
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        seen = json.loads(argv_out.read_text())
        self.long_env = seen["long"]
        self.server_env = seen["env"]
        return seen["argv"], work

    def test_failed_setup_steps_are_marked_failed_not_done(self) -> None:
        # bash ignores set -e inside `( ... ) || touch failed`: a failed llama.cpp build went on and wrote
        # build.done, and the server then found no llama-server (live, swift-q8-1m-1x80gb).
        work = self.root / "setup work"
        (work / "venv/bin").mkdir(parents=True)
        (work / "bin").mkdir()
        (work / "setup.sh").write_bytes((REMOTE / "setup.sh").read_bytes())
        (work / "setup.env").write_text("RUNTIME_KIND=llamacpp\nRUNTIME_URL=https://example.invalid/llama.cpp\n"
                                        "RUNTIME_COMMIT=abc\nCUDA_ARCH=120\nVLLM_VERSION=\nUV_VERSION=\n")
        (work / "manifest.json").write_text(json.dumps({"repository": "org/model", "revision": "r1"}))
        for name, body in (("bin/curl", "echo 'curl: (22) 404' >&2; exit 22"), ("bin/cmake", "touch cmake-ran"),
                           ("venv/bin/python", "echo 'hf: 401' >&2; exit 3")):
            (work / name).write_text(f"#!/usr/bin/env bash\n{body}\n")
            (work / name).chmod(0o755)
        env = {"PATH": f"{work / 'bin'}:{os.environ['PATH']}", "VAST_LLM_WORKDIR": str(work), "HOME": str(self.home)}
        result = subprocess.run(["bash", str(work / "setup.sh")], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        logs = work / "logs"
        deadline = time.monotonic() + 20
        while not all((logs / f"{step}.failed").exists() or (logs / f"{step}.done").exists() for step in ("build", "download")):
            self.assertLess(time.monotonic(), deadline, "setup steps did not finish")
            time.sleep(0.05)
        for step in ("build", "download"):
            self.assertTrue((logs / f"{step}.failed").exists(), step)
            self.assertFalse((logs / f"{step}.done").exists(), step)
        self.assertFalse((work / "cmake-ran").exists())  # the build stopped at the failed download
        self.assertIn("curl: (22) 404", (logs / "build.log").read_text())
        self.assertIn("hf: 401", (logs / "download.log").read_text())

    def test_llama_build_skips_the_downloaded_web_ui(self) -> None:
        # The latest prebuilt UI on Hugging Face no longer matched the pinned commit's asset check (live, swift-q8-1m).
        work = self.root / "setup work"
        (work / "venv/bin").mkdir(parents=True)
        (work / "bin").mkdir()
        (work / "setup.sh").write_bytes((REMOTE / "setup.sh").read_bytes())
        (work / "setup.env").write_text("RUNTIME_KIND=llamacpp\nRUNTIME_URL=https://example.invalid/llama.cpp\n"
                                        "RUNTIME_COMMIT=abc\nCUDA_ARCH=120\nVLLM_VERSION=\nUV_VERSION=\n")
        (work / "manifest.json").write_text(json.dumps({"repository": "org/model", "revision": "r1"}))
        archive = self.root / "src.tar.gz"
        (self.root / "llama.cpp-abc").mkdir()
        (self.root / "llama.cpp-abc/CMakeLists.txt").write_text("")
        subprocess.run(["tar", "-czf", str(archive), "-C", str(self.root), "llama.cpp-abc"], check=True)
        cmake = (f'echo "$*" >> "{work}/cmake.log"\n'
                 'if [ "$1" = --build ]; then mkdir -p "$2/bin"; printf "#!/bin/sh\\necho v\\n" > "$2/bin/llama-server"; '
                 'chmod +x "$2/bin/llama-server"; fi')
        for name, body in (("bin/curl", f'cp "{archive}" "${{@: -1}}"'), ("bin/cmake", cmake),
                           ("venv/bin/python", "exit 3")):
            (work / name).write_text(f"#!/usr/bin/env bash\n{body}\n")
            (work / name).chmod(0o755)
        env = {"PATH": f"{work / 'bin'}:{os.environ['PATH']}", "VAST_LLM_WORKDIR": str(work), "HOME": str(self.home)}
        subprocess.run(["bash", str(work / "setup.sh")], env=env, capture_output=True, text=True, timeout=60, check=True)
        logs = work / "logs"
        deadline = time.monotonic() + 20
        while not ((logs / "build.done").exists() or (logs / "build.failed").exists()):
            self.assertLess(time.monotonic(), deadline, "build did not finish")
            time.sleep(0.05)
        self.assertTrue((logs / "build.done").exists(), (logs / "build.log").read_text())
        configure = (work / "cmake.log").read_text().splitlines()[0]
        self.assertIn("-DLLAMA_USE_PREBUILT_UI=OFF", configure.split())
        self.assertIn("-DLLAMA_BUILD_UI=OFF", configure.split())

    def test_vllm_setup_pins_nightly_wheel_by_sha256(self) -> None:
        commit = "68a112a427a1fce0dfd9448b6ace7e43ba76e5d2"
        sha = "6e43a6dfb7d8d92cfcc504a7a2dbb6e6b87fbeb2e98e0717abdafde56b9ff413"
        wheel_url = (f"https://wheels.vllm.ai/{commit}/"
                     f"vllm-0.35.0rc1.dev305%2Bg68a112a42-cp38-abi3-manylinux_2_28_x86_64.whl#sha256={sha}")
        fake_uv = (
            "#!/usr/bin/env python3\n"
            "import json, os, pathlib, sys\n"
            "with open(os.environ['UV_LOG'], 'a') as fh:\n"
            "    fh.write(json.dumps(sys.argv[1:]) + '\\n')\n"
            "if sys.argv[1:2] == ['venv']:\n"
            "    py = pathlib.Path(sys.argv[2]) / 'bin/python'\n"
            "    py.parent.mkdir(parents=True, exist_ok=True)\n"
            "    py.write_text('#!/usr/bin/env bash\\necho vllm ok\\n')\n"
            "    py.chmod(0o755)\n"
        )
        cases = (
            ("wheels pinned",
             f"VLLM_VERSION=0.35.0rc1.dev305+g68a112a42\nVLLM_WHEELS={commit}\nVLLM_WHEEL_SHA256={sha}\n",
             ["pip", "install", "--python", None, f"vllm @ {wheel_url}"], f"vllm 0.35.0rc1.dev305+g68a112a42 {commit} {sha}"),
            ("empty wheels", "VLLM_VERSION=0.32.0\nVLLM_WHEELS=\nVLLM_WHEEL_SHA256=\n",
             ["pip", "install", "--python", None, "vllm==0.32.0"], "vllm 0.32.0"),
            ("legacy setup.env without VLLM_WHEELS", "VLLM_VERSION=0.32.0\n",
             ["pip", "install", "--python", None, "vllm==0.32.0"], "vllm 0.32.0"),
        )
        for label, extra_env, expected_install, expected_done in cases:
            with self.subTest(label):
                work = self.root / f"setup vllm {label.replace(' ', '_')}"
                (work / "uv-env/bin").mkdir(parents=True)
                (work / "logs").mkdir(parents=True)
                (work / "setup.sh").write_bytes((REMOTE / "setup.sh").read_bytes())
                (work / "setup.env").write_text(
                    "RUNTIME_KIND=vllm\nRUNTIME_URL=\nRUNTIME_COMMIT=\nCUDA_ARCH=\nUV_VERSION=0.13.0\n" + extra_env
                )
                (work / "manifest.json").write_text(json.dumps({"repository": "org/model", "revision": "r1"}))
                (work / "logs/download.done").write_text("org/model@r1\n")
                uv = work / "uv-env/bin/uv"
                uv.write_text(fake_uv)
                uv.chmod(0o755)
                uv_log = work / "uv.jsonl"
                env = {"PATH": os.environ["PATH"], "VAST_LLM_WORKDIR": str(work), "HOME": str(self.home),
                       "UV_LOG": str(uv_log)}
                subprocess.run(["bash", str(work / "setup.sh")], env=env, capture_output=True, text=True, timeout=60, check=True)
                logs = work / "logs"
                deadline = time.monotonic() + 20
                while not ((logs / "build.done").exists() or (logs / "build.failed").exists()):
                    self.assertLess(time.monotonic(), deadline, "vllm build did not finish")
                    time.sleep(0.05)
                self.assertTrue((logs / "build.done").exists(), (logs / "build.log").read_text())
                self.assertEqual((logs / "build.done").read_text().strip(), expected_done)
                calls = [json.loads(line) for line in uv_log.read_text().splitlines()]
                expected = [f"{work}/vllm/bin/python" if x is None else x for x in expected_install]
                self.assertEqual(calls[1], expected)
                self.assertNotIn("--extra-index-url", calls[1])
        with self.subTest("a re-pinned wheel hash at the same version reinstalls"):
            # Opus 2: build.done holds the wheel pin, so a new wheels_sha256 is installed and checked, not skipped.
            work = self.root / "setup_vllm_repin"
            (work / "uv-env/bin").mkdir(parents=True)
            (work / "logs").mkdir(parents=True)
            (work / "setup.sh").write_bytes((REMOTE / "setup.sh").read_bytes())
            (work / "setup.env").write_text(
                "RUNTIME_KIND=vllm\nRUNTIME_URL=\nRUNTIME_COMMIT=\nCUDA_ARCH=\nUV_VERSION=0.13.0\n"
                f"VLLM_VERSION=0.35.0rc1.dev305+g68a112a42\nVLLM_WHEELS={commit}\nVLLM_WHEEL_SHA256={sha}\n"
            )
            (work / "manifest.json").write_text(json.dumps({"repository": "org/model", "revision": "r1"}))
            (work / "logs/download.done").write_text("org/model@r1\n")
            old_pin = f"vllm 0.35.0rc1.dev305+g68a112a42 {commit} {'0' * 64}"
            (work / "logs/build.done").write_text(old_pin + "\n")
            uv = work / "uv-env/bin/uv"
            uv.write_text(fake_uv)
            uv.chmod(0o755)
            uv_log = work / "uv.jsonl"
            env = {"PATH": os.environ["PATH"], "VAST_LLM_WORKDIR": str(work), "HOME": str(self.home),
                   "UV_LOG": str(uv_log)}
            subprocess.run(["bash", str(work / "setup.sh")], env=env, capture_output=True, text=True, timeout=60, check=True)
            logs = work / "logs"
            deadline = time.monotonic() + 20
            while not ((logs / "build.done").exists() and (logs / "build.done").read_text().strip() != old_pin
                       or (logs / "build.failed").exists()):
                self.assertLess(time.monotonic(), deadline, "vllm build did not finish")
                time.sleep(0.05)
            self.assertEqual((logs / "build.done").read_text().strip(), f"vllm 0.35.0rc1.dev305+g68a112a42 {commit} {sha}")
            calls = [json.loads(line) for line in uv_log.read_text().splitlines()]
            self.assertIn(f"vllm @ {wheel_url}", calls[1])
            # The same pin again is skipped: no second install.
            subprocess.run(["bash", str(work / "setup.sh")], env=env, capture_output=True, text=True, timeout=60, check=True)
            time.sleep(0.3)
            self.assertEqual(len(uv_log.read_text().splitlines()), len(calls))
        with self.subTest("wheels without VLLM_WHEEL_SHA256 fails closed"):
            work = self.root / "setup_vllm_missing_sha"
            (work / "uv-env/bin").mkdir(parents=True)
            (work / "logs").mkdir(parents=True)
            (work / "setup.sh").write_bytes((REMOTE / "setup.sh").read_bytes())
            (work / "setup.env").write_text(
                "RUNTIME_KIND=vllm\nRUNTIME_URL=\nRUNTIME_COMMIT=\nCUDA_ARCH=\nUV_VERSION=0.13.0\n"
                f"VLLM_VERSION=0.35.0rc1.dev305+g68a112a42\nVLLM_WHEELS={commit}\n"
            )
            (work / "manifest.json").write_text(json.dumps({"repository": "org/model", "revision": "r1"}))
            (work / "logs/download.done").write_text("org/model@r1\n")
            uv = work / "uv-env/bin/uv"
            uv.write_text(fake_uv)
            uv.chmod(0o755)
            uv_log = work / "uv.jsonl"
            env = {"PATH": os.environ["PATH"], "VAST_LLM_WORKDIR": str(work), "HOME": str(self.home),
                   "UV_LOG": str(uv_log)}
            subprocess.run(["bash", str(work / "setup.sh")], env=env, capture_output=True, text=True, timeout=60, check=True)
            logs = work / "logs"
            deadline = time.monotonic() + 20
            while not ((logs / "build.done").exists() or (logs / "build.failed").exists()):
                self.assertLess(time.monotonic(), deadline, "vllm build did not finish")
                time.sleep(0.05)
            self.assertTrue((logs / "build.failed").exists())
            self.assertFalse((logs / "build.done").exists())
            calls = [json.loads(line) for line in uv_log.read_text().splitlines()]
            self.assertEqual(len(calls), 1)  # only `uv venv`, never `uv pip install`

    def test_vllm_profile_argv_is_exact(self) -> None:
        argv, work = self.serve("huihui-nvfp4-1xa100", ["--gpu-memory-utilization", "0.85"])
        setup = (self.fake / "pushed/setup.env").read_text()
        self.assertIn("RUNTIME_KIND=vllm", setup)
        self.assertIn("VLLM_VERSION=0.32.0", setup)
        self.assertIn("UV_VERSION=0.13.0", setup)
        self.assertEqual(argv, ["serve", f"{work}/model", "--served-model-name", "huihui-qwen3.8-abl-nvfp4",
                                "--host", "127.0.0.1", "--port", "18081", "--max-model-len", "131072", "--max-num-seqs", "4",
                                "--tensor-parallel-size", "2", "--language-model-only", "--reasoning-parser", "qwen3",
                                "--enable-auto-tool-choice", "--tool-call-parser", "qwen3_coder",
                                "--speculative-config", '{"method":"mtp","num_speculative_tokens":3}',
                                "--gpu-memory-utilization", "0.85"])
        manifest = json.loads((self.fake / "pushed/manifest.json").read_text())
        self.assertEqual(manifest["repository"], "sakamakismile/Huihui-Qwen3.8-27B-abliterated-NVFP4")

    def test_qwen4_vllm_profile_argv_is_exact(self) -> None:
        self.respond_pro6000()
        argv, work = self.serve("qwen4-heretic-fp8-1m-1xpro6000", [])
        setup = (self.fake / "pushed/setup.env").read_text()
        self.assertIn("RUNTIME_KIND=vllm", setup)
        self.assertIn("VLLM_VERSION=0.35.0rc1.dev305+g68a112a42", setup)
        self.assertIn("VLLM_WHEELS=68a112a427a1fce0dfd9448b6ace7e43ba76e5d2", setup)
        self.assertIn("VLLM_WHEEL_SHA256=6e43a6dfb7d8d92cfcc504a7a2dbb6e6b87fbeb2e98e0717abdafde56b9ff413", setup)
        self.assertIn("UV_VERSION=0.13.0", setup)
        self.assertIn("vllm-0.35.0rc1.dev305 (nightly wheel 68a112a427a1, prebuilt)", self.up_stdout)
        self.assertEqual(self.server_env["FLASHINFER_CUDA_ARCH_LIST"], "12.0a")
        self.assertEqual(self.server_env["VLLM_USE_RUST_FRONTEND"], "1")
        self.assertIn("same server, own Pi windows: vast/qwen4-35b-a3b-heretic-fp8-1m-orch "
                      "vast/qwen4-35b-a3b-heretic-fp8-1m-lane", self.up_stdout)
        self.assertEqual(argv, ["serve", f"{work}/model", "--served-model-name", "qwen4-35b-a3b-heretic-fp8-1m",
                                "qwen4-35b-a3b-heretic-fp8-1m-orch", "qwen4-35b-a3b-heretic-fp8-1m-lane",
                                "--host", "127.0.0.1", "--port", "18081", "--max-model-len", "1048576", "--max-num-seqs", "8",
                                "--tensor-parallel-size", "2", "--trust-remote-code", "--language-model-only",
                                "--quantization", "fp8", "--enable-prefix-caching", "--disable-flashinfer-autotune",
                                "--kv-cache-dtype", "fp8", "--attention-config.indexer_kv_dtype", "fp8",
                                "--gpu-memory-utilization", "0.92", "--enable-auto-tool-choice",
                                "--tool-call-parser", "qwen4", "--reasoning-parser", "qwen4"])
        manifest = json.loads((self.fake / "pushed/manifest.json").read_text())
        self.assertEqual(manifest["repository"], "synthetic0x/Qwen4-35B-A3B-Heretic")
        self.assertEqual(manifest["revision"], "8eaf42bdb95da44be1b5bbb58d32ccb73fdd3385")
        self.assertEqual(len(manifest["files"]), 35)

    def respond_pro6000(self) -> None:
        """One PRO 6000 offer whose container share (a quarter of 512 GB) meets the FP8 profile's RAM floor."""
        self.respond("offers.json", [{"id": 4242, "num_gpus": 1, "gpu_name": "RTX PRO 6000 S", "gpu_ram": 97887,
                                      "dph_total": 1.68, "inet_down": 5000, "reliability": 0.99, "cpu_ram": 524288,
                                      "gpu_frac": 0.25}])

    def test_legacy_serve_env_without_aliases(self) -> None:
        # Neon 7: an instance prepared before pi_aliases has no SERVED_ALIASES in serve.env; serve.sh runs under
        # set -u and must still serve the base name alone.
        self.respond_pro6000()
        argv, _ = self.serve(FP8, [], drop=("SERVED_ALIASES",))
        self.assertNotIn("SERVED_ALIASES", (self.root / "workspace with spaces/serve.env").read_text())
        names = argv[argv.index("--served-model-name") + 1:argv.index("--host")]
        self.assertEqual(names, ["qwen4-35b-a3b-heretic-fp8-1m"])

    def test_qwen4_llama_profile_argv_is_exact(self) -> None:
        # Neon 7: the Qwen4 llama.cpp profiles on the pinned v1.1.1 commit, measured flags included.
        argv, _ = self.serve("qwen4-heretic-q8-1m-1x80gb", [])
        setup = (self.fake / "pushed/setup.env").read_text()
        self.assertIn("RUNTIME_KIND=llama.cpp", setup)
        self.assertIn("RUNTIME_COMMIT=1579b02545274244eb159d204218d8dfab37baf0", setup)
        self.assertIn("CUDA_ARCH=80\\;90\\;120", setup)
        self.assertIn("SERVED_ALIASES=''", (self.fake / "pushed/serve.env").read_text())
        self.assertEqual(argv, ["-m", "model/Qwen4-35B-A3B-Heretic-Q8_0.gguf", "--alias", "qwen4-35b-a3b-heretic-q8-1m",
                                "--host", "127.0.0.1", "--port", "18081", "-ngl", "999", "-c", "1048576", "-np", "1",
                                "--slots", "--metrics", "--cache-reuse", "256", "--cache-ram", "32768",
                                "-b", "2048", "-ub", "2048", "--flash-attn", "on", "-ctk", "q8_0", "-ctv", "q8_0",
                                "--jinja", "--reasoning-format", "deepseek", "--temp", "1.0", "--top-p", "0.95",
                                "--top-k", "20", "--min-p", "0.0"])

    def test_vllm_profiles_rent_hosts_whose_driver_runs_cuda_13(self) -> None:
        # vLLM 0.32.0 installs a CUDA 13 torch: on a host whose driver tops out at 12.8 the engine died with
        # "The NVIDIA driver on your system is too old (found version 12080)" (live, swift-nvfp4-1m-1xa100-80).
        doc = vast_profiles.load(KIT / "profiles.json")
        for name, profile in doc["profiles"].items():
            if profile["runtime"].startswith("vllm"):
                self.assertIn("cuda_vers>=13.0", profile["offer"], name)

    def test_moe_profiles_use_the_measured_micro_batch(self) -> None:
        # Experts in host RAM: each prefill micro-batch copies the experts over PCIe, so bigger ones mean fewer copies.
        # DeepSeek on a PRO 6000 (live): 11k tokens in 10.9 s at -ub 2048, 7.5 s at 8192, same decode, VRAM 83.4/95.6 GiB.
        doc = vast_profiles.load(KIT / "profiles.json")
        for name in ("glm-moe-1xpro6000", "deepseek-moe-1xpro6000"):
            args = doc["profiles"][name]["server_args"]
            self.assertEqual(args[args.index("-b") + 1], "8192", name)
            self.assertEqual(args[args.index("-ub") + 1], "8192", name)
        # GLM decode follows the GPU expert cache (live, PRO 6000): 32 GiB 12.2 tok/s, 64 GiB 20.6, 72 GiB 23.0 with
        # 92.7/95.6 GiB VRAM in use; -ub 16384 with 48 GiB prefilled 7-19% faster but decoded 15.9.
        glm = doc["profiles"]["glm-moe-1xpro6000"]["server_args"]
        self.assertEqual(glm[glm.index("--moe-cache-mib") + 1], "73728")

    def test_vllm_on_blackwell_pins_the_flashinfer_arch_the_image_nvcc_builds(self) -> None:
        # FlashInfer 0.7 names SM120 "12.0f", which needs nvcc >= 12.9; the image ships 12.8, so its arch probe failed
        # and the engine died with "FlashInfer requires GPUs with sm75 or higher" (live, swift-bf16-768k-1xpro6000).
        doc = vast_profiles.load(KIT / "profiles.json")
        for name, profile in doc["profiles"].items():
            if profile["runtime"].startswith("vllm") and "RTX PRO 6000" in profile["offer"]:
                self.assertEqual(profile.get("server_env", {}).get("FLASHINFER_CUDA_ARCH_LIST"), "12.0a", name)
        self.assertIn("cuda-12.8", doc["image"])  # revisit the pin when the image's CUDA toolkit moves to 12.9+

    def test_fp8_lm_head_checkpoint_uses_marlin_on_ampere(self) -> None:
        # The swift-abliterated NVFP4 checkpoint keeps lm_head in compressed-tensors FP8; on an A100 vLLM 0.32.0
        # serves it weight-only and tries Humming first, whose NVRTC JIT failed live (libnvrtc-builtins.so.13.0).
        doc = vast_profiles.load(KIT / "profiles.json")
        for name in ("swiftabl-nvfp4-1xa100", "swiftabl-nvfp4-1m-1xa100-80"):
            args = doc["profiles"][name]["server_args"]
            self.assertEqual(args[args.index("--linear-backend") + 1], "marlin", name)
        argv, _ = self.serve("swiftabl-nvfp4-1xa100", [])
        self.assertEqual(argv[-2:], ["--linear-backend", "marlin"])

    def test_long_context_vllm_profile(self) -> None:
        argv, _ = self.serve("huihui-nvfp4-1m-1xa100-80", [])
        self.assertEqual(self.long_env, "1")
        self.assertEqual(argv[argv.index("--served-model-name") + 1], "huihui-qwen3.8-abl-nvfp4-1m")
        self.assertEqual(argv[argv.index("--max-model-len") + 1], "1010000")
        self.assertEqual(argv[argv.index("--kv-cache-dtype") + 1], "fp8")
        rope = json.loads(argv[argv.index("--hf-overrides") + 1])["text_config"]["rope_parameters"]
        self.assertEqual((rope["rope_type"], rope["factor"], rope["original_max_position_embeddings"]), ("yarn", 4.0, 262144))
        # The rest of the RoPE block must be the checkpoint's own, or YaRN would change more than the scaling.
        self.assertEqual({k: v for k, v in rope.items() if k not in ("rope_type", "factor", "original_max_position_embeddings")},
                         {"mrope_interleaved": True, "mrope_section": [11, 11, 10], "rope_theta": 10000000, "partial_rotary_factor": 0.25})

    def test_long_context_llama_profile(self) -> None:
        argv, _ = self.serve("swift-q8-1m-1x80gb", [])
        self.assertIsNone(self.long_env)
        self.assertEqual(argv[argv.index("-c") + 1], "1010000")
        for flag, value in (("--rope-scaling", "yarn"), ("--rope-scale", "4"), ("--yarn-orig-ctx", "262144"), ("-ctk", "q8_0"), ("-ctv", "q8_0")):
            self.assertEqual(argv[argv.index(flag) + 1], value)
        self.assertEqual((self.fake / "pushed/setup.env").read_text().count("CUDA_ARCH=80\\;90\\;120"), 1)

    def test_llama_profile_argv_is_exact(self) -> None:
        argv, _ = self.serve("swift-q8-1x48gb", [])
        setup = (self.fake / "pushed/setup.env").read_text()
        self.assertIn("RUNTIME_KIND=llama.cpp", setup)
        self.assertIn("CUDA_ARCH=86\\;89", setup)  # printf %q; sourced back as 86;89
        self.assertEqual(argv, ["-m", "model/Swift-1.5-Qwen3.8-27B-Abliterated.Q8_0.gguf", "--alias", "swift-1.5-abl-q8",
                                "--host", "127.0.0.1", "--port", "18081", "-ngl", "999", "-c", "131072", "-np", "1",
                                "--slots", "--metrics", "--cache-reuse", "256", "--cache-ram", "32768", "-b", "2048", "-ub", "512", "--flash-attn", "auto", "--jinja",
                                "--reasoning-format", "deepseek", "--temp", "1.0", "--top-p", "0.95", "--top-k", "20",
                                "--min-p", "0.0"])


    def test_moe_profile_streams_large_batches_with_the_container_threads(self) -> None:
        argv, _ = self.serve("glm-moe-1xpro6000", [], cpu_max="3200000 100000")  # 32 of the host's cores
        self.assertEqual(argv[argv.index("-t") + 1], "32")
        self.assertLess(argv.index("-t"), argv.index("--cpu-moe"))  # profile and extra flags come later and win
        for flag, value in (("--moe-cache-mib", "73728"), ("-b", "8192"), ("-ub", "8192")):  # measured on Vast
            self.assertEqual(argv[argv.index(flag) + 1], value)

    def test_no_cpu_quota_leaves_llama_threads_alone(self) -> None:
        argv, _ = self.serve("swift-q8-1x48gb", [], cpu_max="max 100000")
        self.assertNotIn("-t", argv)


SNAPSHOT = """0, NVIDIA RTX PRO 6000 Blackwell Max-Q Workstation Edition, 82640, 97887, 5, 5, 16, 16
--- cpu.max
6100000 100000
--- memory.max
270582939648
--- meminfo
MemTotal:       1056000000 kB
"""


class BenchTests(KitTestCase):
    """`vast-llm bench` against a fake OpenAI-compatible server on 127.0.0.1 (the tunnel's port)."""

    def setUp(self) -> None:
        super().setUp()
        self.mode, self.answer, self.tool, self.cache = "llama", "155", True, True
        self.requests: list[tuple[dict[str, str], dict[str, object]]] = []
        test = self

        class Handler(BaseHTTPRequestHandler):
            def reply(self, body: object, status: int = 200) -> None:
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self) -> None:
                self.reply({"status": "ok"} if self.path == "/health" else {"error": "not found"},
                           200 if self.path == "/health" else 404)

            def do_POST(self) -> None:
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                test.requests.append((dict(self.headers), body))
                if self.path != "/v1/chat/completions":
                    return self.reply({"error": "not found"}, 404)
                if "tools" in body:
                    calls = [{"id": "c1", "type": "function", "function": {
                        "name": "get_weather", "arguments": json.dumps({"city": "Paris", "unit": "celsius"})}}]
                    message = {"role": "assistant", "content": None if test.tool else "It is sunny.",
                               "tool_calls": calls if test.tool else []}
                    return self.reply({"choices": [{"message": message, "finish_reason": "tool_calls" if test.tool else "stop"}]})
                if body.get("stream"):
                    return self.stream(body)
                return self.prefill(body)

            def stream(self, body: dict) -> None:
                thinking = body["chat_template_kwargs"]["enable_thinking"]
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                deltas = ([{"reasoning_content": "From 14:35 to 17:10 is 2 h 35 min. "}] if thinking else []) + (
                    [{"content": "The trip takes\n"}, {"content": test.answer}] if thinking else [{"content": "word "}] * 60)
                for delta in deltas:
                    self.wfile.write(f"data: {json.dumps({'choices': [{'delta': delta, 'finish_reason': None}]})}\n\n".encode())
                last: dict = {"choices": [{"delta": {}, "finish_reason": "stop"}]}
                if test.mode == "llama":
                    last["timings"] = {"predicted_n": len(deltas) + 10, "predicted_per_second": 54.2, "prompt_n": 30, "cache_n": 0}
                else:
                    self.wfile.write(f"data: {json.dumps(last)}\n\n".encode())
                    last = {"choices": [], "usage": {"completion_tokens": len(deltas) + 10, "prompt_tokens": 30}}
                self.wfile.write(f"data: {json.dumps(last)}\n\ndata: [DONE]\n\n".encode())

            def prefill(self, body: dict) -> None:
                prompt = body["messages"][0]["content"]
                seen = any(b.get("messages", [{}])[0].get("content") == prompt for _, b in test.requests[:-1])
                hit = seen and test.cache
                time.sleep(0.01 if hit else 0.2)
                answer: dict = {"choices": [{"message": {"role": "assistant", "content": "OK"}, "finish_reason": "stop"}]}
                if test.mode == "llama":
                    answer["timings"] = {"prompt_n": 4 if hit else 13004, "cache_n": 13000 if hit else 0,
                                         "prompt_ms": 5.0 if hit else 20000.0, "prompt_per_second": 800.0 if hit else 650.2}
                else:
                    answer["usage"] = {"prompt_tokens": 13004, "completion_tokens": 1,
                                       "prompt_tokens_details": {"cached_tokens": 12992 if hit else 0}}
                self.reply(answer)

            def log_message(self, *args: object) -> None:
                pass

        # Port 0: the server holds the port it got from the start (no free-then-reuse race); the kit's tunnel
        # port follows it.
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self.server.server_address[1]
        self.env["VAST_LLM_PORT"] = str(self.port)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.state_dir = self.home / ".local/state/vast-llm"
        (self.fake / "responses/snapshot.txt").write_text(SNAPSHOT)

    def record(self, profile: str, ssh: bool = True) -> None:
        self.state_dir.mkdir(parents=True, exist_ok=True)
        (self.state_dir / "instance").write_text(f"id=777\nprofile={profile}\ndph=5.5\ndeadline={int(time.time()) + 3600}\n")
        if ssh:
            (self.state_dir / "ssh").mkdir(exist_ok=True)
            (self.state_dir / "ssh/config").write_text("Host vast-llm\n")

    def reports(self) -> list[Path]:
        return sorted((self.state_dir / "bench").glob("*.json"))

    def test_llama_report_has_stable_keys_server_timings_and_snapshot(self) -> None:
        self.record("glm-abl-4xa100")
        result = self.run_kit("bench", "--json")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        report = json.loads(result.stdout)
        saved = self.reports()
        self.assertEqual(len(saved), 1)
        self.assertEqual(json.loads(saved[0].read_text()), report)
        self.assertEqual(saved[0].stat().st_mode & 0o777, 0o600)
        self.assertIn(str(saved[0]), result.stderr)
        self.assertEqual(set(report), {"schema", "profile", "model", "runtime", "runtime_kind", "endpoint", "instance",
                                       "dph_total", "started_at", "finished_at", "duration_s", "pass", "tests", "server",
                                       "server_note"})
        self.assertEqual((report["profile"], report["model"], report["runtime"], report["runtime_kind"], report["instance"]),
                         ("glm-abl-4xa100", "glm-5.3-flash-abl", "llama.cpp-v0.7.0", "llama.cpp", "777"))
        self.assertEqual(report["endpoint"], f"http://127.0.0.1:{self.port}/v1")
        self.assertTrue(report["pass"])
        tests = report["tests"]
        self.assertEqual(set(tests), {"reasoning", "decode", "tool_call", "prefill"})
        reasoning = tests["reasoning"]
        self.assertEqual((reasoning["answer"], reasoning["answer_ok"], reasoning["source"], reasoning["tok_s"]),
                         (155, True, "server", 54.2))
        self.assertIsNotNone(reasoning["ttft_s"])
        self.assertGreater(reasoning["reasoning_chars"], 0)
        self.assertTrue(tests["decode"]["thinking_off"])
        self.assertEqual(tests["decode"]["completion_tokens"], 70)
        self.assertEqual((tests["tool_call"]["name"], tests["tool_call"]["arguments"]["city"]), ("get_weather", "Paris"))
        [prefill] = tests["prefill"]
        self.assertEqual(prefill["source"], "synthetic")
        self.assertEqual((prefill["cold"]["prompt_tokens"], prefill["cold"]["prompt_tok_s"], prefill["cold"]["source"]),
                         (13004, 650.2, "server"))
        self.assertEqual((prefill["cached"]["cached_tokens"], prefill["cache_hit"]), (13000, True))
        server = report["server"]
        self.assertEqual((len(server["gpus"]), server["gpus"][0]["pcie_gen"], server["gpus"][0]["pcie_width"]), (1, 5, 16))
        self.assertEqual((server["cpu_quota_cores"], server["memory_limit_gb"]), (61.0, 270.6))
        self.assertIsNone(report["server_note"])
        self.assertIn("nvidia-smi --query-gpu", self.log("ssh.log"))
        # Thinking on for the reasoning answer, off for decode, tool call and prefill; no credentials sent.
        bodies = [body for _, body in self.requests]
        self.assertEqual([b["chat_template_kwargs"]["enable_thinking"] for b in bodies], [True, False, False, False, False])
        self.assertTrue(all(b["model"] == "glm-5.3-flash-abl" for b in bodies))
        self.assertFalse(any("authorization" in {k.lower() for k in headers} for headers, _ in self.requests))
        self.assertEqual(bodies[3]["messages"], bodies[4]["messages"])  # cached run repeats the cold prompt exactly
        # A second run is a second report; its synthetic prompt starts with a new nonce (cold again).
        self.assertEqual(self.run_kit("bench").returncode, 0)
        self.assertEqual(len(self.reports()), 2)
        self.assertNotEqual(self.requests[3][1]["messages"], self.requests[8][1]["messages"])

    def test_vllm_usage_and_prefill_files_without_printing_them(self) -> None:
        self.mode = "vllm"
        self.record("swift-nvfp4-1xa100")
        files = []
        for name in ("repo-a.txt", "repo-b.md"):
            path = self.root / name
            path.write_text(f"SECRET-LOOKING CONTENT {name} " * 200)
            files.append(str(path))
        result = self.run_kit("bench", "--prefill", *files)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("SECRET-LOOKING", result.stdout + result.stderr)
        for line in ("reasoning  PASS", "decode     PASS", "tool_call  PASS", "prefill    PASS  repo-a.txt", "prefill    PASS  repo-b.md",
                     "server     1 GPU", "all tests passed"):
            self.assertIn(line, result.stdout)
        report = json.loads(self.reports()[0].read_text())
        self.assertNotIn("SECRET-LOOKING", json.dumps(report))
        self.assertEqual(report["runtime_kind"], "vllm")
        self.assertEqual(report["tests"]["reasoning"]["source"], "usage")
        self.assertEqual(report["tests"]["decode"]["completion_tokens"], 70)
        prefill = report["tests"]["prefill"]
        self.assertEqual([p["source"] for p in prefill], ["repo-a.txt", "repo-b.md"])
        self.assertEqual((prefill[0]["cold"]["source"], prefill[0]["cold"]["cached_tokens"], prefill[0]["cached"]["cached_tokens"],
                          prefill[0]["cached"]["processed_tokens"]), ("usage", 0, 12992, 12))
        self.assertTrue(all(p["cache_hit"] for p in prefill))
        self.assertTrue(any("repo-a.txt" in body["messages"][0]["content"] for _, body in self.requests))
        missing = self.run_kit("bench", "--prefill", str(self.root / "absent.txt"))
        self.assertNotEqual(missing.returncode, 0)
        self.assertIn("absent.txt", missing.stderr)

    def test_failures_keep_the_report_shape_and_exit_nonzero(self) -> None:
        self.answer, self.tool, self.cache = "154", False, False
        self.record("glm-abl-4xa100", ssh=False)
        result = self.run_kit("bench", "--json")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertNotIn("may still be billing", result.stdout + result.stderr)
        report = json.loads(result.stdout)
        self.assertFalse(report["pass"])
        tests = report["tests"]
        self.assertEqual((tests["reasoning"]["pass"], tests["reasoning"]["answer"]), (False, 154))
        self.assertEqual((tests["tool_call"]["pass"], tests["tool_call"]["name"]), (False, None))
        self.assertTrue(tests["decode"]["pass"])
        self.assertEqual((tests["prefill"][0]["pass"], tests["prefill"][0]["cache_hit"]), (False, False))
        self.assertIsNone(report["server"])
        self.assertIn("no kit SSH config", report["server_note"])
        self.assertEqual(self.log("ssh.log"), "")
        self.assertEqual(len(self.reports()), 1)

    def test_bench_needs_a_recorded_instance_and_an_answering_tunnel(self) -> None:
        result = self.run_kit("bench")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no recorded instance", result.stderr)
        self.record("glm-abl-4xa100")
        self.env["VAST_LLM_PORT"] = str(closed_port(self))
        down = self.run_kit("bench")
        self.assertNotEqual(down.returncode, 0)
        self.assertIn("does not answer", down.stderr)
        self.assertNotIn("Traceback", down.stderr)
        self.assertNotIn("may still be billing", down.stdout + down.stderr)
        self.assertEqual(self.requests, [])
        self.assertFalse((self.state_dir / "bench").exists())


class ComponentTests(unittest.TestCase):
    """The opt-in bootstrap component: file-only install of launcher, kit and the /vast Pi package."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="vast-component-")
        self.addCleanup(temporary.cleanup)
        self.home = Path(temporary.name).resolve() / "home with spaces"
        self.home.mkdir()
        # VAST_API_KEY may be exported by the developer's own secrets.zsh: never let a real key into these tests.
        self.env = patch.dict(os.environ, {"HOME": str(self.home), "PI_CODING_AGENT_DIR": "", "VAST_LLM_PORT": "18081",
                                           "VAST_API_KEY": ""})
        self.env.start()
        self.addCleanup(self.env.stop)

    def install(self, *, dry: bool = False) -> None:
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=dry)
        # Fail if the file-only component attempts any dependency, network or credential command.
        with contextlib.redirect_stdout(io.StringIO()), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            app.apply_install(components=["vast-llm"], dependencies=[], skip_dependency_install=True, deps_only=False)

    def test_opt_in_and_declared(self) -> None:
        component = MANIFEST["components"]["vast-llm"]
        self.assertEqual(component["kind"], "sync_gpu_kit")
        for platform in ("darwin", "linux", "default"):
            self.assertNotIn("vast-llm", MANIFEST["defaults"]["components"][platform])
        baseline = json.loads((REPO / "dotfiles/pi/.pi/agent/settings.json").read_text())
        self.assertIn({"source": "./packages/pi-gpu", "extensions": []}, baseline["packages"])  # the kits' package (#174)

    def test_install_is_file_only_idempotent_and_enables_pi(self) -> None:
        agent = self.home / ".pi/agent"
        agent.mkdir(parents=True)
        (agent / "models.json").write_text(json.dumps({"providers": {"zai": {"apiKey": "keep-me"}}}))
        self.install()
        code = self.home / ".local/share/vast-llm"
        for name, (source, executable) in gpu_install.files("vast-llm").items():
            self.assertEqual((code / name).read_bytes(), (REPO / source).read_bytes(), name)
            self.assertEqual(bool((code / name).stat().st_mode & 0o111), executable, name)
        # The generic layer's helpers, never another provider's files (no cross-provider reach-over).
        self.assertTrue((code / "lib/gpu_common.py").is_file())
        self.assertFalse((code / "lib/colab_profiles.py").exists())
        for name in gpu_install.PACKAGE:
            self.assertEqual((agent / "packages/pi-gpu" / name).read_bytes(),
                             (REPO / "pi-packages/pi-gpu" / name).read_bytes())
        # The shared runner its index.ts imports comes with the kit (pi-packages/pi-gpu/test/test_one_kit_home.py loads it).
        self.assertEqual((agent / "packages/pi-gpu/gpu-job.ts").read_bytes(),
                         (REPO / "pi-packages/pi-gpu/gpu-job.ts").read_bytes())
        self.assertIn({"source": "./packages/pi-gpu", "extensions": ["index.ts"]},
                      json.loads((agent / "settings.json").read_text())["packages"])
        models = json.loads((agent / "models.json").read_text())["providers"]
        self.assertEqual(models["zai"], {"apiKey": "keep-me"})
        self.assertEqual(models["vast"]["baseUrl"], "http://127.0.0.1:18081/v1")
        self.assertFalse((self.home / ".local/state/vast-llm").exists())
        self.assertEqual(gpu_install.plan(REPO, self.home, "vast-llm"), [])
        # The installed launcher works without the checkout (its own copy of the shared helper).
        result = subprocess.run([str(self.home / ".local/bin/vast-llm"), "profiles"], env={**os.environ, "PATH": os.environ["PATH"]},
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("glm-abl-4xrtx6000d", result.stdout)

    def test_vast_models_join_an_existing_model_scope(self) -> None:
        from gpu_common import allow_models
        agent = self.home / ".pi/agent"
        agent.mkdir(parents=True)
        (agent / "settings.json").write_text(json.dumps({"enabledModels": ["zai/glm-5.3-flash", "colab/x"]}))
        self.install()
        self.assertEqual(json.loads((agent / "settings.json").read_text())["enabledModels"],
                         ["zai/glm-5.3-flash", "colab/x", "vast/*"])
        self.assertEqual(gpu_install.plan(REPO, self.home, "vast-llm"), [])  # added once, then stable
        self.assertNotIn("enabledModels", allow_models({"theme": "x"}, "vast/*"))  # no scope: Pi offers every model

    def test_both_kits_installed_together_are_idempotent(self) -> None:
        from pi_config import enable_gpu_kit
        agent = self.home / ".pi/agent"
        agent.mkdir(parents=True)
        baseline = ["npm:first@1", {"source": "./packages/pi-gpu", "extensions": []}, "npm:last@1"]
        (agent / "settings.json").write_text(json.dumps({"theme": "keep", "packages": baseline}))
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            for _ in range(2):
                app.apply_install(components=["colab-llm", "vast-llm"], dependencies=[], skip_dependency_install=True, deps_only=False)
        settings = json.loads((agent / "settings.json").read_text())
        self.assertEqual(settings["packages"], ["npm:first@1", {"source": "./packages/pi-gpu", "extensions": ["index.ts"]},
                                                "npm:last@1"])
        self.assertEqual(settings["theme"], "keep")
        self.assertEqual(gpu_install.plan(REPO, self.home, "colab-llm"), [])
        self.assertEqual(gpu_install.plan(REPO, self.home, "vast-llm"), [])
        # The helper: in place, deduplicated, appended only when absent (loading the one extension), and a former
        # per-kit extension (#227) dropped from the filter.
        self.assertEqual(enable_gpu_kit({"packages": ["a", {"source": "./packages/pi-gpu", "extensions": []}, {"source": "./packages/pi-gpu"}]}, "vast")["packages"],
                         ["a", {"source": "./packages/pi-gpu", "extensions": ["index.ts"]}])
        self.assertEqual(enable_gpu_kit({}, "vast")["packages"], [{"source": "./packages/pi-gpu", "extensions": ["index.ts"]}])
        self.assertEqual(enable_gpu_kit({"packages": [{"source": "./packages/pi-gpu", "extensions": ["colab/index.ts", "x.ts"]}]},
                                        "vast")["packages"], [{"source": "./packages/pi-gpu", "extensions": ["x.ts", "index.ts"]}])

    def install_into(self, home: Path, components: tuple[str, ...]) -> None:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()), patch.dict(os.environ, {"HOME": str(home)}), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
            for component in components:
                app.apply_install(components=[component], dependencies=[], skip_dependency_install=True, deps_only=False)

    def test_colab_and_vast_scopes_join_in_either_order(self) -> None:
        scoped = ["zai/glm-5.3-flash", "colab/x"]
        for order, expected in (
            (("colab-llm", "vast-llm"), ["zai/glm-5.3-flash", "colab/x", "colab/*", "vast/*"]),
            (("vast-llm", "colab-llm"), ["zai/glm-5.3-flash", "colab/x", "vast/*", "colab/*"]),
        ):
            with self.subTest(order=order), tempfile.TemporaryDirectory(prefix="vast-order-") as temporary:
                home = Path(temporary).resolve() / "home"
                agent = home / ".pi/agent"
                agent.mkdir(parents=True)
                (agent / "settings.json").write_text(json.dumps({"enabledModels": scoped}))
                for _ in range(2):  # the second pass must change nothing
                    self.install_into(home, order)
                self.assertEqual(json.loads((agent / "settings.json").read_text())["enabledModels"], expected)
                self.assertEqual(gpu_install.plan(REPO, home, "colab-llm"), [])
                self.assertEqual(gpu_install.plan(REPO, home, "vast-llm"), [])

    def assert_key(self, path: Path, expected: str) -> None:
        """Compare a key file without ever printing its content (a failure must not leak a real key)."""
        self.assertTrue(path.read_text() == expected, f"{path.name} does not hold the expected fixture (content not shown)")

    def install_reading_secrets(self) -> str:
        """Install with the real zsh secrets reader (the other tests forbid every subprocess)."""
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        output = io.StringIO()
        with contextlib.redirect_stdout(output), patch.object(BootstrapApp, "pi_api_keys", return_value={}):
            app.apply_install(components=["vast-llm"], dependencies=[], skip_dependency_install=True, deps_only=False)
        return output.getvalue()

    @unittest.skipUnless(shutil.which("zsh"), "zsh not installed")
    def test_vast_api_key_comes_from_zsh_secrets(self) -> None:
        key = self.home / ".config/vastai/vast_api_key"
        secrets = self.home / ".config/zsh/secrets.zsh"
        secrets.parent.mkdir(parents=True)
        secrets.write_text('export VAST_API_KEY="replace-me"\n')
        self.install_reading_secrets()
        self.assertFalse(key.exists(), "the template placeholder is not a key")
        secrets.write_text('export VAST_API_KEY="fixture-vast-key"\n')
        output = self.install_reading_secrets()
        self.assert_key(key, "fixture-vast-key")
        self.assertEqual(key.stat().st_mode & 0o777, 0o600)
        self.assertNotIn("fixture-vast-key", output)
        self.assertNotIn("fixture-vast-key", (self.home / ".local/share/vast-llm/.loomatic-managed.json").read_text())
        self.assertEqual(gpu_install.plan(REPO, self.home, "vast-llm"), [])
        key.chmod(0o644)
        self.assertEqual([w.path for w in gpu_install.plan(REPO, self.home, "vast-llm")], [key])  # permissions are restored too

    def test_vast_api_key_from_environment_and_left_alone_without_one(self) -> None:
        key = self.home / ".config/vastai/vast_api_key"
        key.parent.mkdir(parents=True)
        key.write_text("set-by-the-cli")
        self.install()  # no secrets file, no VAST_API_KEY: the CLI's own key stays
        self.assert_key(key, "set-by-the-cli")
        os.environ["VAST_API_KEY"] = "fixture-env-key"
        self.addCleanup(os.environ.pop, "VAST_API_KEY", None)
        self.install()
        self.assert_key(key, "fixture-env-key")
        self.assertEqual(key.stat().st_mode & 0o777, 0o600)

    def test_dry_run_writes_nothing(self) -> None:
        self.install(dry=True)
        self.assertEqual([p for p in self.home.rglob("*") if p.is_file()], [])

    def test_modified_installed_file_is_preserved(self) -> None:
        self.install()
        launcher = self.home / ".local/share/vast-llm/vast-llm"
        launcher.write_text("local edit")
        with self.assertRaises(ValueError):
            gpu_install.plan(REPO, self.home, "vast-llm")
        self.assertEqual(launcher.read_text(), "local edit")

    def test_honors_pi_coding_agent_dir(self) -> None:
        custom = self.home / "custom agent"
        os.environ["PI_CODING_AGENT_DIR"] = str(custom)
        self.install()
        self.assertTrue((custom / "packages/pi-gpu/index.ts").is_file())
        self.assertTrue((custom / "packages/pi-gpu/gpu-job.ts").is_file())
        self.assertIn("vast", json.loads((custom / "models.json").read_text())["providers"])
        self.assertFalse((self.home / ".pi/agent/packages").exists())


class GuardTests(unittest.TestCase):
    """remote/guard.py against a local fake Vast API."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="vast-guard-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        # On the instance, the shared watch.py is pushed next to guard.py.
        self.remote = self.root / "remote"
        self.remote.mkdir()
        shutil.copy(KIT / "remote/guard.py", self.remote)
        shutil.copy(REMOTE / "watch.py", self.remote)
        self.calls: list[tuple[str, str, str, bytes]] = []
        self.delete_status = 200
        self.metrics: str | None = None
        tests = self

        class Handler(BaseHTTPRequestHandler):
            def handle_one(self, method: str) -> None:
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                tests.calls.append((method, self.path, self.headers.get("Authorization", ""), body))
                if method == "GET" and self.path == "/metrics":
                    if tests.metrics is None:
                        self.send_response(503)
                        self.end_headers()
                        return
                    data = tests.metrics.encode()
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(data)))
                    self.end_headers()
                    self.wfile.write(data)
                    return
                if method == "GET" and self.path == "/api/v0/instances/77/":
                    status, reply = 200, {"instances": {"id": 77, "actual_status": "running"}}
                elif method == "GET":  # the container key is scoped to its instance: listing is refused
                    status, reply = 401, {}
                elif method == "DELETE":
                    status, reply = tests.delete_status, {"success": tests.delete_status == 200}
                else:
                    status, reply = 200, {"success": True}
                data = json.dumps(reply).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self) -> None:
                self.handle_one("GET")

            def do_DELETE(self) -> None:
                self.handle_one("DELETE")

            def do_PUT(self) -> None:
                self.handle_one("PUT")

            def log_message(self, *args: object) -> None:
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)  # cleanups run last-in first-out: shutdown, then close
        self.addCleanup(server.shutdown)
        self.deadline = self.root / "deadline"
        self.idle = self.root / "idle"
        port = server.server_address[1]
        self.env = {"PATH": os.environ["PATH"], "HOME": str(self.root), "CONTAINER_API_KEY": "secret-token",
                    "VAST_LLM_GUARD_API": f"http://127.0.0.1:{port}/api", "VAST_LLM_GUARD_DEADLINE": str(self.deadline),
                    "VAST_LLM_GUARD_IDLE": str(self.idle), "VAST_LLM_GUARD_METRICS": f"http://127.0.0.1:{port}/metrics",
                    "VAST_LLM_GUARD_POLL": "0.05"}

    def guard(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, "-I", str(self.remote / "guard.py"), "77", *args], env=self.env,
                              text=True, capture_output=True, timeout=60)

    def test_destroys_exact_instance_at_deadline_without_printing_key(self) -> None:
        self.deadline.write_text(str(int(time.time()) - 1))
        result = self.guard()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([(m, p, a) for m, p, a, _ in self.calls], [("DELETE", "/api/v0/instances/77/", "Bearer secret-token")])
        self.assertNotIn("secret-token", result.stdout + result.stderr)

    def test_missing_deadline_fires_instead_of_running_forever(self) -> None:
        result = self.guard()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.calls[0][0], "DELETE")

    def test_failed_destroy_falls_back_to_stop_and_says_disk_bills(self) -> None:
        self.deadline.write_text("0")
        self.delete_status = 500
        result = self.guard()
        self.assertEqual(result.returncode, 1)
        self.assertEqual([m for m, *_ in self.calls], ["DELETE", "DELETE", "DELETE", "PUT"])
        self.assertEqual(json.loads(self.calls[-1][3]), {"state": "stopped"})
        self.assertIn("disk still bills", result.stdout)

    def reason(self, result: subprocess.CompletedProcess[str]) -> str:
        return [json.loads(line) for line in result.stdout.splitlines() if '"destroy"' in line][-1]["reason"]

    def test_idle_server_is_destroyed(self) -> None:
        self.deadline.write_text(str(int(time.time()) + 600))
        self.idle.write_text("0.005")  # 0.3 s
        self.metrics = "# HELP x\nllamacpp:prompt_tokens_total 120\nllamacpp:tokens_predicted_total 40\nllamacpp:requests_processing 0\n"
        result = self.guard()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.reason(result), "idle")
        self.assertEqual(self.calls[-1][:2], ("DELETE", "/api/v0/instances/77/"))

    def test_busy_server_waits_for_the_deadline(self) -> None:
        self.deadline.write_text(str(int(time.time()) + 2))
        self.idle.write_text("0.005")
        self.metrics = 'vllm:num_requests_running{model_name="m"} 1\nvllm:prompt_tokens_total{model_name="m"} 5\n'
        self.assertEqual(self.reason(self.guard()), "deadline")

    def test_idle_clock_waits_until_the_server_answers(self) -> None:
        self.deadline.write_text(str(int(time.time()) + 2))
        self.idle.write_text("0.005")
        self.metrics = None  # setup or loading: the server does not answer yet
        self.assertEqual(self.reason(self.guard()), "deadline")

    def test_status_reads_this_instance_with_the_instance_scoped_key(self) -> None:
        result = self.guard("--status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.calls[0][:2], ("GET", "/api/v0/instances/77/"))
        self.assertIn('"reads_this_instance": true', result.stdout)
        self.assertNotIn("secret-token", result.stdout + result.stderr)

    def test_status_fails_for_another_instance(self) -> None:
        result = subprocess.run([sys.executable, "-I", str(self.remote / "guard.py"), "78", "--status"], env=self.env,
                                text=True, capture_output=True, timeout=60)
        self.assertEqual(result.returncode, 1)
        self.assertIn('"reads_this_instance": false', result.stdout)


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
  run) while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done; shift
       "$@" >"$dir/$name.out" 2>&1; echo done >"$dir/$name.state" ;;
  status) [ -f "$dir/$name.state" ] || { echo "mux-job status: no job named $name" >&2; exit 1; }
          printf '{"jobs": [{"name": "%s", "state": "%s"}]}\n' "$name" "$(cat "$dir/$name.state")" ;;
  stop) [ -f "$dir/$name.state" ] || { echo "$name: no such job"; exit 1; }; echo stopped >"$dir/$name.state" ;;
esac
"""
FAKE_LAUNCHER = r"""#!/usr/bin/env bash
echo "fake vast-llm $*"
exit "${VAST_LLM_FAKE_RC:-0}"  # VAST_LLM_*: the runner passes the kit's prefix to a job, not FAKE_*
"""
# Loads the real extension with a Pi API that records notices and model switches; no Vast, mux or network beyond the fakes.
PI_VAST_DRIVER = r"""
import { pathToFileURL } from "node:url";
const [, , index, mode, command = ""] = process.argv;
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
  ui: {
    setWidget() {},
    notify: (message, level = "info") => notices.push({ message, level }),
    confirm: async () => true,
  },
  modelRegistry: { find: (provider, id) => (provider === "vast" && id ? { provider, id } : undefined) },
};
(await import(pathToFileURL(index).href)).default(pi);
if (mode === "reattach") await handlers.get("session_start")({}, ctx);
else await commands.get("gpu").handler(`vast ${command}`, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await new Promise(resolve => setTimeout(resolve, 300)); // a model switch follows its notice in the same tick
await handlers.get("session_shutdown")({}, ctx);
process.stdout.write(JSON.stringify({ notices, switches }) + "\n");
process.exit(0);
"""


@unittest.skipUnless(shutil.which("node"), "node runs the Pi extension offline")
class VastPiExtensionTests(unittest.TestCase):
    """/gpu vast with offline fakes: a reattached job reports without changing the model;
    only an explicit successful `up` switches to the instance it started."""

    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="vast-pi-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.home = self.root / "home with spaces"
        self.state = self.home / ".local/state/vast-llm"
        self.fakes = self.root / "fakes"
        for path in (self.home / ".local/bin", self.fakes, self.state):
            path.mkdir(parents=True)
        for path, body in ((self.home / ".local/bin/vast-llm", FAKE_LAUNCHER), (self.fakes / "mux", FAKE_MUX),
                           (self.fakes / "mux-job", FAKE_MUX_JOB)):
            path.write_text(body)
            path.chmod(0o755)
        self.profiles = self.root / "profiles.json"
        self.profiles.write_text(json.dumps({"profiles": {"p1": {"model": "m1", "served": "vast-p1"}}}))
        # The installed kit /gpu finds: its Python member (the provider interface) next to its receipt.
        code = self.home / ".local/share/vast-llm"
        (code / "lib").mkdir(parents=True)
        shutil.copy(REPO / "tools/gpu/lib/gpu.py", code / "lib/gpu.py")
        (code / ".loomatic-managed.json").write_text("{}")
        self.driver = self.root / "drive-vast.mjs"
        self.driver.write_text(PI_VAST_DRIVER)

    def job_record(self, command: str, log: str, served: str | None = None) -> None:
        record = {"run": "vast-llm-1-2", "job": "vast-llm", "backend": "rex", "command": command, "args": [command, "p1"]}
        if served:
            record["served"] = served
        (self.state / "job.json").write_text(json.dumps(record))
        (self.state / "job.log").write_text(log)

    def run_extension(self, mode: str, command: str = "", *, rc: str = "0") -> dict:
        env = {**os.environ, "HOME": str(self.home), "PATH": f"{self.fakes}:{os.environ['PATH']}",
               "VAST_LLM_PROFILES": str(self.profiles), "VAST_LLM_FAKE_RC": rc,
               "FAKE_MUX_DIR": str(self.root / "mux")}
        result = subprocess.run(["node", str(self.driver), str(PI_GPU_INDEX), mode, command], env=env,
                                text=True, capture_output=True, timeout=90)
        self.assertEqual(result.returncode, 0, result.stderr[-2000:])
        return json.loads(result.stdout)

    def test_reattached_success_reports_and_keeps_the_model(self) -> None:
        self.job_record("up", "fake up\n[vast-llm] exit 0\n", served="vast-p1")
        out = self.run_extension("reattach")
        self.assertEqual(out["switches"], [])
        self.assertEqual(out["notices"], [{"message": "vast up: ready", "level": "info"}])
        self.assertFalse((self.state / "job.json").exists())  # consumed once reported

    def test_reattached_failure_warns_and_keeps_the_model(self) -> None:
        self.job_record("up", "fake up\n[vast-llm] exit 1\n", served="vast-p1")
        out = self.run_extension("reattach")
        self.assertEqual(out["switches"], [])
        self.assertEqual([item["level"] for item in out["notices"]], ["warning"])

    def test_explicit_up_switches_to_the_started_model_on_success(self) -> None:
        out = self.run_extension("command", "up p1 123 2")
        self.assertEqual(out["switches"], ["vast-p1"])
        self.assertEqual(out["notices"], [{"message": "vast up: ready", "level": "info"}])

    def test_explicit_up_failure_keeps_the_model(self) -> None:
        out = self.run_extension("command", "up p1 123 2", rc="1")
        self.assertEqual(out["switches"], [])
        self.assertEqual([item["level"] for item in out["notices"]], ["warning"])

    def test_explicit_job_without_a_served_model_keeps_the_model(self) -> None:
        out = self.run_extension("command", "prepare")
        self.assertEqual(out["switches"], [])
        self.assertEqual(out["notices"], [{"message": "vast prepare: ready", "level": "info"}])


if __name__ == "__main__":
    unittest.main()

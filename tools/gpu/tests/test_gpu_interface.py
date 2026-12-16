#!/usr/bin/env python3
"""The GPU kits' generic layer, tested once for every provider (#227): the provider interface Pi's /gpu calls
(tools/gpu/lib/gpu.py) and its billing guards (confirmation, deadline), the shared flow's guards (tools/gpu/lib/flow.sh),
the one install spec (tools/gpu/install/kits.toml), and the layout rule that no provider reaches into another's
files. No provider, network, credential or real home: temporary homes and the checkout's own data only.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import tomllib
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[3]
GPU = REPO / "tools/gpu"
sys.dont_write_bytecode = True
import gpu  # noqa: E402
import gpu_install  # noqa: E402

PROFILES = {"colab": GPU / "providers/colab/profiles.json", "vast": GPU / "providers/vast/profiles.json",
            "azure": GPU / "providers/azure/profiles.json"}


class Home:
    """A temporary home with the given kits installed as /gpu sees them (their lib/gpu.py and profiles)."""

    def __init__(self, test: unittest.TestCase, *providers: str) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="gpu-interface-")
        test.addCleanup(temporary.cleanup)
        self.path = Path(temporary.name).resolve() / "home with spaces"
        self.path.mkdir()
        for name in providers:
            kit = gpu.PROVIDERS[name].kit
            code = self.path / ".local/share" / kit
            (code / "lib").mkdir(parents=True)
            shutil.copy(GPU / "lib/gpu.py", code / "lib/gpu.py")
            (code / gpu_install.RECEIPT_NAME).write_text("{}\n")  # the installer's ownership receipt
            if name == "colab":
                (self.path / ".config/colab-llm").mkdir(parents=True)
                shutil.copy(PROFILES["colab"], self.path / ".config/colab-llm/profiles.json")
            else:
                shutil.copy(PROFILES[name], code / "profiles.json")
            if name == "azure":
                shutil.copy(PROFILES["vast"], code / "vast-profiles.json")
        self.ctx = gpu.Context(self.path, self.path, {})

    def plan(self, provider: str, *words: str) -> dict:
        return gpu.plan(gpu.PROVIDERS[provider], self.ctx, words[0] if words else "status", list(words[1:]))

    def cli(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, "-I", str(GPU / "lib/gpu.py"), *args], capture_output=True, text=True,
                              env={"PATH": os.environ["PATH"], "HOME": str(self.path)}, cwd=self.path, timeout=30)


class BillingGuardTests(unittest.TestCase):
    """The guards every provider's paid steps go through, written once in the generic layer."""

    def setUp(self) -> None:
        self.home = Home(self, "colab", "vast", "azure")
        vast = json.loads(PROFILES["vast"].read_text())["profiles"]
        azure = json.loads(PROFILES["azure"].read_text())["profiles"]
        colab = json.loads(PROFILES["colab"].read_text())["profiles"]
        self.vast, self.azure, self.colab = next(iter(vast)), next(iter(azure)), next(iter(colab))
        # One valid invocation of every paid subcommand (provisioning, extension) of every provider.
        self.paid = {"vast": {"up": ("up", self.vast, "123", "2"), "extend": ("extend", "2")},
                     "azure": {"up": ("up", self.azure, "2"), "extend": ("extend", "2")},
                     "colab": {"start": ("start", "T4"), "up": ("up", self.colab), "load": ("load", self.colab)}}

    def test_every_paid_step_of_every_provider_asks_for_confirmation(self) -> None:
        self.assertEqual({name: set(subs) for name, subs in self.paid.items()},
                         {name: set(provider.paid) for name, provider in gpu.PROVIDERS.items()})
        for name, subs in self.paid.items():
            for sub, words in subs.items():
                with self.subTest(provider=name, sub=sub):
                    action = self.home.plan(name, *words)
                    self.assertTrue(action["confirm"]["title"] and action["confirm"]["body"], action)
                    self.assertIn(action["action"], ("job", "run"))

    def test_an_unconfirmed_paid_step_fails_closed(self) -> None:
        # A provider whose planner forgot the confirmation never yields a runnable action.
        careless = gpu.Provider("careless", "careless-llm", "x", ("up",), "usage", frozenset({"up"}), "x", 1,
                                lambda *_: gpu.job(["up"]), lambda *_: [], lambda *_: {})
        with self.assertRaises(AssertionError):
            gpu.plan(careless, self.home.ctx, "up", [])

    def test_the_deadline_is_required_and_capped_per_provider(self) -> None:
        self.assertEqual({name: provider.max_hours for name, provider in gpu.PROVIDERS.items()},
                         {"colab": None, "vast": 72, "azure": 23})
        for value, limit, ok in (("2", 72, True), ("72", 72, True), ("0.5", 23, True), ("72.5", 72, False),
                                 ("24", 23, False), ("0", 72, False), ("-1", 72, False), ("", 72, False), (None, 72, False),
                                 ("2h", 72, False), ("1e2", 72, False), ("100", None, True)):
            with self.subTest(value=value, limit=limit):
                self.assertEqual(gpu.hours(value, limit), ok)
        for name, words in (("vast", ("up", self.vast, "123")), ("vast", ("up", self.vast, "123", "73")),
                            ("vast", ("extend", "73")), ("azure", ("up", self.azure)), ("azure", ("up", self.azure, "24")),
                            ("azure", ("extend", "23.5"))):
            with self.subTest(words=words), self.assertRaises(gpu.Refused):
                self.home.plan(name, *words)

    def test_destroying_asks_and_stops_the_running_job_first(self) -> None:
        for name, verb in (("vast", "destroys"), ("azure", "deletes")):
            with self.subTest(provider=name):
                action = self.home.plan(name, "down")
                self.assertEqual((action["stop"], action["args"]), ("job", ["down", "--yes"]))
                self.assertIn(verb, action["confirm"]["body"])
        # Ending Colab's spending needs no confirmation; it clears the job's widget, the launcher cancels the job.
        action = self.home.plan("colab", "stop")
        self.assertEqual((action["confirm"], action["stop"], action["args"]), (None, "clear", ["stop"]))
        self.assertEqual(self.home.plan("colab", "down")["args"], ["stop"])

    def test_refused_arguments_never_reach_a_launcher(self) -> None:
        for name, words in (("vast", ("up", "nope", "1", "3")), ("vast", ("up", self.vast, "abc", "3")),
                            ("vast", ("offers", "nope")), ("vast", ("bench", "/nonexistent/prompt.txt")),
                            ("vast", ("status", "extra")), ("vast", ("unknown",)), ("azure", ("up", "nope", "2")),
                            ("azure", ("up", self.azure, "2", "--fast")), ("azure", ("quota", "nope")),
                            ("colab", ("up", "unknown")), ("colab", ("start", "H100")), ("colab", ("unknown",)),
                            ("colab", ("up", self.colab, "extra"))):
            with self.subTest(words=words), self.assertRaises(gpu.Refused):
                self.home.plan(name, *words)

    def test_the_shared_flow_never_confirms_without_a_terminal(self) -> None:
        script = (f'KIT=kit KIT_ENV=KIT; . {json.dumps(str(GPU / "lib/flow.sh"))}; '
                  'confirm "Type the ID:" 42; echo confirmed')
        result = subprocess.run(["bash", "-c", script], stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=30)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("[kit] confirmation needs a terminal; pass --yes to confirm explicitly", result.stderr)
        self.assertNotIn("confirmed", result.stdout)

    def test_the_shared_flow_checks_the_deadline_against_the_providers_cap(self) -> None:
        flow = json.dumps(str(GPU / "lib/flow.sh"))
        for value, limit, ok in (("2", "72", True), ("72", "72", True), ("23.5", "23", False), ("0", "72", False),
                                 ("", "72", False), ("1;2", "72", False), ("-3", "72", False)):
            with self.subTest(value=value, limit=limit):
                result = subprocess.run(["bash", "-c", f'KIT=kit KIT_ENV=KIT; . {flow}; hours_ok "$1" "$2"', "-", value, limit],
                                        capture_output=True, text=True, timeout=30)
                self.assertEqual(result.returncode == 0, ok, result.stderr)
        # The time left to the recorded deadline, as status and extend report it.
        with tempfile.TemporaryDirectory() as temporary:
            state = Path(temporary) / "instance"
            state.write_text(f"deadline={int(time.time()) + 3600}\n")
            result = subprocess.run(["bash", "-c", f'KIT=kit KIT_ENV=KIT STATE={json.dumps(str(state))}; . {flow}; hm "$(remaining)"'],
                                    capture_output=True, text=True, timeout=30)
            self.assertRegex(result.stdout.strip(), r"^(0h59m|1h00m)$")


class InterfaceTests(unittest.TestCase):
    """What Pi's /gpu reads from the interface: the installed providers, their job specs, plans and completions."""

    def test_a_one_kit_home_offers_exactly_its_provider(self) -> None:
        for name in gpu.PROVIDERS:
            with self.subTest(provider=name):
                home = Home(self, name)
                described = json.loads(home.cli("describe").stdout)["providers"]
                self.assertEqual([item["name"] for item in described], [name])
                self.assertEqual(home.cli("complete", "").stdout.split(), [name])
                others = [other for other in gpu.PROVIDERS if other != name]
                for other in others:
                    self.assertEqual(home.cli("complete", f"{other} ").stdout.strip(), "")
        self.assertEqual(json.loads(Home(self).cli("describe").stdout), {"providers": []})

    def test_a_kit_directory_without_its_receipt_is_not_offered(self) -> None:
        # The same ownership rule as Pi's index.ts member(): a lib/gpu.py the installer did not record is never run.
        home = Home(self, "colab", "vast")
        (home.path / ".local/share/vast-llm" / gpu_install.RECEIPT_NAME).unlink()
        described = json.loads(home.cli("describe").stdout)["providers"]
        self.assertEqual([item["name"] for item in described], ["colab"])
        self.assertEqual(home.cli("complete", "").stdout.split(), ["colab"])
        self.assertEqual(getattr(gpu, "RECEIPT", None), gpu_install.RECEIPT_NAME, "gpu.py names the installer's receipt")

    def test_job_specs_keep_each_kits_names(self) -> None:
        home = Home(self, "colab", "vast", "azure")
        jobs = {item["name"]: item["job"] for item in gpu.describe(home.ctx)["providers"]}
        state = home.path / ".local/state"
        self.assertEqual({name: (job["muxName"], job["prefix"], job["log"], job["job"], job["envPrefixes"])
                          for name, job in jobs.items()},
                         {"vast": ("vast-llm", "vast-llm", str(state / "vast-llm/job.log"), str(state / "vast-llm/job.json"),
                                   ["VAST_LLM_"]),
                          "azure": ("azure-llm", "azure-llm", str(state / "azure-llm/job.log"),
                                    str(state / "azure-llm/job.json"), ["AZURE_LLM_"]),
                          "colab": ("colab-llm", "colab-llm-llm", str(state / "colab-llm/job-llm.log"),
                                    str(state / "colab-llm/job-llm.json"), ["COLAB_LLM_"])})
        self.assertEqual(jobs["azure"]["envNames"], ["AZURE_CONFIG_DIR"])
        self.assertEqual(jobs["colab"]["envExtra"]["optIn"], {"flag": "COLAB_LLM_USE_HF_TOKEN", "names": ["HF_TOKEN"]})
        for name, job in jobs.items():
            self.assertRegex(f"{job['prefix']}-1-2", job["run"], name)
            self.assertEqual(job["cli"], str(home.path / ".local/bin" / gpu.PROVIDERS[name].kit))
        # A Colab session name that is no valid mux-job name gets a hashed one, as the cancel path expects.
        self.assertEqual(gpu.colab_mux_name("llm"), "colab-llm")
        self.assertRegex(gpu.colab_mux_name("My_Session"), r"^colab-[0-9a-f]{12}$")

    def test_plans_name_the_launcher_arguments_and_the_served_model(self) -> None:
        home = Home(self, "colab", "vast", "azure")
        vast = json.loads(PROFILES["vast"].read_text())["profiles"]["glm-abl-4xrtx6000d"]
        action = home.plan("vast", "up", "glm-abl-4xrtx6000d", "55075786", "3")
        self.assertEqual((action["action"], action["args"], action["served"]),
                         ("job", ["up", "glm-abl-4xrtx6000d", "55075786", "--hours", "3", "--yes"], vast.get("served", vast["model"])))
        self.assertEqual(home.plan("vast", "offers", "--fast")["args"], ["offers", "--by", "time"])
        action = home.plan("azure", "up", "qwen4-heretic-q8-1m-pro6000", "1", "--on-demand", "--size", "Standard_NC36ds_xl_RTXPRO6000BSE_v6")
        self.assertEqual(action["args"], ["up", "qwen4-heretic-q8-1m-pro6000", "--hours", "1", "--on-demand", "--size",
                                          "Standard_NC36ds_xl_RTXPRO6000BSE_v6", "--yes"])
        self.assertEqual(action["served"], "qwen4-35b-a3b-heretic-q8-1m")
        self.assertEqual(home.plan("azure", "down")["stopFailed"]["args"], ["down", "--yes"])
        self.assertEqual(home.plan("colab", "start")["args"], ["start"])
        self.assertTrue(home.plan("colab", "status")["hidden"])
        (home.path / "prompt.txt").write_text("x")
        self.assertEqual(home.plan("vast", "bench", "prompt.txt")["args"], ["bench", "--prefill", str(home.path / "prompt.txt")])
        refused = home.cli("plan", "vast", "up", "nope")
        self.assertEqual(refused.returncode, 2)
        self.assertIn("Usage: /gpu vast up <profile> <offer> <hours>", refused.stderr)
        self.assertEqual(json.loads(home.cli("plan", "azure", "--cwd", str(home.path), "log").stdout)["action"], "log")

    def test_completions(self) -> None:
        home = Home(self, "colab", "vast")
        self.assertEqual(home.cli("complete", "").stdout.split(), ["colab", "vast"])
        self.assertIn("vast up glm-abl-4xrtx6000d", home.cli("complete", "vast up glm").stdout.splitlines())
        self.assertEqual(home.cli("complete", "colab start ").stdout.splitlines(), ["colab start T4", "colab start A100", "colab start G4"])
        self.assertEqual(home.cli("complete", "azure up ").stdout.strip(), "")  # not installed here


class InstallSpecTests(unittest.TestCase):
    """The one install spec the installer reads (kits.toml) agrees with the interface and the checkout."""

    def test_every_kit_is_a_provider_and_every_source_exists(self) -> None:
        self.assertEqual({gpu_install.spec(kit)["provider"]: kit for kit in gpu_install.KITS},
                         {name: provider.kit for name, provider in gpu.PROVIDERS.items()})
        for kit in gpu_install.KITS:
            with self.subTest(kit=kit):
                files = gpu_install.files(kit)
                self.assertTrue({"lib/gpu.py", "lib/flow.sh", "lib/gpu_common.py", "catalog.json", kit} <= set(files))
                for source, _ in files.values():
                    self.assertTrue((REPO / source).is_file(), source)
                self.assertTrue(files[kit][1], "the launcher is executable")
                self.assertFalse(set(gpu_install.spec(kit).get("retired", [])) & set(files))
                for seed in gpu_install.spec(kit).get("seeds", []):
                    self.assertTrue((REPO / seed["source"]).is_file(), seed["source"])
        manifest = tomllib.loads((REPO / "installer/manifest.toml").read_text())
        self.assertEqual({name for name, component in manifest["components"].items() if component["kind"] == "sync_gpu_kit"},
                         set(gpu_install.KITS))

    def test_each_kit_installs_only_the_generic_layer_and_its_own_provider(self) -> None:
        own = {kit: f"tools/gpu/providers/{gpu_install.spec(kit)['provider']}/" for kit in gpu_install.KITS}
        shared = ("tools/gpu/lib/", "tools/gpu/remote/", "tools/gpu/catalog/")
        # The one data exception: an Azure profile names the serving profiles vast-llm's profiles.json holds.
        data = {("azure-llm", "vast-profiles.json"): "tools/gpu/providers/vast/profiles.json"}
        for kit in gpu_install.KITS:
            for name, (source, _) in gpu_install.files(kit).items():
                with self.subTest(kit=kit, name=name):
                    if (kit, name) in data:
                        self.assertEqual(source, data[kit, name])
                    else:
                        self.assertTrue(source.startswith((own[kit], *shared)), source)


class UpgradeTests(unittest.TestCase):
    """A kit's sync over a home a former version installed (before #227): the per-kit extensions and moved files go
    while unmodified, an edited one stays, and the filter loads the one extension."""

    def test_retired_files_go_only_while_unmodified_and_the_filter_moves_to_the_one_extension(self) -> None:
        import hashlib
        from unittest.mock import patch
        with tempfile.TemporaryDirectory() as temporary, patch.dict(os.environ, {"PI_CODING_AGENT_DIR": "", "VAST_API_KEY": ""}):
            home = Path(temporary).resolve()
            code, package = home / ".local/share/vast-llm", home / ".pi/agent/packages/pi-gpu"
            former = {code / "lib/vast_bench.py": b"old bench\n", code / "lib/colab_profiles.py": b"old helper\n",
                      package / "vast/index.ts": b"old extension\n", package / "colab/index.ts": b"edited by hand\n"}
            receipt = {"code/lib/vast_bench.py": b"old bench\n", "code/lib/colab_profiles.py": b"old helper\n",
                       "package/vast/index.ts": b"old extension\n", "package/colab/index.ts": b"as installed\n"}
            for path, content in former.items():
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(content)
            (code / ".loomatic-managed.json").write_text(json.dumps(
                {"files": {name: hashlib.sha256(content).hexdigest() for name, content in receipt.items()}}))
            settings = home / ".pi/agent/settings.json"
            settings.write_text(json.dumps({"packages": [{"source": "./packages/pi-gpu", "extensions": ["vast/index.ts"]}]}))
            writes = gpu_install.plan(REPO, home, "vast-llm")
            self.assertEqual({item.path for item in writes if item.content is None},
                             {code / "lib/vast_bench.py", code / "lib/colab_profiles.py", package / "vast/index.ts"})
            gpu_install.apply(writes, "vast-llm")
            for path in (code / "lib/vast_bench.py", code / "lib/colab_profiles.py", package / "vast/index.ts", package / "vast"):
                self.assertFalse(path.exists(), path)
            self.assertEqual((package / "colab/index.ts").read_bytes(), b"edited by hand\n")  # modified: kept
            self.assertTrue((code / "lib/bench.py").is_file())
            self.assertEqual(json.loads(settings.read_text())["packages"], [{"source": "./packages/pi-gpu", "extensions": ["index.ts"]}])
            self.assertEqual(gpu_install.plan(REPO, home, "vast-llm"), [])


class LayoutTests(unittest.TestCase):
    """No cross-provider reach-over: a provider's code names no other provider's files or modules, and the generic
    layer (lib, remote, eval) names no provider's."""

    PROVIDERS = ("colab", "vast", "azure")

    def files(self, root: Path) -> list[Path]:
        return [path for path in root.rglob("*") if path.is_file() and path.suffix in ("", ".py", ".sh")
                and "__pycache__" not in path.parts]

    def test_no_provider_reaches_into_another(self) -> None:
        for provider in self.PROVIDERS:
            others = [other for other in self.PROVIDERS if other != provider]
            pattern = re.compile("|".join(rf"providers/{o}\b|\.\./{o}\b|\b{o}_profiles\b|import {o}\b" for o in others))
            for path in self.files(GPU / "providers" / provider):
                with self.subTest(path=str(path.relative_to(REPO))):
                    text = path.read_text()
                    if provider == "azure":  # the one data exception: the serving profiles an Azure profile names
                        text = text.replace("providers/vast/profiles.json", "")
                    self.assertIsNone(pattern.search(text), f"{path} names another provider's files")

    def test_the_generic_layer_and_eval_import_no_provider(self) -> None:
        pattern = re.compile(r"providers/|\b(colab|vast|azure)_profiles\b|\bvast_bench\b")
        for path in [*self.files(GPU / "lib"), *self.files(GPU / "remote"), *self.files(GPU / "eval")]:
            with self.subTest(path=str(path.relative_to(REPO))):
                self.assertIsNone(pattern.search(path.read_text()), path)

    def test_bench_and_eval_are_provider_neutral(self) -> None:
        import run_eval
        self.assertEqual(run_eval._RUN_MARKER_ENV, "GPU_EVAL_RUN")
        self.assertTrue(run_eval.default_report_path("vast/x").name.startswith("gpu-eval-"))
        for path in (GPU / "eval/run_eval.py", GPU / "eval/tasks.py"):
            self.assertNotIn("vast-eval", path.read_text())
            self.assertNotIn("vast-llm", path.read_text())
        # The bench names the launcher that runs it.
        result = subprocess.run([sys.executable, "-I", str(GPU / "lib/bench.py"), "--kit", "azure-llm", "--url",
                                 "http://127.0.0.1:9/v1", "--model", "m", "--out", "/nonexistent"],
                                capture_output=True, text=True, timeout=60)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("[azure-llm] bench: the server does not answer", result.stderr)
        self.assertIn("azure-llm status, azure-llm tunnel", result.stderr)

    def test_the_bench_kit_is_per_call(self) -> None:
        # In process, a call without --kit names the default launcher, whatever an earlier call named.
        import contextlib
        import importlib.util
        import io
        loaded = importlib.util.spec_from_file_location("gpu_bench_per_call", GPU / "lib/bench.py")
        bench = importlib.util.module_from_spec(loaded)
        loaded.loader.exec_module(bench)

        def refusal(*kit: str) -> str:
            with self.assertRaises(SystemExit) as raised:
                bench.main([*kit, "--url", "http://127.0.0.1:9/v1", "--model", "m", "--out", "/nonexistent"])
            return str(raised.exception.code)
        self.assertIn("[azure-llm] bench: the server does not answer", refusal("--kit", "azure-llm"))
        self.assertIn("[vast-llm] bench: the server does not answer", refusal())
        # --kit=K names the launcher in the usage as --kit K does.
        for kit in (["--kit=azure-llm"], ["--kit", "azure-llm"]):
            with self.subTest(kit=kit), contextlib.redirect_stdout(io.StringIO()) as out, self.assertRaises(SystemExit):
                bench.main([*kit, "--help"])
            self.assertIn("usage: azure-llm bench", out.getvalue())


if __name__ == "__main__":
    unittest.main()

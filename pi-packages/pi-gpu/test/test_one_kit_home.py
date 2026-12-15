#!/usr/bin/env python3
"""The GPU kits' Pi package (pi-packages/pi-gpu) and its shared mux-job runner reach a home that enables one kit.

Each opt-in component (azure-llm, vast-llm, colab-llm) installs into a temporary home on its own; the extension the
pi-gpu entry's filter selects (exactly the kit's own) is then loaded with node from that home. It reattaches a recorded, finished job through the shared runner, and
starts a job through a fake `mux-job` that really runs the job's command (so the job's environment is the one the
runner builds: an allowlist, never an unrelated exported secret). With no mux backend the kit refuses. Split from
test_pi_gpu_common.py (#174; its job-shell half is test_gpu_job_shell.py). No network, Azure, Vast, Colab, Rex,
Herdr or real launcher call: mux, mux-job and the launchers are fakes.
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
from pi_config import PACKAGE_FILES, source_of  # noqa: E402

REPO = Path(__file__).resolve().parents[3]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
COMMON = REPO / "pi-packages/pi-gpu"
# component, its pi-gpu extension's directory, command, state directory, recorded job (file stem, run, mux-job name),
# exit marker, finished-job notice, launcher, a start command that needs no profile, the kit's own allowed variable
KITS = (
    ("azure-llm", "azure", "azure", "azure-llm", ("job", "azure-llm-1-2", "azure-llm"), "azure-llm",
     "azure prepare: ready", "azure-llm", "prepare", "AZURE_LLM_POLL"),
    ("vast-llm", "vast", "vast", "vast-llm", ("job", "vast-llm-1-2", "vast-llm"), "vast-llm", "vast prepare: ready",
     "vast-llm", "prepare", "VAST_LLM_POLL"),
    ("colab-llm", "colab", "colab", "colab-llm", ("job-llm", "colab-llm-llm-1-2", "colab-llm"), "colab-llm",
     "colab prepare: done", "colab-llm", "start T4", "COLAB_LLM_WAIT_MIN"),
)
SECRET = "unrelated-secret-value-4711"
# mux backend --json: FAKE_MUX_BACKEND (default rex; "none" for no choice).
FAKE_MUX = r"""#!/usr/bin/env bash
[ "$*" = "backend --json" ] || { echo "unexpected mux $*" >&2; exit 2; }
b=${FAKE_MUX_BACKEND:-rex}
if [ "$b" = none ]; then echo '{"backend": null}'; else printf '{"backend": "%s"}\n' "$b"; fi
"""
# A mux-job whose `run` runs the job in the foreground (its argv, NUL-separated, in <dir>/<name>.argv); `status`
# answers from the recorded state; `stop` marks it stopped. Every call is logged as "<MUX_BACKEND> <action> <name>".
FAKE_MUX_JOB = r"""#!/usr/bin/env bash
dir=${FAKE_MUX_DIR:?}; mkdir -p "$dir"
echo "${MUX_BACKEND:-} $1 $2" >>"$dir/calls"
action=$1 name=$2; shift 2
case "$action" in
  run)
    while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done; shift
    printf '%s\0' "$@" >"$dir/$name.argv"
    if [ -n "${FAKE_MUX_RUN_RC:-}" ]; then echo "${FAKE_MUX_RUN_ERR:-mux-job run: refused}" >&2; exit "$FAKE_MUX_RUN_RC"; fi
    "$@" >"$dir/$name.out" 2>&1; echo $? >"$dir/$name.rc"; echo done >"$dir/$name.state" ;;
  status)
    [ -f "$dir/$name.state" ] || { echo "mux-job status: no job named $name (mux-job status lists them)" >&2; exit 1; }
    printf '{"jobs": [{"name": "%s", "state": "%s"}]}\n' "$name" "$(cat "$dir/$name.state")" ;;
  stop)
    [ -f "$dir/$name.state" ] || { echo "$name: no such job"; exit 1; }
    echo stopped >"$dir/$name.state"; echo "$name: stopped (exit 143)" ;;
  *) echo "unexpected mux-job $action" >&2; exit 2 ;;
esac
"""
# The launcher a started job runs: its whole environment, one NAME=value per line, in $HOME/job-env.txt.
FAKE_LAUNCHER = r"""#!/usr/bin/env bash
env >"$HOME/job-env.txt"
echo "fake launcher $*"
"""
# Loads an installed kit with a recording Pi API; `reattach` follows the recorded job, `start <command>` runs one.
DRIVER = r"""
import { pathToFileURL } from "node:url";
const [, , index, command, mode, ...words] = process.argv;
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
  ui: { setWidget() {}, notify: (message, level = "info") => notices.push({ message, level }), confirm: async () => mode === "start" },
  modelRegistry: { find: (provider, id) => ({ provider, id }) },
};
const kit = await import(pathToFileURL(index).href);
kit.default(pi);
const completions = kit.completions("").map(item => item.value);
if (mode === "start") await commands.get(command).handler(words.join(" "), ctx);
else await hooks.get("session_start")({}, ctx);
const deadline = Date.now() + 20000;
while (notices.length === 0 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 50));
await hooks.get("session_shutdown")({}, ctx);
if (mode !== "start") await commands.get(command).handler("log", ctx);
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
        for name, body in (("mux", FAKE_MUX), ("mux-job", FAKE_MUX_JOB)):
            (self.fakes / name).write_text(body)
            (self.fakes / name).chmod(0o755)
        self.driver = self.root / "drive.mjs"
        self.driver.write_text(DRIVER)

    def install(self, home: Path, component: str) -> None:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        # The file-only components never run a dependency, network or credential command.
        with contextlib.redirect_stdout(io.StringIO()), \
                patch.object(BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read")), \
                patch("subprocess.run", side_effect=AssertionError("external bootstrap command")), \
                patch.dict(os.environ, {"HOME": str(home), "PI_CODING_AGENT_DIR": "", "VAST_API_KEY": "",
                                        "COLAB_LLM_SESSION": "llm", "COLAB_BIN": ""}):
            # A developer's exported keys or agent dir must never reach these installs.
            app.apply_install(components=[component], dependencies=[], skip_dependency_install=True, deps_only=False)

    def drive(self, home: Path, package: str, command: str, *words: str, **env: str) -> dict:
        # The developer's environment, with fakes first and nothing of a real mux backend or Pi agent dir.
        base = {key: value for key, value in os.environ.items()
                if key not in {"MUX_BACKEND", "REX_BLOCK", "HERDR_ENV", "HERDR_PANE_ID", "PI_CODING_AGENT_DIR"}}
        full = {**base, "HOME": str(home), "PATH": f"{self.fakes}:{os.environ['PATH']}", "COLAB_LLM_SESSION": "llm",
                "FAKE_MUX_DIR": str(self.root / "mux" / package), **env}
        result = subprocess.run(["node", str(self.driver), str(home / ".pi/agent/packages/pi-gpu" / package / "index.ts"), command,
                                 *words], env=full, text=True, capture_output=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr[-2000:])
        return json.loads(result.stdout)

    def test_each_kit_alone_installs_the_shared_runner_and_loads(self) -> None:
        for component, package, command, state, (stem, run, name), marker, notice, *_ in KITS:
            with self.subTest(component=component):
                home = self.root / component / "home with spaces"
                home.mkdir(parents=True)
                self.install(home, component)
                agent = home / ".pi/agent"
                # The whole pi-gpu package, its runner included, and nothing else.
                self.assertEqual(sorted(path.name for path in (agent / "packages").iterdir()), ["pi-gpu"])
                for file in PACKAGE_FILES["pi-gpu"]:
                    self.assertEqual((agent / "packages/pi-gpu" / file).read_bytes(), (COMMON / file).read_bytes(), file)
                manifest = json.loads((agent / "packages/pi-gpu/package.json").read_text())
                self.assertNotIn("./gpu-job.ts", manifest["pi"]["extensions"], "the runner is not an extension")
                # Exactly the kit's own extension loads: the entry's filter (Pi's exact package-relative paths; the
                # Pi SDK probes check_vast_llm.mjs and check_colab_llm.mjs load it with Pi's loader) selects only it.
                entries = [item for item in json.loads((agent / "settings.json").read_text())["packages"]
                           if source_of(item) == "./packages/pi-gpu"]
                self.assertEqual(entries, [{"source": "./packages/pi-gpu", "extensions": [f"{package}/index.ts"]}])
                self.assertEqual([path.removeprefix("./") for path in manifest["pi"]["extensions"]
                                  if path.removeprefix("./") in entries[0]["extensions"]], [f"{package}/index.ts"])

                jobs = home / ".local/state" / state
                jobs.mkdir(parents=True)
                (jobs / f"{stem}.json").write_text(json.dumps({"run": run, "job": name, "backend": "herdr",
                                                               "command": "prepare", "args": ["prepare"]}))
                (jobs / f"{stem}.log").write_text(f"preparing\n[{marker}] exit 0\n")
                out = self.drive(home, package, command, "reattach")
                self.assertIn(command, out["commands"])
                self.assertFalse({"azure", "vast", "colab"} - {command} & set(out["commands"]), out["commands"])
                self.assertEqual(out["hooks"][:2], ["session_start", "session_shutdown"])
                self.assertIn("status", out["completions"])
                # The reattached job ends through the shared runner: notice, record removed, no model switch.
                self.assertEqual(out["notices"][0], {"message": notice, "level": "info"})
                self.assertEqual(out["switches"], [])
                self.assertFalse((jobs / f"{stem}.json").exists())
                self.assertEqual(out["notices"][1]["message"], f"preparing\n[{marker}] exit 0")

    def test_a_started_job_sees_only_its_allowlist(self) -> None:
        for component, package, command, state, (stem, _run, name), marker, _notice, cli, start, own in KITS:
            with self.subTest(component=component):
                home = self.root / f"{component}-start" / "home"
                home.mkdir(parents=True)
                self.install(home, component)
                dump = home / "job-env.txt"
                launcher = home / ".local/bin" / cli
                launcher.unlink()
                launcher.write_text(FAKE_LAUNCHER)
                launcher.chmod(0o755)
                exported = {"UNRELATED_SECRET": SECRET, "ANTHROPIC_API_KEY": SECRET, "VAST_API_KEY": SECRET,
                            "HF_TOKEN": SECRET, "SSH_AUTH_SOCK": "/tmp/agent.sock", own: "7", "LC_TIME": "C",
                            "FAKE_ENV_DUMP": "never passed"}
                out = self.drive(home, package, command, "start", *start.split(), **exported)
                self.assertEqual([item["level"] for item in out["notices"]], ["info"], out["notices"])
                seen = dict(line.split("=", 1) for line in dump.read_text().splitlines() if "=" in line)
                for key in ("UNRELATED_SECRET", "ANTHROPIC_API_KEY", "VAST_API_KEY", "HF_TOKEN", "SSH_AUTH_SOCK",
                            "FAKE_ENV_DUMP", "FAKE_MUX_DIR"):
                    self.assertFalse(key in seen, f"{key} reached the job")
                self.assertNotIn(SECRET, dump.read_text())
                self.assertEqual((seen["HOME"], seen[own], seen["LC_TIME"]), (str(home), "7", "C"))
                self.assertTrue(seen["PATH"].startswith(f"{home}/.local/bin:"))
                if component == "colab-llm":
                    self.assertRegex(seen["COLAB_LLM_CANCEL_FILE"], r"/cancel-colab-llm-llm-\d+-\d+$")
                # The snapshot is gone; only its path is in mux-job's command, never a value of it.
                state_dir = home / ".local/state" / state
                self.assertEqual(list((state_dir / "env").iterdir()), [])
                self.assertEqual((state_dir / "env").stat().st_mode & 0o777, 0o700)
                mux = self.root / "mux" / package
                argv = (mux / f"{name}.argv").read_text().split("\0")
                self.assertEqual(argv[:2], ["env", "-i"])
                self.assertNotIn(SECRET, (mux / f"{name}.argv").read_text())
                self.assertEqual((mux / "calls").read_text().splitlines()[0], f"rex run {name}")
                log = (state_dir / f"{stem}.log").read_text()
                self.assertIn(f"[{marker}] exit 0", log)
                self.assertNotIn(SECRET, log)
                self.assertFalse((state_dir / f"{stem}.json").exists())

    def test_colab_passes_the_hf_token_only_on_its_opt_in(self) -> None:
        home = self.root / "colab-hf" / "home"
        home.mkdir(parents=True)
        self.install(home, "colab-llm")
        dump = home / "job-env.txt"
        launcher = home / ".local/bin/colab-llm"
        launcher.unlink()
        launcher.write_text(FAKE_LAUNCHER)
        launcher.chmod(0o755)
        self.drive(home, "colab", "colab", "start", "start", "T4", HF_TOKEN=SECRET, COLAB_LLM_USE_HF_TOKEN="1")
        self.assertIn(f"HF_TOKEN={SECRET}", dump.read_text().splitlines())

    def test_no_backend_refuses_and_starts_nothing(self) -> None:
        for component, package, command, state, (stem, *_), _marker, _notice, _cli, start, _own in KITS:
            with self.subTest(component=component):
                home = self.root / f"{component}-none" / "home"
                home.mkdir(parents=True)
                self.install(home, component)
                out = self.drive(home, package, command, "start", *start.split(), FAKE_MUX_BACKEND="none")
                self.assertEqual(len(out["notices"]), 1)
                self.assertEqual(out["notices"][0]["level"], "error")
                self.assertIn("mux backend set rex|herdr", out["notices"][0]["message"])
                self.assertFalse((self.root / "mux" / package / "calls").exists(), "mux-job was called")
                self.assertFalse((home / ".local/state" / state / f"{stem}.json").exists())
                # mux-job's own refusal (exit 2 with the hint) reads the same, and the snapshot goes.
                out = self.drive(home, package, command, "start", *start.split(), FAKE_MUX_RUN_RC="2",
                                 FAKE_MUX_RUN_ERR="mux-job: no backend chosen; run `mux backend set rex|herdr`")
                self.assertIn("mux backend set rex|herdr", out["notices"][0]["message"])
                self.assertEqual(list((home / ".local/state" / state / "env").iterdir()), [])
                self.assertFalse((home / ".local/state" / state / f"{stem}.json").exists())


if __name__ == "__main__":
    unittest.main()

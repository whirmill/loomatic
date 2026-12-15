#!/usr/bin/env python3
"""The GPU kits' shared mux-job runner (pi/.pi/agent/packages/pi-gpu-common) reaches a home that enables one kit.

Each opt-in component (azure-llm, vast-llm, colab-llm) installs into a temporary home on its own; the installed
kit is then loaded with node from that home. It reattaches a recorded, finished job through the shared runner, and
starts a job through a fake `mux-job` that really runs the job's command (so the job's environment is the one the
runner builds: an allowlist, never an unrelated exported secret). With no mux backend the kit refuses. The job's
shell itself runs under each bash here with a fake launcher: the window shows its output live, the kit log keeps it
with the exit marker, and the job ends with the launcher even when it leaves a child holding its output. No network,
Azure, Vast, Colab, Rex, Herdr or real launcher call: mux, mux-job and the launchers are fakes.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True  # importing the kits' source modules must not dirty the checkout
from bootstrap import BootstrapApp  # noqa: E402
from gate_python import system_path  # noqa: E402

REPO = Path(__file__).resolve().parents[1]
MANIFEST = tomllib.loads((REPO / "config/bootstrap.toml").read_text())
COMMON = REPO / "pi/.pi/agent/packages/pi-gpu-common"
MUX_LIB = REPO / "tools/mux/lib"
# component, Pi package, command, state directory, recorded job (file stem, run, mux-job name), exit marker,
# finished-job notice, launcher, a start command that needs no profile, the kit's own allowed variable
KITS = (
    ("azure-llm", "pi-azure", "azure", "azure-llm", ("job", "azure-llm-1-2", "azure-llm"), "azure-llm",
     "azure prepare: ready", "azure-llm", "prepare", "AZURE_LLM_POLL"),
    ("vast-llm", "pi-vast", "vast", "vast-llm", ("job", "vast-llm-1-2", "vast-llm"), "vast-llm", "vast prepare: ready",
     "vast-llm", "prepare", "VAST_LLM_POLL"),
    ("colab-llm", "pi-colab", "colab", "colab-llm", ("job-llm", "colab-llm-llm-1-2", "colab-llm"), "colab-llm",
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
        result = subprocess.run(["node", str(self.driver), str(home / ".pi/agent/packages" / package / "index.ts"), command,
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
                self.assertEqual(sorted(path.name for path in (agent / "packages").iterdir()), sorted(["pi-gpu-common", package]))
                for source in COMMON.iterdir():
                    self.assertEqual((agent / "packages/pi-gpu-common" / source.name).read_bytes(), source.read_bytes())
                self.assertFalse((agent / "packages/pi-gpu-common/package.json").exists(), "the runner is not a Pi package")
                self.assertIn(f"./packages/{package}", json.loads((agent / "settings.json").read_text())["packages"])

                jobs = home / ".local/state" / state
                jobs.mkdir(parents=True)
                (jobs / f"{stem}.json").write_text(json.dumps({"run": run, "job": name, "backend": "herdr",
                                                               "command": "prepare", "args": ["prepare"]}))
                (jobs / f"{stem}.log").write_text(f"preparing\n[{marker}] exit 0\n")
                out = self.drive(home, package, command, "reattach")
                self.assertIn(command, out["commands"])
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
        self.drive(home, "pi-colab", "colab", "start", "start", "T4", HF_TOKEN=SECRET, COLAB_LLM_USE_HF_TOKEN="1")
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


# The job's shell, as Pi passes it to `bash -c`.
PRINT_SCRIPT = r"""
import { pathToFileURL } from "node:url";
const { SCRIPT } = await import(pathToFileURL(process.argv[2]).href);
process.stdout.write(SCRIPT);
"""
# A launcher that prints, waits (10 s at most) until the window has shown that line, prints to stdout and stderr,
# then exits 3 leaving a child that holds its stdout and stderr for a minute (as the SSH proxy holds the log).
LIVE_LAUNCHER = r"""#!/bin/sh
echo "first line $*"
i=0; while [ ! -e "$GO" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
[ -e "$GO" ] || { echo "the window never showed the first line"; exit 9; }
echo "second line"; echo "error line" >&2
sleep 60 & echo $! >"$HOLDER"
exit 3
"""

# mux-job's own runner (Rex and Herdr share it) with a stub record store: it runs the job on a pseudo-terminal,
# copies its output to this process's stdout (the window) and to <log> as plain text, and exits with the job's code.
MUX_RUNNER = """import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from mux_job import core
class Store:
    def update(self, *args, **changes):
        return None
class Backend:
    store = Store()
log = core.Log(Path(sys.argv[2]), 1e6)
code = core.Runner(Backend(), "colab-llm", "token", sys.argv[3:]).execute(log)
log.close()
sys.exit(code)
"""


@unittest.skipUnless(shutil.which("node"), "node reads the job's shell from the shared runner")
class JobShellTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="pi-gpu-job-shell-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        printer = self.root / "print.mjs"
        printer.write_text(PRINT_SCRIPT)
        self.script = subprocess.run(["node", str(printer), str(COMMON / "gpu-job.ts")], text=True, capture_output=True,
                                     check=True, timeout=60).stdout
        self.launcher = self.root / "fake-launcher"
        self.launcher.write_text(LIVE_LAUNCHER)
        self.launcher.chmod(0o755)
        # Every bash a job may get: the one on PATH and macOS's /bin/bash 3.2.
        self.bashes = sorted({path for path in (shutil.which("bash"), "/bin/bash") if path and os.access(path, os.X_OK)})

    def run_job(self, bash: str, case: Path, snapshot: Path, log: Path, mux_log: Path | None = None):
        """Runs the job's shell with its output on a pipe (the window), or through mux-job's runner (its PTY) when
        `mux_log` is given; the test creates $GO once the window shows the launcher's first line. Returns (rc,
        window, seconds until the pipe closed)."""
        go = case / "go"
        command = [bash, "-c", self.script, "colab-job", str(snapshot), str(log), "colab-llm", str(self.launcher),
                   "start", "T4"]
        if mux_log:
            command = [sys.executable, "-B", "-c", MUX_RUNNER, str(MUX_LIB), str(mux_log), *command]
        process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                   stderr=subprocess.STDOUT, env={"PATH": system_path()}, cwd=case, start_new_session=True)
        window: list[bytes] = []

        def read() -> None:
            assert process.stdout is not None
            for line in iter(process.stdout.readline, b""):
                window.append(line)
                if line.startswith(b"first line"):
                    go.touch()
        started = time.monotonic()
        reader = threading.Thread(target=read, daemon=True)
        reader.start()
        try:
            reader.join(20)
            closed = time.monotonic() - started
            rc = process.wait(5)
        except subprocess.TimeoutExpired:
            self.fail("the job did not end with its launcher")
        finally:
            # The job's process group (the shell, its follower) and the launcher's leftover child.
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(process.pid, signal.SIGKILL)
            with contextlib.suppress(FileNotFoundError, ValueError, ProcessLookupError):
                os.kill(int((case / "holder.pid").read_text()), signal.SIGKILL)
            process.wait(5)
        self.assertFalse(reader.is_alive(), "the window's pipe stayed open")
        return rc, b"".join(window).decode(), closed

    def test_the_window_follows_the_launcher_live_and_the_job_ends_with_it(self) -> None:
        self.assertTrue(self.bashes)
        for bash in self.bashes:
            for via in ("pipe", "mux-job runner"):
                with self.subTest(bash=bash, via=via):
                    case = self.root / f"{via}{bash}".replace("/", "_").replace(" ", "-")
                    case.mkdir()
                    holder = case / "holder.pid"
                    snapshot = case / "env-snapshot"
                    snapshot.write_text(f"export GO={case / 'go'}\nexport HOLDER={holder}\n"
                                        f"export SNAPSHOT_SECRET='{SECRET}'\n")
                    log, mux_log = case / "job.log", case / "mux-job.log"
                    log.write_text("a previous run\n")
                    rc, window, closed = self.run_job(bash, case, snapshot, log, mux_log if via != "pipe" else None)
                    # The launcher saw its first line in the window before going on (live, not at the end) and its
                    # exit code is the job's; the window closed although its child still held the launcher's output.
                    self.assertEqual(rc, 3, window)
                    self.assertTrue(holder.exists(), window)
                    self.assertLess(closed, 15, "the launcher's child kept the job alive")
                    shown = [window] + ([mux_log.read_text()] if via != "pipe" else [])
                    for lines in (text.splitlines() for text in shown):  # the window, mux-job's plain log
                        self.assertEqual(lines[0], f"[colab-llm] fake-launcher start: output below and in {log} "
                                                   "(Pi: /colab log)")
                        self.assertEqual(sorted(lines[1:4]), ["error line", "first line start T4", "second line"])
                        self.assertEqual(lines[4:], ["[colab-llm] exit 3"])
                    # The kit log has the whole output and one exit marker, last; nothing of the snapshot is anywhere.
                    text = log.read_text()
                    self.assertEqual(sorted(text.splitlines()[:-1]), ["error line", "first line start T4", "second line"])
                    self.assertTrue(text.endswith("\n[colab-llm] exit 3\n"), text)
                    self.assertEqual(text.count("exit 3"), 1)
                    self.assertNotIn(SECRET, "".join(shown) + text)
                    self.assertFalse(snapshot.exists())

    def test_a_missing_snapshot_runs_nothing(self) -> None:
        for bash in self.bashes:
            with self.subTest(bash=bash):
                case = self.root / f"missing{bash.replace('/', '_')}"
                case.mkdir()
                log = case / "job.log"
                log.write_text("")
                rc, window, _ = self.run_job(bash, case, case / "absent", log)
                self.assertEqual((rc, window), (125, "[colab-llm] its environment snapshot is missing; not running\n"))
                self.assertEqual(log.read_text(), "")
                self.assertFalse((case / "go").exists())

    def test_a_late_writer_left_by_the_launcher_does_not_overwrite_the_exit_marker(self) -> None:
        """fable-b #3: a background child (such as the SSH master) that writes to its inherited launcher stdio after
        the launcher exits must append rather than overwrite the `[marker] exit <rc>` line in the job log."""
        late_launcher = self.root / "late-writer-launcher"
        late_launcher.write_text(
            "#!/bin/sh\n"
            'echo "ready: server up"\n'
            "(\n"
            '  i=0; while [ ! -e "$WRITE_LATE" ] && [ "$i" -lt 100 ]; do sleep 0.05; i=$((i + 1)); done\n'
            '  echo "channel 3: open failed: connect failed" >&2\n'
            '  : >"$LATE_DONE"\n'
            ") &\n"
            'echo $! >"$HOLDER"\n'
            "exit 0\n"
        )
        late_launcher.chmod(0o755)
        self.assertTrue(self.bashes)
        for bash in self.bashes:
            with self.subTest(bash=bash):
                case = self.root / f"late-writer{bash.replace('/', '_')}"
                case.mkdir()
                holder = case / "holder.pid"
                write_late = case / "write-late"
                late_done = case / "late-done"
                snapshot = case / "env-snapshot"
                snapshot.write_text(
                    f"export HOLDER={holder}\n"
                    f"export WRITE_LATE={write_late}\n"
                    f"export LATE_DONE={late_done}\n"
                )
                log = case / "job.log"
                log.write_text("")
                try:
                    result = subprocess.run(
                        [bash, "-c", self.script, "azure-job", str(snapshot), str(log), "azure-llm",
                         str(late_launcher), "up"],
                        stdin=subprocess.DEVNULL, capture_output=True, text=True,
                        env={"PATH": system_path()}, cwd=case, timeout=20,
                    )
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertRegex(log.read_text(), r"(?m)^\[azure-llm\] exit 0$")
                    write_late.touch()
                    deadline = time.monotonic() + 5
                    while not late_done.exists() and time.monotonic() < deadline:
                        time.sleep(0.02)
                    self.assertTrue(late_done.exists(), "late background writer did not finish")
                finally:
                    with contextlib.suppress(FileNotFoundError, ValueError, ProcessLookupError):
                        os.kill(int(holder.read_text()), signal.SIGKILL)
                text = log.read_text()
                self.assertIn("ready: server up", text)
                self.assertIn("channel 3: open failed: connect failed", text)
                self.assertNotIn("\x00", text)
                self.assertRegex(text, r"(?m)^\[azure-llm\] exit 0$",
                                 f"late writer overwrote the exit marker in job log:\n{text!r}")


if __name__ == "__main__":
    unittest.main()

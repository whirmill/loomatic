#!/usr/bin/env python3
"""Black-box tests for PR 3 of #74: `$XDG_STATE_HOME/lane/` state directory, wake paths and repository guard.

Covers:
- State dir writer: records, mirrors, ledger, `.session` (lane_session hook), checkpoints, lane dirs and
  archived lane jobs all land under `$XDG_STATE_HOME/lane/`, and nothing lands under `herdr-lane/`.
- State dir readers (parametrized over every reader in the design): each sees a record only at `lane/` and
  does NOT see a record only at `herdr-lane/` (kills any read-both):
  1. lane authority guard grant lookup (`lane_auth.lanes` / `lane_authority.py`)
  2. git-ff-default busy-checkout detection (`git/bin/git-ff-default`)
  3. forge-task lane check (`skills/forge-pr-workflow/scripts/forge/lanes.py`)
  4. laneguard live/armed detection (`herdr/plugins/laneguard/laneguard.py`)
  5. mux-job `lane_live` (`mux/lib/mux_job/core.py`)
  6. mux_notify caller pane (`mux/lib/mux_notify.py`)
  7. layout presets (`mux/lib/mux_layout_presets.py`)
  8. Rex lane runner (`mux/lib/mux_rex/lane_runner.py`)
  9. safe-run protected `.suspend` (`pi/bin/safe-run`)
- Wake paths:
  - Pi `lane_wait` runs `~/.local/bin/lane` (fallback `lane`, never `herdr-lane`) and wakes with
    customType `"lane"`.
  - Process scan (`mux_lane.processes.waits_on`) and laneguard count `lane wait`, `lane watch`, and
    `lane remote lanes --lane <lane>` as armed.
  - Laneguard notice hints say `lane watch <lanes>` / `lane wait <lane>`, never `herdr-lane`.
- Repository guard: tracked files (`git ls-files`) contain no `herdr-lane|herdr_lane|HERDR_LANE_|state/herdr-lane`,
  `herdr-heavy|HERDR_HEAVY_|/tmp/herdr-heavy`, or `HERDR_SERVICE_|HERDR_JOB_|HERDR_CALL_S` outside the explicit
  allowlist (retired Pi package `herdr-lane-wait`, Class A `HERDR_SERVICE_BIN`, `config/retired-paths.json`,
  `pi/retired-settings.toml`, and the #74 cutover test files).
"""
from __future__ import annotations

import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import pytest

from fake_mux_fixtures import FAKE_CODEX, FAKE_HERDR_SERVER, write_fakes
from gate_python import system_path

REPO = Path(__file__).resolve().parents[1]
LANE = REPO / "mux/bin/lane"
LANE_SESSION = REPO / "mux/lib/lane_session.py"
LANE_AUTHORITY = REPO / "mux/lib/lane_authority.py"
GIT_FF_DEFAULT = REPO / "git/bin/git-ff-default"
FORGE_LANES = REPO / "skills/forge-pr-workflow/scripts/forge/lanes.py"
LANEGUARD = REPO / "herdr/plugins/laneguard/laneguard.py"
SAFE_RUN = REPO / "pi/bin/safe-run"
PI_LOOMATIC_CORE = REPO / "pi/.pi/agent/packages/loomatic-core/index.ts"

# Retired Pi package name from #130 (design §1.6: frozen historical name) is excluded via (?!-wait),
# the Herdr laneguard plugin test name (`test_herdr_laneguard.py`, Class A kept) via (?!guard),
# and `HERDR_SERVICE_BIN` (design §1.4: Class A, laneguard's override for locating `herdr-service`) via (?!BIN\b).
LEGACY_LANE_RE = re.compile(
    r"herdr-lane(?!-wait)|herdr_lane(?!guard)|HERDR_LANE_|state/herdr-lane"
    r"|herdr-heavy|HERDR_HEAVY_|/tmp/herdr-heavy"
    r"|HERDR_SERVICE_(?!BIN\b)|HERDR_JOB_|HERDR_CALL_S"
)
REPO_GUARD_ALLOWLIST = frozenset({
    "config/retired-paths.json",
    "pi/retired-settings.toml",
    "scripts/test_lane_only_engine.py",
    "scripts/test_lane_state_dir_and_wakes.py",
    "scripts/test_lane_heavy_only.py",
    "scripts/test_mux_neutral_env.py",
})

FAKE_LANEGUARD_HERDR = """#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "pane get") echo "{\\"result\\":{\\"pane\\":{\\"pane_id\\":\\"$3\\",\\"label\\":\\"\\"}}}" ;;
  "agent get") [ -f "$FAKE_AGENTS/$3" ] || exit 1
    echo "{\\"result\\":{\\"agent\\":{\\"agent_status\\":\\"$(cat "$FAKE_AGENTS/$3")\\"}}}" ;;
esac
"""

FAKE_FF_HERDR = """#!/bin/sh
[ "$*" = "pane list" ] || exit 2
echo '{"result": {"panes": [{"pane_id": "w1:p9", "label": "demo"}]}}'
"""


def clean_env(home: Path, *bin_dirs: Path, **extra: str) -> dict[str, str]:
    return {
        "HOME": str(home),
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_STATE_HOME": str(home / ".local/state"),
        "PATH": system_path(*bin_dirs),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "PYTHONDONTWRITEBYTECODE": "1",
        "LANE_AUTO_PRUNE": "0",
        "HERDR_LANE_AUTO_PRUNE": "0",
        **extra,
    }


def load_module_from_path(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# ---------------------------------------------------------------------------
# F. State directory writer (PR 3)
# ---------------------------------------------------------------------------


def test_state_dir_writes_all_artifacts_under_lane_only() -> None:
    """Records, mirrors, ledger, `.session`, checkpoints, lane dirs and archived lane jobs appear under
    `$XDG_STATE_HOME/lane/`, and nothing appears under `$XDG_STATE_HOME/herdr-lane/`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        state_home = root / "xdg-state"
        state_home.mkdir()
        new_dir = state_home / "lane"
        old_dir = state_home / "herdr-lane"

        bin_dir = root / "bin"
        write_fakes(bin_dir, {"herdr": FAKE_HERDR_SERVER, "codex": FAKE_CODEX})
        state_file = root / "herdr-state.json"
        state_file.write_text(json.dumps({
            "panes": [{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coord",
                       "agent_session": {}}],
        }))
        heavy = root / "heavy-status.py"
        heavy.write_text("import json\nprint(json.dumps({'load': [0.1], 'cores': 8, 'lane_budget': 6, "
                         "'slots': [], 'max': 2}))\n")
        cwd = root / "project"
        cwd.mkdir()

        env = clean_env(
            home, bin_dir,
            XDG_STATE_HOME=str(state_home),
            MUX_BACKEND="herdr",
            HERDR_PANE_ID="w1:p1",
            HERDR_SOCKET_PATH=str(root / "no-herdr.sock"),
            FAKE_STATE=str(state_file),
            FAKE_LOG=str(root / "herdr.log"),
            CODEX_HOME=str(root / "codex-home"),
            CLAUDE_CODE_SESSION_ID="coord-session",
            LANE_HEAVY_BIN=str(heavy),
            HERDR_HEAVY_BIN=str(heavy),
        )

        # 1. Start record (.lane) and ledger (.events).
        started = subprocess.run([str(LANE), "start", "demo", "--kind", "codex", "--cwd", str(cwd)],
                                 env=env, capture_output=True, text=True, timeout=30)
        assert started.returncode == 0, started.stdout + started.stderr
        assert (new_dir / "demo.lane").is_file(), f"missing {new_dir / 'demo.lane'}"
        assert (new_dir / "demo.events").is_file(), f"missing {new_dir / 'demo.events'}"
        record = json.loads((new_dir / "demo.lane").read_text())
        generation = record["generation"]

        # 2. Checkpoint (.checkpoints).
        cp = subprocess.run(
            [str(LANE), "checkpoint", "ready for check"],
            env={**env, "LOOMATIC_LANE": "demo", "HERDR_PANE_ID": record["pane_id"]},
            capture_output=True, text=True, timeout=30,
        )
        assert cp.returncode == 0, cp.stdout + cp.stderr
        assert (new_dir / "demo.checkpoints").is_file(), f"missing {new_dir / 'demo.checkpoints'}"

        # 3. Session hook (.session).
        hook_env = {**env, "LOOMATIC_LANE": "demo", "LOOMATIC_LANE_GENERATION": generation}
        hook = subprocess.run(
            [sys.executable, str(LANE_SESSION), "codex"],
            input=json.dumps({"hook_event_name": "SessionStart", "session_id": "sess-123", "cwd": str(cwd)}),
            env=hook_env, capture_output=True, text=True, timeout=30,
        )
        assert hook.returncode == 0, hook.stderr
        assert (new_dir / "demo.session").is_file(), f"missing {new_dir / 'demo.session'}"

        # 4. Mirror (.mirror) and lane dir via `lane remote`.
        mirror_payload = json.dumps({
            "pane_id": "block:7", "backend": "rex", "generation": "gen-peer-1",
            "coordinator": "w1:p1", "kind": "claude", "cwd": str(cwd),
        })
        rec = subprocess.run(
            [str(LANE), "remote", "record", "--protocol", "6", "--backend", "rex",
             "--lane", "peer-demo", "--data", mirror_payload],
            env=clean_env(home, bin_dir, XDG_STATE_HOME=str(state_home)),
            capture_output=True, text=True, timeout=30,
        )
        assert rec.returncode == 0, rec.stdout + rec.stderr
        assert json.loads(rec.stdout).get("ok") is True, rec.stdout
        assert (new_dir / "peer-demo.mirror").is_file(), f"missing {new_dir / 'peer-demo.mirror'}"

        made_dir = subprocess.run(
            [str(LANE), "remote", "dir", "--protocol", "6", "--backend", "rex", "--lane", "peer-demo"],
            env=clean_env(home, bin_dir, XDG_STATE_HOME=str(state_home)),
            capture_output=True, text=True, timeout=30,
        )
        assert made_dir.returncode == 0, made_dir.stdout + made_dir.stderr
        assert (new_dir / "peer-demo").is_dir()

        # 5. Archived lane job (<state>/lane/demo/jobs/<name>/).
        job_dir = state_home / "mux-job/herdr"
        job_dir.mkdir(parents=True, exist_ok=True)
        (job_dir / "j1.json").write_text(json.dumps({
            "name": "j1", "token": "t1", "state": "failed", "exit_code": 1,
            "owner_lane": "demo", "pane_id": "w1:p99", "summary": "pytest",
        }))
        closed = subprocess.run([str(LANE), "close", "demo"], env=env, capture_output=True, text=True, timeout=30)
        assert closed.returncode == 0, closed.stdout + closed.stderr
        assert (new_dir / "demo/jobs/j1/j1.json").is_file(), "archived job missing under lane/demo/jobs/j1"

        assert not old_dir.exists(), f"legacy state dir should never be created: {old_dir}"


# ---------------------------------------------------------------------------
# G. State directory readers (new path seen, old path NOT seen)
# ---------------------------------------------------------------------------


def _check_reader_lane_authority(root: Path, folder: str) -> bool:
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text(json.dumps({"pane_id": "w1:p9", "allow": ["merge"]}))
    env = clean_env(
        root / "home",
        XDG_STATE_HOME=str(state_home),
        LOOMATIC_LANE="demo",
        LOOMATIC_LANE_ALLOW="",
        HERDR_PANE_ID="w1:p9",
    )
    code = (
        f"import sys, json; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
        "from lane_auth.lanes import recorded_allow; "
        "import os; got = recorded_allow('demo', dict(os.environ)); "
        "print(json.dumps(sorted(got) if got is not None else None))"
    )
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    return json.loads(proc.stdout) == ["merge"]


def _check_reader_git_ff_default(root: Path, folder: str) -> bool:
    home = root / "home"
    home.mkdir()
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    bin_dir = root / "bin"
    write_fakes(bin_dir, {"herdr": FAKE_FF_HERDR})
    origin = root / "origin.git"
    upstream = root / "upstream"
    clone = root / "clone"
    git_env = clean_env(
        home, bin_dir,
        XDG_STATE_HOME=str(state_home),
        GIT_CONFIG_GLOBAL=os.devnull,
        GIT_CONFIG_NOSYSTEM="1",
        GIT_AUTHOR_NAME="t",
        GIT_AUTHOR_EMAIL="t@example.invalid",
        GIT_COMMITTER_NAME="t",
        GIT_COMMITTER_EMAIL="t@example.invalid",
    )

    def git(*args: str, cwd: Path) -> None:
        subprocess.run(["git", *args], cwd=cwd, env=git_env, check=True, capture_output=True, text=True)

    git("init", "-q", "--bare", "-b", "main", str(origin), cwd=root)
    git("clone", "-q", str(origin), str(upstream), cwd=root)
    (upstream / "a.txt").write_text("v1\n")
    git("add", "a.txt", cwd=upstream)
    git("commit", "-qm", "v1", cwd=upstream)
    git("push", "-q", "origin", "main", cwd=upstream)
    git("clone", "-q", str(origin), str(clone), cwd=root)
    (upstream / "a.txt").write_text("v2\n")
    git("add", "a.txt", cwd=upstream)
    git("commit", "-qm", "v2", cwd=upstream)
    git("push", "-q", "origin", "main", cwd=upstream)

    (lanes / "demo.lane").write_text(json.dumps({"pane_id": "w1:p9", "cwd": str(clone)}))
    proc = subprocess.run([sys.executable, str(GIT_FF_DEFAULT), str(clone)],
                          env=git_env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stdout + proc.stderr
    return "lane demo" in (proc.stdout + proc.stderr)


def _check_reader_forge_task(root: Path, folder: str) -> bool:
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text(json.dumps({"pane_id": "w1:p9", "allow": ["forge-ready"]}))
    env = clean_env(
        root / "home",
        XDG_STATE_HOME=str(state_home),
        LOOMATIC_LANE="demo",
        LOOMATIC_LANE_ALLOW="",
        HERDR_PANE_ID="w1:p9",
    )
    forge_lanes = load_module_from_path(f"_test_forge_lanes_{folder}", FORGE_LANES)
    return forge_lanes.lane_refusal("ready", env) is None


def _check_reader_laneguard(root: Path, folder: str) -> bool:
    home = root / "home"
    home.mkdir()
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text(json.dumps({"pane_id": "w1:p4", "kind": "codex"}))
    agents = root / "agents"
    agents.mkdir()
    log = root / "calls.log"
    log.touch()
    herdr_bin = root / "herdr"
    herdr_bin.write_text(FAKE_LANEGUARD_HERDR)
    herdr_bin.chmod(0o755)
    event = {"event": "pane_agent_status_changed", "data": {"pane_id": "w1:p4", "workspace_id": "w1",
                                                             "agent_status": "blocked"}}
    env = clean_env(
        home,
        XDG_STATE_HOME=str(state_home),
        PYTHONPATH=str(REPO / "mux/lib"),
        HERDR_BIN_PATH=str(herdr_bin),
        FAKE_LOG=str(log),
        FAKE_AGENTS=str(agents),
        HERDR_PLUGIN_STATE_DIR=str(root / "plugin"),
        LANE_GUARD_SETTLE_S="0",
        HERDR_PLUGIN_EVENT_JSON=json.dumps(event),
    )
    proc = subprocess.run([sys.executable, str(LANEGUARD)], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    return any("Lane demo is blocked" in line for line in log.read_text().splitlines())


def _check_reader_mux_job_lane_live(root: Path, folder: str) -> bool:
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text(json.dumps({"pane_id": "block:9"}))
    env = clean_env(root / "home", XDG_STATE_HOME=str(state_home))
    code = (
        f"import sys, json; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
        "from mux_job.core import lane_live; print(json.dumps(lane_live('demo')))"
    )
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    return json.loads(proc.stdout) is True


def _check_reader_mux_notify(root: Path, folder: str) -> bool:
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text(json.dumps({"pane_id": "block:99"}))
    env = clean_env(root / "home", XDG_STATE_HOME=str(state_home), REX_BLOCK="block:99")
    code = (
        f"import sys, json, os; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
        "import mux_notify; print(json.dumps(mux_notify.in_lane(dict(os.environ))))"
    )
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    return json.loads(proc.stdout) is True


def _check_reader_layout_presets(root: Path, folder: str) -> bool:
    home = root / "home"
    home.mkdir()
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    bin_dir = root / "bin"
    write_fakes(bin_dir, {"lazygit": "#!/bin/sh\nexit 0\n", "nvim": "#!/bin/sh\nexit 0\n"})
    cwd = root / "repo"
    cwd.mkdir()
    subprocess.run(["git", "init", "-q", str(cwd)], check=True,
                   env=clean_env(home, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1"))
    env = clean_env(home, bin_dir, XDG_STATE_HOME=str(state_home))
    code = (
        f"import sys, os; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
        f"import mux_layout_presets as p; preset = p.review({str(cwd)!r}, dict(os.environ), None); "
        "print(preset.column[0].line)"
    )
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    return str(lanes) in proc.stdout


def _check_reader_rex_lane_runner(root: Path, folder: str) -> bool:
    state_home = root / "state"
    lanes = state_home / folder
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text(json.dumps({"generation": "gen1", "pane_id": "block:9"}))
    env = clean_env(root / "home", XDG_STATE_HOME=str(state_home))
    code = (
        f"import sys, json; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
        "from mux_rex.lane_runner import own_record; "
        "print(json.dumps(own_record('demo', 'gen1', 'block:9')))"
    )
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], env=env, capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    return json.loads(proc.stdout) is True


def _check_reader_safe_run_suspend(root: Path, folder: str) -> bool:
    home = root / "home"
    suspend = home / ".local/state" / folder / ".suspend"
    suspend.mkdir(parents=True)
    (suspend / "snapshot.json").write_text("{}\n")
    env = clean_env(home)
    proc = subprocess.run([str(SAFE_RUN), "--dry-run", "--", "true"], cwd=root, env=env,
                          capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stdout + proc.stderr
    expected = str(suspend.resolve())
    return expected in proc.stdout


STATE_DIR_READERS = (
    ("lane_authority_guard", _check_reader_lane_authority),
    ("git_ff_default", _check_reader_git_ff_default),
    ("forge_task", _check_reader_forge_task),
    ("laneguard", _check_reader_laneguard),
    ("mux_job_lane_live", _check_reader_mux_job_lane_live),
    ("mux_notify", _check_reader_mux_notify),
    ("layout_presets", _check_reader_layout_presets),
    ("rex_lane_runner", _check_reader_rex_lane_runner),
    ("safe_run_suspend", _check_reader_safe_run_suspend),
)


@pytest.mark.parametrize(("name", "probe"), STATE_DIR_READERS, ids=[item[0] for item in STATE_DIR_READERS])
def test_state_dir_reader_sees_lane_and_ignores_herdr_lane(name: str, probe) -> None:
    """Every reader sees a record only under `lane/` and does NOT see one only under `herdr-lane/`."""
    with tempfile.TemporaryDirectory() as raw_new:
        seen_new = probe(Path(raw_new).resolve(), "lane")
    with tempfile.TemporaryDirectory() as raw_old:
        seen_old = probe(Path(raw_old).resolve(), "herdr-lane")

    assert seen_new is True, f"{name}: did not see record at $XDG_STATE_HOME/lane/"
    assert seen_old is False, f"{name}: unexpectedly saw record only at legacy $XDG_STATE_HOME/herdr-lane/"


# ---------------------------------------------------------------------------
# H. Wake paths (PR 3)
# ---------------------------------------------------------------------------


def test_pi_lane_wait_runs_local_lane_and_wakes_with_custom_type_lane() -> None:
    """Pi `lane_wait` runs `~/.local/bin/lane` (fallback `lane`, never `herdr-lane`) and wakes with
    customType `'lane'`."""
    node = shutil.which("node")
    if not node:
        pytest.fail("node is not on PATH: Pi lane_wait test requires Node >= 23.6")

    script = r"""
import assert from "node:assert/strict";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import path from "node:path";
import { pathToFileURL } from "node:url";

const aiStub = `
export const Type = {
  Object: (p) => p,
  Array: (i, o) => ({ i, o }),
  String: (o) => o,
  Number: (o) => o,
  Optional: (x) => x,
};`;
const agentStub = `export const defineTool = (x) => x;`;
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === "@earendil-works/pi-ai") return { url: `data:text/javascript,${encodeURIComponent(aiStub)}`, shortCircuit: true };
    if (specifier === "@earendil-works/pi-coding-agent") return { url: `data:text/javascript,${encodeURIComponent(agentStub)}`, shortCircuit: true };
    return next(specifier, context);
  },
});

const { default: register } = await import(pathToFileURL(process.env.INDEX_TS).href);
const tools = new Map();
const sent = [];
const pi = {
  registerTool(tool) { tools.set(tool.name, tool); },
  on() {},
  events: { emit() {} },
  sendMessage(message, options) { sent.push({ message, options }); },
};
register(pi);
const laneWait = tools.get("lane_wait");
assert.ok(laneWait, "lane_wait tool not registered");

const ctx = { isIdle: () => true };
await laneWait.execute("call-1", { lane: "demo", timeout_minutes: 1 }, undefined, undefined, ctx);

const deadline = Date.now() + 10_000;
while (sent.length === 0 && Date.now() < deadline) {
  await new Promise((resolve) => setTimeout(resolve, 25));
}
assert.equal(sent.length, 1, `expected 1 wake, got ${sent.length}`);
console.log(JSON.stringify({
  customType: sent[0].message.customType,
  content: sent[0].message.content,
  log: readFileSync(process.env.INVOKED_LOG, "utf8").trim(),
}));
"""

    fake_lane = (
        "#!/bin/sh\n"
        "echo \"$0 $*\" >> \"$INVOKED_LOG\"\n"
        "echo \"Lane demo: RESULT: done\"\n"
    )
    decoy_herdr_lane = (
        "#!/bin/sh\n"
        "echo \"DECOY:$0 $*\" >> \"$INVOKED_LOG\"\n"
        "exit 99\n"
    )

    # Case 1: ~/.local/bin/lane exists (with a decoy ~/.local/bin/herdr-lane beside it).
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve() / "home"
        local_bin = home / ".local/bin"
        write_fakes(local_bin, {"lane": fake_lane, "herdr-lane": decoy_herdr_lane})
        invoked_log = Path(raw).resolve() / "invoked.log"
        invoked_log.touch()
        env = clean_env(home, Path(node).parent, INDEX_TS=str(PI_LOOMATIC_CORE), INVOKED_LOG=str(invoked_log))
        proc = subprocess.run([node, "--input-type=module", "-e", script], env=env,
                              capture_output=True, text=True, timeout=30)
        assert proc.returncode == 0, proc.stdout + proc.stderr
        result = json.loads(proc.stdout)
        assert result["customType"] == "lane", f"expected customType 'lane', got {result!r}"
        assert result["log"].startswith(str(local_bin / "lane")), f"did not run ~/.local/bin/lane: {result!r}"
        assert "DECOY:" not in result["log"]

    # Case 2: ~/.local/bin/lane absent, decoy ~/.local/bin/herdr-lane present, fake `lane` on PATH.
    with tempfile.TemporaryDirectory() as raw:
        home = Path(raw).resolve() / "home"
        local_bin = home / ".local/bin"
        write_fakes(local_bin, {"herdr-lane": decoy_herdr_lane})
        path_bin = Path(raw).resolve() / "path-bin"
        write_fakes(path_bin, {"lane": fake_lane})
        invoked_log = Path(raw).resolve() / "invoked.log"
        invoked_log.touch()
        env = clean_env(home, path_bin, Path(node).parent,
                        INDEX_TS=str(PI_LOOMATIC_CORE), INVOKED_LOG=str(invoked_log))
        proc = subprocess.run([node, "--input-type=module", "-e", script], env=env,
                              capture_output=True, text=True, timeout=30)
        assert proc.returncode == 0, proc.stdout + proc.stderr
        result = json.loads(proc.stdout)
        assert result["customType"] == "lane", f"expected customType 'lane', got {result!r}"
        assert "DECOY:" not in result["log"], f"fell back to legacy herdr-lane: {result!r}"
        assert "wait demo" in result["log"], result


def test_process_scan_and_laneguard_arm_lane_wait_watch_and_remote_lanes() -> None:
    """`lane wait X`, `lane watch ... X`, and `lane remote lanes --lane ...X...` all count as armed for
    the process scan (`mux_lane.processes.waits_on`) and laneguard."""
    code = (
        f"import sys, json; sys.path.insert(0, {str(REPO / 'mux/lib')!r}); "
        "from mux_lane.processes import waits_on; "
        "cases = ["
        "  'python3 /Users/u/.local/bin/lane wait demo --foreground',"
        "  'python3 /Users/u/.local/bin/lane watch alpha demo --foreground',"
        "  'python3 /Users/u/.local/bin/lane remote lanes --protocol 6 --backend rex --lane alpha,demo,omega',"
        "  'python3 /Users/u/.local/bin/lane remote watch --protocol 6 --backend herdr --lane demo',"
        "]; "
        "print(json.dumps({cmd: waits_on(cmd, 'demo') for cmd in cases}))"
    )
    proc = subprocess.run([sys.executable, "-I", "-B", "-c", code], capture_output=True, text=True, timeout=30)
    assert proc.returncode == 0, proc.stderr
    results = json.loads(proc.stdout)
    for cmd, matched in results.items():
        assert matched is True, f"waits_on did not recognize armed process: {cmd!r}"

    # Verify laneguard suppresses blocked notifications for each of those armed wait process forms.
    sleepers: list[subprocess.Popen[bytes]] = []
    try:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home = root / "home"
            home.mkdir()
            state_home = root / "state"
            lanes = state_home / "lane"
            lanes.mkdir(parents=True)
            (lanes / "demo.lane").write_text(json.dumps({"pane_id": "w1:p4", "kind": "codex"}))
            agents = root / "agents"
            agents.mkdir()
            log = root / "calls.log"
            herdr_bin = root / "herdr"
            herdr_bin.write_text(FAKE_LANEGUARD_HERDR)
            herdr_bin.chmod(0o755)
            event = {"event": "pane_agent_status_changed",
                     "data": {"pane_id": "w1:p4", "workspace_id": "w1", "agent_status": "blocked"}}
            env = clean_env(
                home,
                XDG_STATE_HOME=str(state_home),
                PYTHONPATH=str(REPO / "mux/lib"),
                HERDR_BIN_PATH=str(herdr_bin),
                FAKE_LOG=str(log),
                FAKE_AGENTS=str(agents),
                HERDR_PLUGIN_STATE_DIR=str(root / "plugin"),
                LANE_GUARD_SETTLE_S="0",
                HERDR_PLUGIN_EVENT_JSON=json.dumps(event),
            )

            # First prove that WITHOUT an armed wait, laneguard DOES notify (so suppression below is meaningful).
            log.write_text("")
            baseline = subprocess.run([sys.executable, str(LANEGUARD)], env=env,
                                      capture_output=True, text=True, timeout=30)
            assert baseline.returncode == 0, baseline.stderr
            assert "Lane demo is blocked" in log.read_text(), "baseline unwaited blocked notice did not fire"

            armed_cases = (
                (".pid", ("lane", "wait", "demo", "--foreground")),
                (".watch", ("lane", "watch", "alpha", "demo", "--foreground")),
                (".remote-pid", ("lane", "remote", "lanes", "--protocol", "6", "--backend", "herdr",
                                 "--lane", "alpha,demo,omega")),
            )
            for suffix, argv in armed_cases:
                for old_suffix in (".pid", ".watch", ".remote-pid"):
                    (lanes / f"demo{old_suffix}").unlink(missing_ok=True)
                sleeper = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", *argv])
                sleepers.append(sleeper)
                (lanes / f"demo{suffix}").write_text(json.dumps({"pid": sleeper.pid, "lane": "demo"}))
                log.write_text("")
                run = subprocess.run([sys.executable, str(LANEGUARD)], env=env,
                                     capture_output=True, text=True, timeout=30)
                assert run.returncode == 0, run.stderr
                notices = [line for line in log.read_text().splitlines() if "notification show" in line]
                assert notices == [], f"laneguard notified despite armed {argv!r}: {notices!r}"
    finally:
        for sleeper in sleepers:
            sleeper.kill()
            sleeper.wait()


def test_laneguard_hints_name_lane_watch_and_wait() -> None:
    """Laneguard notice hints read `lane watch <lanes>` and `lane wait <lane>`, never `herdr-lane`."""
    with tempfile.TemporaryDirectory() as raw:
        root = Path(raw).resolve()
        home = root / "home"
        home.mkdir()
        state_home = root / "state"
        lanes = state_home / "lane"
        lanes.mkdir(parents=True)
        (lanes / "demo.lane").write_text(json.dumps({"pane_id": "w1:p4", "coordinator": "w1:p1", "kind": "codex"}))
        agents = root / "agents"
        agents.mkdir()
        (agents / "demo").write_text("working")
        (agents / "w1:p1").write_text("idle")
        log = root / "calls.log"
        herdr_bin = root / "herdr"
        herdr_bin.write_text(FAKE_LANEGUARD_HERDR)
        herdr_bin.chmod(0o755)
        base_env = clean_env(
            home,
            XDG_STATE_HOME=str(state_home),
            PYTHONPATH=str(REPO / "mux/lib"),
            HERDR_BIN_PATH=str(herdr_bin),
            FAKE_LOG=str(log),
            FAKE_AGENTS=str(agents),
            HERDR_PLUGIN_STATE_DIR=str(root / "plugin"),
            LANE_GUARD_SETTLE_S="0",
        )

        # 1. Coordinator idle -> `lane watch demo`.
        log.write_text("")
        idle_event = {"event": "pane_agent_status_changed",
                      "data": {"pane_id": "w1:p1", "workspace_id": "w1", "agent_status": "idle"}}
        proc = subprocess.run([sys.executable, str(LANEGUARD)],
                              env={**base_env, "HERDR_PLUGIN_EVENT_JSON": json.dumps(idle_event)},
                              capture_output=True, text=True, timeout=30)
        assert proc.returncode == 0, proc.stderr
        idle_out = log.read_text()
        assert "lane watch demo" in idle_out, f"expected 'lane watch demo' hint: {idle_out!r}"
        assert "herdr-lane" not in idle_out, f"legacy herdr-lane in coordinator idle hint: {idle_out!r}"

        # 2. Blocked lane -> `lane wait demo`.
        log.write_text("")
        (agents / "demo").write_text("blocked")
        blocked_event = {"event": "pane_agent_status_changed",
                         "data": {"pane_id": "w1:p4", "workspace_id": "w1", "agent_status": "blocked"}}
        proc = subprocess.run([sys.executable, str(LANEGUARD)],
                              env={**base_env, "HERDR_PLUGIN_EVENT_JSON": json.dumps(blocked_event)},
                              capture_output=True, text=True, timeout=30)
        assert proc.returncode == 0, proc.stderr
        blocked_out = log.read_text()
        assert "lane wait demo" in blocked_out, f"expected 'lane wait demo' hint: {blocked_out!r}"
        assert "herdr-lane" not in blocked_out, f"legacy herdr-lane in blocked hint: {blocked_out!r}"


# ---------------------------------------------------------------------------
# I. Repository guard (PR 3, extended by PR 2 and PR 4)
# ---------------------------------------------------------------------------


def test_no_legacy_herdr_lane_names_in_tracked_files() -> None:
    """Tracked files (`git ls-files`) contain no `herdr-lane|herdr_lane|HERDR_LANE_|state/herdr-lane`,
    `herdr-heavy|HERDR_HEAVY_|/tmp/herdr-heavy`, or `HERDR_SERVICE_(?!BIN)|HERDR_JOB_|HERDR_CALL_S`
    outside the explicit allowlist."""
    tracked = subprocess.run(
        ["git", "-C", str(REPO), "ls-files", "-z"],
        check=True, capture_output=True,
    ).stdout.decode("utf-8").split("\0")

    bad_paths: list[str] = []
    bad_lines: list[str] = []
    for rel in tracked:
        if not rel or rel in REPO_GUARD_ALLOWLIST:
            continue
        if LEGACY_LANE_RE.search(rel):
            bad_paths.append(rel)
        path = REPO / rel
        if not path.is_file() or path.is_symlink():
            continue
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError):
            continue
        for lineno, line in enumerate(text.splitlines(), 1):
            if LEGACY_LANE_RE.search(line):
                bad_lines.append(f"{rel}:{lineno}: {line.strip()[:120]}")

    assert not bad_paths and not bad_lines, (
        f"legacy herdr names remain in tracked files "
        f"({len(bad_paths)} paths, {len(bad_lines)} lines):\n"
        + "\n".join(bad_paths[:20] + bad_lines[:30])
    )

"""Rex backend of mux-job: a one-shot background shell job in its own owned Rex window (docs/mux.md, "mux-job").

  mux-job run <name> [--cwd DIR] [--keep-open] [--notify] [--workspace SESSION] -- <command>...
  mux-job wait <name>... [--timeout-min N] [--foreground | --thread ID]
  mux-job status [<name>] [--json]
  mux-job log <name> [--lines N]
  mux-job stop <name>...
  mux-job clean [<name>...] [--keep-files]
  mux-job prune [--dry-run]

`run` opens window `job-<name>` in your session without taking focus (the session of $REX_BLOCK; pass
--workspace SESSION outside a Rex terminal), runs the command there through your interactive login
shell and returns at once with the log and result paths. A name whose job still runs is refused; a
finished one is replaced (its window, if still open, is closed and its files are overwritten), unless
another lane that is still open owns it: that lane's evidence stays, and the refusal suggests a free name.
Each record keeps its owner: the lane (LOOMATIC_LANE, LOOMATIC_LANE_GENERATION) and the caller's block
(REX_BLOCK); `status` shows it, tagged (closed) when that lane is no longer open here or (pane gone).

The window runs this module's runner: the command gets the terminal (Ctrl-C typed there reaches it)
in its own process group, and its output, stdout and stderr merged, goes both to the window and to
<name>.log (0600; past MUX_JOB_LOG_MAX_BYTES, default 64 MiB, the older half moves to <name>.log.1
and the oldest output is dropped). When it ends the runner writes <name>.result (0600): exit code,
duration, the last lines of output, and a last line `RESULT: done` (exit 0, neither stopped nor hung
up) or `RESULT: BLOCKED exit N` (`RESULT: BLOCKED stopped (exit 0)` for a stop it caught and exited 0
on). At the end the window closes by itself, a failed job's too, after its error report (the log and
result stay); --keep-open keeps it open on a login shell for you to inspect, until `clean` closes it.

Notices: the runner reports with the program status protocol (OSC 7501, app=mux-job), so Rex's
Program Activity shows and notifies: working while it runs, done on exit 0, error on any other
exit, cleared on `stop`. With --notify, finish and failure also emit an OSC 9 terminal notification
right beside OSC 7501 so notices reach the user directly. Titles and messages name
only the window (job-<name>) and the program plus at most one subcommand of an allowlist (`pnpm test`),
never other arguments.

`wait` ends at the first of the jobs to finish (a finish within a second of it is reported along)
or at --timeout-min (default 60): it watches the local job state files directly (0 `rex events`
processes spawned) — on macOS via kqueue on the parent state directory so atomic `os.replace` wakes
it immediately, and on Linux (or with MUX_JOB_WAIT_STAT_POLL=1) via a 0.25 s stat poll — with a 5 s
backstop for a runner killed without updating its record. Like `lane wait`, --foreground waits here
and prints the outcome (implied in Claude Code, where CLAUDE_CODE_SESSION_ID is set: run it as a
run_in_background command; Pi's job_wait tool runs it for you; Antigravity and a shell pass it), and
it is refused as `... &` inside a compound command (exit 1: its outcome would wake nobody). Without
--foreground it detaches and wakes the Codex thread (--thread, default CODEX_THREAD_ID) with
`codex queue`; that reaches only a Codex on the shared app-server: in embedded Codex pass
--foreground. Exit 0 once an outcome is printed (finished, window gone or timeout), 1 on a refusal or
an error, 2 on a usage error.

`status` lists the jobs (running, done, failed, stopped or gone) with their window; `log` prints the
last --lines (default 80; 0: all) of the log; `stop` checks the record first (skipping Rex calls when
already finished or stopped), sends SIGTERM to the job's process group, then SIGKILL after
MUX_JOB_STOP_S (10) to what is left of the group, records it (`RESULT: BLOCKED exit 143`) and closes
the window; `clean` closes the windows of finished jobs and removes their files (--keep-files: only
the windows); inside a lane a bare `clean` touches only that lane's jobs. `prune` removes expired jobs
(done after 24 h, failed, stopped or gone after 7 days, the oldest finished, done first, past 100 jobs or
1 GiB; never a running job or an open --keep-open window; --dry-run lists them); run and clean prune at
most hourly by themselves (MUX_JOB_AUTO_PRUNE=0: never). Every `rex` call runs with `--autostart=false`.

Allowed inside delegated lanes (LOOMATIC_LANE): a job is not a lane and takes no lane budget (the
lane authority guard still checks the command after --, in its --cwd, and the job runs with the lane's
exec-time guard and no capability, or not at all when that guard cannot be set up). The Herdr backend
(mux_herdr/job.py, herdr-job) is the same tool in a Herdr tab.

State: ${XDG_STATE_HOME:-~/.local/state}/mux-job/rex/ (0700): <name>.json, <name>.log, <name>.result.
"""
from __future__ import annotations

import contextlib
import os
import sys
from pathlib import Path

if __package__ in (None, ""):  # run as a file: the window's runner
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import mux_shared  # noqa: E402
from mux_job import core  # noqa: E402
from mux_job.core import JobCore, JobError, Record, summarize  # noqa: E402,F401  (JobCore, summarize: for tests)
from mux_rex import client  # noqa: E402
from mux_rex.service import program_status  # noqa: E402

APP = "mux-job"
SELF = Path(__file__).resolve()
StateFileWatcher = core.StateFileWatcher  # the wait's watcher, shared with the Herdr backend (for the tests)
REX = client.Client(("MUX_JOB_REX",), "rex not found: install Rex, or set MUX_JOB_REX to its CLI", JobError)
rex_bin = REX.binary
rex = REX.run  # explicit block-targeted calls strip REX_BLOCK/REX_SESSION; `whoami` keeps them (keep_scope)
rex_json = REX.json
block_open = REX.block_open
osc9 = mux_shared.osc9  # every OSC 9 notification is mux_shared's


def close_block(block: str | None) -> None:
    if block and block_open(block):
        with contextlib.suppress(JobError):
            rex("block", "close", block)


class Rex(core.Backend):
    name = "rex"
    place = "window"
    workspace_metavar = "SESSION"
    pane_env = "REX_BLOCK"
    knob_prefixes = ("MUX_JOB_",)
    runner_file = SELF
    doc = __doc__ or ""

    def default_workspace(self) -> str:
        if not os.environ.get("REX_BLOCK"):
            raise JobError("not in a Rex terminal (REX_BLOCK is unset): pass --workspace SESSION")
        try:
            session = rex_json("whoami", "--json").get("session_id")
        except JobError as error:
            raise JobError(f"cannot tell your Rex session ({error}); pass --workspace SESSION") from None
        if not session:
            raise JobError("cannot tell your Rex session (rex whoami names none); pass --workspace SESSION")
        return str(session)

    def stray(self, workspace: str, name: str) -> str | None:
        windows = rex_json("window", "ls", "-s", workspace, "--json", "--short=false").get("windows") or []
        stray = next((str(row.get("window_id")) for row in windows if row.get("label") == f"job-{name}"), None)
        if not stray:
            return None
        return (f"window {stray} is labeled job-{name} but {core.PROG} has no record of it (left over or started by "
                f"hand); read it (rex capture -w {stray} -s {workspace}) and close it yourself, then run again")

    def launch(self, name: str, token: str, workspace: str, cwd: Path, runner: list[str]) -> Record:
        flags = ["--env", f"MUX_JOB_REX={rex_bin()}"]
        for key, value in self.runner_env().items():
            flags += ["--env", f"{key}={value}"]
        created = rex_json("window", "new", "-s", workspace, f"job-{name}", "-c", str(cwd), "--focus=false",
                           "--interactive", "--json", *flags, "--", *runner)
        block = str((created.get("block_ids") or [""])[0])
        if not block:
            raise JobError("rex window new returned no block")
        return {"session_id": workspace, "block_id": block, "window_id": str(created.get("window_id") or "")}

    def ids(self, data: Record) -> Record:
        return {key: data.get(key) for key in ("block_id", "window_id", "session_id")}

    def handle(self, data: Record) -> str | None:
        return data.get("block_id")

    def is_open(self, data: Record) -> bool:
        return block_open(data.get("block_id"))

    def close(self, data: Record) -> None:
        close_block(data.get("block_id"))

    def where(self, data: Record) -> str:
        return (f"window job-{data.get('name')} ({data.get('window_id')}, block {data.get('block_id')}, "
                f"session {data.get('session_id')})")

    def pane_open(self, pane: str) -> bool:
        return block_open(pane)

    def runner_ids(self) -> Record:
        block = os.environ.get("REX_BLOCK")
        return {"block_id": block} if block else {}

    def report(self, name: str, state: str, msg: str = "") -> None:
        sys.stdout.write(program_status(state, msg, APP))
        sys.stdout.flush()

    def notify_terminal(self, name: str, state: str, msg: str) -> None:
        sys.stdout.write(osc9(msg))
        sys.stdout.flush()

    def notice(self, title: str, body: str) -> None:
        # Rex has no notification call: OSC 9 on the caller's terminal (remembered before the wait detached). With no
        # terminal to take it, wake_codex's wait.log keeps it (the retired lane guard's spool is gone).
        mux_shared.terminal_notice(f"{title}: {body}")

    def before_detach(self) -> None:
        mux_shared.remember_terminal()

    def close_own(self, data: Record) -> None:
        close_block(os.environ.get("REX_BLOCK"))


def main(argv: list[str]) -> int:
    return JobCore(Rex()).main(argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

"""mux-job on the Rex provider: a one-shot background shell job in its own owned Rex window (docs/mux.md, "mux-job").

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
processes spawned) — on macOS via kqueue (mux_shared.FileWatcher) on the parent state directory, so an atomic
`os.replace` wakes it immediately, and on each record, and on Linux (or with MUX_JOB_WAIT_STAT_POLL=1) via a 0.25 s
stat poll — with a 5 s backstop for a runner killed without updating its record. Like `lane wait`, --foreground waits here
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

Allowed inside delegated lanes (LOOMATIC_LANE): a job is not a lane and takes no lane budget (it runs with the
lane's markers, LOOMATIC_LANE and LOOMATIC_LANE_SERVICE). The Herdr backend
(mux_herdr/job.py, herdr-job) is the same tool in a Herdr tab.

State: ${XDG_STATE_HOME:-~/.local/state}/mux-job/rex/ (0700): <name>.json, <name>.log, <name>.result.
"""
from __future__ import annotations

import sys
from pathlib import Path

if __package__ in (None, ""):  # run as a file: the window's runner
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from mux_job import core  # noqa: E402
from mux_job.core import JobCore, JobError, Record, summarize  # noqa: E402,F401  (JobCore, summarize: for tests)

SELF = Path(__file__).resolve()
StateFileWatcher = core.StateFileWatcher  # the wait's watcher, shared with the Herdr provider (for the tests)
osc9 = core.mux_shared.osc9  # every OSC 9 notification is mux_shared's


def job_core() -> JobCore:
    """mux-job on the Rex provider (mux_rex.provider: a window per job, OSC 7501 and OSC 9 notices)."""
    return JobCore(core.provider("rex"), __doc__ or "", SELF)


def main(argv: list[str]) -> int:
    return job_core().main(argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

"""mux-job on the Herdr provider (herdr-job): a one-shot background shell job in its own owned Herdr tab (docs/mux.md, "mux-job").

  herdr-job run <name> [--cwd DIR] [--keep-open] [--notify] [--workspace WORKSPACE] -- <command>...
  herdr-job wait <name>... [--timeout-min N] [--foreground | --thread ID]
  herdr-job status [<name>] [--json]
  herdr-job log <name> [--lines N]
  herdr-job stop <name>...
  herdr-job clean [<name>...] [--keep-files]
  herdr-job prune [--dry-run]

The same tool as the Rex backend (mux_rex/job.py), with the same subcommands, result file and rules (its messages
and result file say mux-job too); `mux-job` runs it on the Herdr backend. `run` opens tab `job-<name>` (its pane labeled the same) in your workspace without
taking focus (the workspace of $HERDR_PANE_ID; pass --workspace, an ID or a label, outside a Herdr pane) and
types the runner
into the tab's shell, which execs it: the runner reads the command from the job's record (no command on the
typed line, so no line-length limit and no arguments in the shell's history), gives it the terminal in its own
process group (Ctrl-C typed there reaches it) and tees its output to <name>.log. At the end the tab closes by
itself, a failed job's too, after its notification (--keep-open keeps it open on a login shell until `clean`).
The owner pane recorded is $HERDR_PANE_ID; ownership, the lane-scoped clean and prune are the Rex backend's.

Notices: while it runs the pane reports display metadata (source loomatic:mux-job: a title naming job-<name>
and the program); at the end a Herdr notification says done (exit 0, sound done) or failed (any other exit,
sound request), so it reaches SSH clients too; a stop shows nothing. Titles and messages name only the job and
the program plus at most one allowlisted subcommand, as on Rex. Herdr shows no status for a pane that is not
an agent (no Program Activity): docs/mux.md records the gap.

`wait` watches the jobs' records, as on Rex (mux_job.core.StateFileWatcher: kqueue on macOS, a stat poll
elsewhere; no Herdr connection), checking the tabs at least every 5 s. --notify is accepted and changes nothing:
Herdr always notifies at the end (it shows no status for a pane that is not an agent). A pane that herdr-layout
moved (a new pane ID) is found again by its label and shell PID; Herdr reuses pane IDs, so a pane is the job's only
with both (an ID alone never closes a pane). Knobs are MUX_JOB_<NAME>, as on Rex; MUX_JOB_HERDR names the herdr
CLI.

Allowed inside delegated lanes (LOOMATIC_LANE), as on Rex.

State: ${XDG_STATE_HOME:-~/.local/state}/mux-job/herdr/ (0700): <name>.json, <name>.log, <name>.result.
"""
from __future__ import annotations

import sys
from pathlib import Path

if __package__ in (None, ""):  # run as a file: the tab's runner
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import mux_herdr  # noqa: E402,F401  (puts the Herdr library on sys.path)
from mux_job import core  # noqa: E402
from mux_job.core import JobCore, JobError, Record, summarize  # noqa: E402,F401  (JobCore, summarize: for tests)

SELF = Path(__file__).resolve()


def job_core() -> JobCore:
    """mux-job on the Herdr provider (mux_herdr.provider: a tab per job, pane metadata and notifications)."""
    return JobCore(core.provider("herdr"), __doc__ or "", SELF)


def main(argv: list[str]) -> int:
    return job_core().main(argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

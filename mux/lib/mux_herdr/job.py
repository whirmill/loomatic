"""Herdr backend of mux-job (herdr-job): a one-shot background shell job in its own owned Herdr tab (docs/mux.md, "mux-job").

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
with both (an ID alone never closes a pane). Knobs are MUX_JOB_<NAME>, then HERDR_JOB_<NAME> (the neutral name
wins, as everywhere); MUX_JOB_HERDR (or HERDR_JOB_HERDR) names the herdr CLI.

Allowed inside delegated lanes (LOOMATIC_LANE), as on Rex.

State: ${XDG_STATE_HOME:-~/.local/state}/mux-job/herdr/ (0700): <name>.json, <name>.log, <name>.result.
"""
from __future__ import annotations

import contextlib
import json
import os
import shlex
import shutil
import subprocess
import sys
from pathlib import Path

if __package__ in (None, ""):  # run as a file: the tab's runner
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import mux_herdr  # noqa: E402,F401  (puts the Herdr library on sys.path)
from mux_job import core  # noqa: E402
from mux_job.core import JobCore, JobError, Record, summarize  # noqa: E402,F401  (JobCore, summarize: for tests)

SOURCE = "loomatic:mux-job"  # the metadata source this backend reports under
SELF = Path(__file__).resolve()
NOTIFY_MAX = 400


def herdr_bin() -> str:
    """MUX_JOB_HERDR (HERDR_JOB_HERDR), else herdr on PATH."""
    explicit = os.environ.get("MUX_JOB_HERDR") or os.environ.get("HERDR_JOB_HERDR")
    if explicit:
        return explicit
    found = shutil.which("herdr")
    if found:
        return found
    raise JobError("herdr not found: install Herdr, or set MUX_JOB_HERDR to its CLI")


def herdr(*args: str, timeout: float = 30) -> Record:
    """One herdr call: its `result`, or JobError with Herdr's error code as the message's tail."""
    try:
        done = subprocess.run([herdr_bin(), *args], capture_output=True, text=True, timeout=timeout, check=False)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise JobError(f"herdr {' '.join(args[:2])}: {error}") from None
    try:
        payload = json.loads(done.stdout or done.stderr or "{}")
    except json.JSONDecodeError:
        payload = {}
    if not isinstance(payload, dict):
        payload = {}
    if done.returncode == 0:
        result = payload.get("result")
        return result if isinstance(result, dict) else {}
    error = payload.get("error") if isinstance(payload.get("error"), dict) else {}
    code = error.get("code") or (done.stderr.strip().splitlines() or [f"exit {done.returncode}"])[0]
    failure = JobError(f"herdr {' '.join(args[:2])} failed ({code})")
    failure.code = code  # type: ignore[attr-defined]
    raise failure


def code_of(error: JobError) -> str | None:
    return getattr(error, "code", None)


def pane_info(pane: str) -> Record | None:
    """`herdr pane get`'s pane, or None when there is no such pane."""
    try:
        return herdr("pane", "get", pane).get("pane") or {}
    except JobError as error:
        if code_of(error) == "pane_not_found":
            return None
        raise


def shell_pid(pane: str) -> int | None:
    try:
        pid = (herdr("pane", "process-info", "--pane", pane).get("process_info") or {}).get("shell_pid")
    except JobError:
        return None
    return pid if isinstance(pid, int) and pid > 0 else None


def labeled(name: str) -> list[Record]:
    return [row for row in herdr("pane", "list").get("panes") or [] if row.get("label") == f"job-{name}"]


def owned(data: Record, pane: str, label: str | None) -> bool:
    """Whether `pane` is this job's: labeled job-<name> and its shell the recorded one (the runner execs in it, so
    the runner's PID). Herdr reuses pane IDs (w1:p2 after a restart): an ID alone never proves it."""
    pid = data.get("pane_pid")
    return (isinstance(pid, int) and pid > 0 and label == f"job-{data.get('name')}"
            and shell_pid(pane) == pid)


def resolve(data: Record) -> str | None:
    """The job's live pane: the recorded one if it is still the job's, else (herdr-layout moved it: a new ID) the
    pane labeled job-<name> whose shell is the recorded one, recorded for next time; None when it is gone."""
    pane = data.get("pane_id")
    if not pane:
        return None
    info = pane_info(str(pane))
    if info is not None and owned(data, str(pane), info.get("label")):
        # Herdr 0.9.5 still answers a moved pane's former ID with the pane as it is now: record where it is.
        return follow(data, {"pane_id": info.get("pane_id") or pane, **info})
    for row in labeled(str(data.get("name"))):
        moved = str(row.get("pane_id") or "")
        if moved and moved != pane and owned(data, moved, row.get("label")):
            return follow(data, row)
    return None


def follow(data: Record, row: Record) -> str:
    """The job's pane is `row` (`pane get` or `pane list`): record its current IDs if they changed."""
    ids = {"pane_id": str(row["pane_id"]), "tab_id": row.get("tab_id") or data.get("tab_id"),
           "workspace_id": row.get("workspace_id") or data.get("workspace_id")}
    if any(data.get(key) != value for key, value in ids.items()):
        if data.get("token"):
            with contextlib.suppress(OSError):
                core.Store(Herdr.name).update(str(data.get("name")), str(data.get("token")), **ids)
        data.update(ids)
    return ids["pane_id"]


def notify(title: str, body: str, sound: str) -> None:
    text = core.CONTROL.sub(" ", body).strip()
    if len(text) > NOTIFY_MAX:
        text = text[:NOTIFY_MAX - 3] + "..."
    with contextlib.suppress(JobError):
        herdr("notification", "show", title, "--body", text, "--sound", sound)


class Herdr(core.Backend):
    name = "herdr"
    place = "tab"
    workspace_metavar = "WORKSPACE"
    pane_env = "HERDR_PANE_ID"
    knob_prefixes = ("MUX_JOB_", "HERDR_JOB_")  # the neutral name wins, as on Rex
    runner_file = SELF
    doc = __doc__ or ""

    def find_workspace(self, target: str) -> str:
        """--workspace by ID, else by label (as Rex takes a session's ID or label): `tab create` takes an ID."""
        rows = [row for row in herdr("workspace", "list").get("workspaces") or [] if isinstance(row, dict)]
        if any(str(row.get("workspace_id")) == target for row in rows):
            return target
        labeled = [str(row["workspace_id"]) for row in rows if row.get("workspace_id") and row.get("label") == target]
        if len(labeled) == 1:
            return labeled[0]
        if labeled:
            raise JobError(f"--workspace {target!r} labels more than one Herdr workspace ({', '.join(labeled)}): "
                           f"pass its ID")
        raise JobError(f"no Herdr workspace {target!r} (an ID or a label: herdr workspace list)")

    def default_workspace(self) -> str:
        pane = os.environ.get("HERDR_PANE_ID")
        if not pane:
            raise JobError("not in a Herdr pane (HERDR_PANE_ID is unset): pass --workspace (an ID or a label)")
        try:
            workspace = (herdr("pane", "get", pane).get("pane") or {}).get("workspace_id")
        except JobError as error:
            raise JobError(f"cannot tell your Herdr workspace ({error}); pass --workspace ID") from None
        if not workspace:
            raise JobError("cannot tell your Herdr workspace (herdr pane get names none); pass --workspace ID")
        return str(workspace)

    def stray(self, workspace: str, name: str) -> str | None:
        rows = labeled(name)
        if not rows:
            return None
        pane = rows[0].get("pane_id")
        return (f"pane {pane} is labeled job-{name} but {core.PROG} has no record of it (left over or started by hand); "
                f"read it (herdr pane read {pane} --source recent) and close it yourself, then run again")

    def typed_line(self, runner: list[str]) -> str:
        env = {"MUX_JOB_HERDR": herdr_bin(), **self.runner_env()}
        return "exec env " + " ".join(shlex.quote(f"{key}={value}") for key, value in env.items()) + " " + \
            shlex.join(runner)

    def launch(self, name: str, token: str, workspace: str, cwd: Path, runner: list[str]) -> Record:
        # The runner reads the command from the record: only the runner is typed into the tab's shell.
        split = runner.index("--") if "--" in runner else len(runner)
        line = self.typed_line(runner[:split])
        created = herdr("tab", "create", "--workspace", workspace, "--label", f"job-{name}", "--cwd", str(cwd),
                        "--no-focus")
        pane = str((created.get("root_pane") or {}).get("pane_id") or "")
        tab = str((created.get("tab") or {}).get("tab_id") or "")
        if not pane:
            raise JobError("herdr tab create returned no pane")
        try:
            herdr("pane", "rename", pane, f"job-{name}")
            # The shell's PID is the pane's identity (pane IDs are reused): no PID, no job, as nothing could
            # ever prove the tab is this job's to close.
            pid = shell_pid(pane)
            if pid is None:
                raise JobError(f"herdr pane process-info names no shell for {pane}")
            herdr("pane", "run", pane, line)
        except JobError:
            with contextlib.suppress(JobError):
                herdr("pane", "close", pane)  # just created by this call: its ID is still the new tab's
            raise
        return {"workspace_id": workspace, "tab_id": tab, "pane_id": pane, "pane_pid": pid}

    def ids(self, data: Record) -> Record:
        return {key: data.get(key) for key in ("pane_id", "tab_id", "workspace_id")}

    def handle(self, data: Record) -> str | None:
        return data.get("pane_id")

    def is_open(self, data: Record) -> bool:
        return resolve(data) is not None

    def close(self, data: Record) -> None:
        with contextlib.suppress(JobError):
            pane = resolve(data)
            if pane:
                herdr("pane", "close", pane)

    def where(self, data: Record) -> str:
        return (f"tab job-{data.get('name')} (pane {data.get('pane_id')}, tab {data.get('tab_id')}, "
                f"workspace {data.get('workspace_id')})")

    def pane_open(self, pane: str) -> bool:
        return pane_info(pane) is not None

    def runner_ids(self) -> Record:
        pane = os.environ.get("HERDR_PANE_ID")
        return {"pane_id": pane, "pane_pid": os.getpid()} if pane else {}

    def own_pane(self, name: str) -> str | None:
        """The runner's pane, wherever herdr-layout moved it: the runner execs in the pane's shell, so the pane is
        the one labeled job-<name> whose shell PID is the runner's (the inherited HERDR_PANE_ID first)."""
        pane = os.environ.get("HERDR_PANE_ID") or (self.store.read_record(name) or {}).get("pane_id")
        return resolve({"name": name, "pane_pid": os.getpid(), "pane_id": pane}) if pane else None

    def report(self, name: str, state: str, msg: str = "") -> None:
        if state == "done":
            notify(f"Job {name} done", msg, "done")
        elif state == "error":
            notify(f"Job {name} failed", msg, "request")
        pane = self.own_pane(name)
        if not pane:
            return
        if state == "clear":
            herdr("pane", "report-metadata", pane, "--source", SOURCE, "--clear-title")
        else:
            # The message starts with the job's name; the title names its tab and drops the log hint.
            title = core.CONTROL.sub(" ", f"job-{msg.split('. Log:')[0]}").strip()[:160]
            herdr("pane", "report-metadata", pane, "--source", SOURCE, "--title", title)

    def close_own(self, data: Record) -> None:
        # Its own pane, verified as any close is (a moved pane has a new ID: the inherited one is gone).
        pane = self.own_pane(str(data.get("name")))
        if pane:
            herdr("pane", "close", pane)

    def notice(self, title: str, body: str) -> None:
        # Herdr's laneguard does not read the Rex lane guard's spool. The outcome's first and last lines only:
        # its output lines stay in the result file (`mux-job wait` prints it again).
        lines = [line for line in body.splitlines() if line.strip()]
        notify(title, " … ".join(dict.fromkeys([lines[0], lines[-1]])) if lines else "", "request")


def main(argv: list[str]) -> int:
    return JobCore(Herdr()).main(argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

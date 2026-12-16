"""Rex backend of mux-service: a persistent service in its own owned Rex window (docs/mux.md, "Rex service").

  mux-service start <name> --cwd DIR [--ready REGEX] [--timeout-s N] [--respawn SECONDS] [--workspace SESSION] [--machine M] -- <command>...
  mux-service restart <name> [--workspace SESSION] [--machine M]
  mux-service stop  <name>... [--machine M]
  mux-service list [--machine M]

The same commands, options and records as herdr-service, on Rex (a session is Herdr's workspace, a
window its tab, a block its pane). `start` defaults to the dedicated `"services"` session (created
unfocused and unique under a session lock with the service's window as its first, so no idle shell
window is left behind; a windowless or closed-by-hand `"services"` session is reused via `window new`
or recreated cleanly; works outside a Rex terminal without REX_BLOCK/REX_SESSION; pass `--workspace` /
`--session` to target another session). It opens window `svc-<name>` without taking focus, runs the
service there and, with --ready, waits for a matching output line (default 60 s). It refuses a name
whose block is still open, and a window labeled svc-<name> it has no record of, in any session. A service that does not
get ready exits 1 with its last output and stays up for you to inspect or stop; one that exits during
the wait is reported at once.

The window runs this module's runner (`run`) through your interactive login shell: it runs the
command, watches for the --ready line on every run, and with --respawn SECONDS runs it again after
each exit: SECONDS after a run that lasted MUX_SERVICE_FAST_S (60), else doubling from SECONDS up to
MUX_SERVICE_BACKOFF_MAX_S (300); it never gives up. Before each run it prints a header (start, run, cwd, command,
restart policy, stop command) and after each exit one line (exit code or signal, whether it runs again), all
carrying its token. A Ctrl-C typed by hand stops it for good. When it
ends, the runner execs your login shell, so the window stays open with the output on screen.

From a delegated lane (mux_shared.lane_caller), `start` records the lane (`lane`: its name, or "(unnamed)") and
the runner runs the command, and the login shell it execs afterwards, with that lane's markers
(mux_shared.service_lane_env: LOOMATIC_LANE, LOOMATIC_LANE_SERVICE). `restart` keeps the recorded lane (a lane
restarting it gives its own).

Notices: the runner reports the service's state with the program status protocol (OSC 7501), and
Rex's own Program Activity shows it and notifies: working while it starts, idle once up, error when
it goes down (once per transition: the first exit after it was up), done when it is back up (its
--ready line matched again on a new run, or, without --ready, the run lasted MUX_SERVICE_FAST_S),
idle when interrupted by hand, and the record is cleared on `stop`. On unexpected exit while the
terminal is still alive (crash, non-zero exit, or a respawning service going down), the runner also
emits an OSC 9 terminal notification right beside OSC 7501 so notices reach the user directly. A
block closed by hand takes the runner's terminal with it (the SIGHUP handler records `gone_at` and
makes a best-effort write only); closed-by-hand services are surfaced by `mux-service list`.

`restart` stops the service if its block is still open or its runner is still alive, then starts it again
with the recorded cwd, command, --ready, --timeout-s and --respawn; it targets the `"services"` session
(moving legacy services that ran in a caller's session into `"services"`), unless the service was pinned
with `--workspace`/`--session` or an override is passed to `restart`. If an explicitly pinned session no
longer exists, `restart` fails before stopping the service; pass `--workspace` with a current session.
`--workspace services` (the default label) is the unpinned default on `start` and `restart`.
`stop` marks the service as stopping (so its exit is quiet), sends Ctrl-C, waits up to MUX_SERVICE_STOP_S
(15) for the runner to end, then closes the block and verifies it is gone; it never marks the record stopped
while the recorded runner (identity-checked by PID and start time) is still alive or the block is not verified
gone. It keeps a stopped record with the launch specification, so `restart` starts it again and repeating
`stop` is harmless (`already stopped`). It only touches services `start` recorded. `start`, `stop` and
`restart` of one name run one at a time (another one at the same time is refused); every action checks the
name. `list` checks each recorded block on its own: running,
exited (code, time, shell idle), stopping, stopped, `gone (closed by hand at ...)` when `gone_at` was
recorded, `running, detached` when Rex no longer finds the block but its recorded runner (identity-checked
by PID and start time) still runs (the block left its session; `stop` then keeps the record and names the
runner's PID), or `gone`. Explicit block calls strip REX_BLOCK and REX_SESSION so services in other sessions
(or moved to another session) still inspect, tail, list and stop cleanly.

With --machine <label> (an enabled Rex host, `rex hosts`, through its first ssh:// endpoint) the whole command runs on
that host's mux-service over SSH (a login shell, so its own PATH, with MUX_BACKEND=rex): the window opens on the
host's Rex server, the records and the runner live there, --cwd is a path there, and its notices show on that
server. Every --machine is dropped from the forwarded command (no second hop); from a lane, `start` and
`restart` forward the lane as the hidden --lane-guard (its name only), which an older mux-service refuses. The
output and exit code are the remote command's; an unreachable host exits 255 with SSH's message.

The lifecycle and the runner are mux_service's, the same on every provider (mux_service.core.ServiceCore over
mux_rex.provider, mux_service.runner); this module is its Rex entry and the window's runner file.

Records: ${XDG_STATE_HOME:-~/.local/state}/mux-service/rex/<name>.json.
"""
from __future__ import annotations

import sys
from pathlib import Path

if __package__ in (None, ""):  # run as a file: the window's runner
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import mux_shared  # noqa: E402
from mux_rex import provider as rex_provider  # noqa: E402
from mux_service import core, runner  # noqa: E402
from mux_service.core import Record, ServiceError, runner_alive  # noqa: E402,F401  (for the tests)

PROG = "mux-service"
SELF = Path(__file__).resolve()
osc9 = mux_shared.osc9  # every OSC 9 notification is mux_shared's
ENTRY = core.Entry(
    prog=PROG, doc=__doc__ or "", runner=SELF, state_parts=("mux-service", "rex"), pretty=True,
    start_workspace_help="the Rex session to open the window in (default: services)",
    restart_workspace_help="start it in this Rex session instead of the default/recorded one",
    machine_help="a Rex host (rex hosts): run this command there", remote_backend=True)


def service_core() -> core.ServiceCore:
    """mux-service on the Rex provider (mux_rex.provider: a window per service, OSC 7501 status, OSC 9 notices)."""
    return core.ServiceCore(core.provider("rex"), ENTRY)


CORE = service_core()
read_record = CORE.store.read_record
write_record = CORE.store.write_record
respawn_delay = CORE.respawn_delay
state_of = CORE.state_of
tail = CORE.tail


def program_status(state: str, msg: str = "") -> str:
    """The runner's OSC 7501 report (the Rex provider's program status, app mux-service)."""
    return rex_provider.program_status(state, msg, runner.SOURCE.rsplit(":", 1)[-1])


def main(argv: list[str]) -> int:
    """The command line (mux_service.core.ServiceCore.main over the Rex provider)."""
    return CORE.main(argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

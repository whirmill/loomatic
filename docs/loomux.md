# Multiplexer-neutral commands

`lane`, `lane-heavy`, `loomux-service` and `loomux-job` choose a terminal multiplexer backend, Rex or
Herdr, and run the tool there. All four run in-process on both backends, through the backend's entry in the one
loomux binary; none has a Herdr name. Rex and Herdr are peers: inside a session that session decides, outside one the
machine's [backend choice](#backend-choice). `herdr-service` and `herdr-job` are no longer commands
([#334](https://github.com/whirmill/loomatic/issues/334)): they are the Herdr entries' internal names
(`loomux --as=herdr-service|herdr-job`, a runner's own line); their former links (v0.3.0, the compatibility release)
are no longer installed since v0.4.0 and the binary refuses both names ([Former command names](cleanup.md#former-command-names)).

| Neutral | Herdr backend | Rex backend |
|---|---|---|
| `lane` | the lane engine (`internal/lane`) in-process | the lane engine in-process too: [lane on Rex](orchestration.md#lane-on-rex) |
| `lane-heavy` | `internal/heavy` in-process; a waiter shows "heavy: queued" in its pane's sidebar, a holder "heavy: slot N/M" (#147); one badge per pane, shared by two `lane-heavy` side by side in it ([capability differences](#capability-differences)) | `internal/heavy` in-process too; a waiter or a holder shows its badge as an OSC 7501 child record on its block. One set of slots, and its waiters, for Herdr and Rex lanes; a waiter tries again as soon as a slot's record goes (a release removes it: `shared.FileWatcher`, kqueue on macOS, inotify on Linux, else a 0.25 s stat poll) and at least every 5 s (a holder killed by SIGKILL leaves no file event; every 2 s should the watch fail), the first live try winning; slots and waiters record their pane or block, lane (`LOOMATIC_LANE`, else the lane record naming that pane or block) and project ([heavy commands](orchestration.md#10-heavy-commands-and-background-work)) |
| `loomux-service` | the Herdr service entry in-process (`--as=herdr-service`) | the Rex service entry in-process: both thin entries over `internal/service` (`core.go`: the lifecycle; `runner.go`: the runner), on their provider |
| `loomux-job` | the Herdr job entry in-process (`--as=herdr-job`) | the Rex job entry in-process: both over `internal/job`, [loomux-job](#loomux-job) |
| `loomux backend [--json]` | which backend, and why (its source) | |
| `loomux backend set rex\|herdr` | this machine's choice, in `~/.config/loomux/config.toml` | |
| `loomux hosts [--json]` | the [machine registry](#machine-registry): every backend's saved machines, Rex hosts and Herdr machines | |
| `loomux notify on\|off\|status\|test` | the [root notifier](notify.md): forward a root session's questions to an ntfy server | |

A tool with no backend on Rex or Herdr would exit 69 there and say why (none today: the
[parity rule](#parity-between-rex-and-herdr)).

## Renamed from mux

The multiplexer layer was `mux` until [#310](https://github.com/whirmill/loomatic/issues/310) (the Go port's switchover):
its commands are now `loomux`, `loomux-job` and `loomux-service`, its variables `LOOMUX_*`, its configuration
`~/.config/loomux/` and its state `~/.local/state/loomux-*` (`loomux-job`, `loomux-service`, `loomux-notify`). v0.2.0,
its compatibility release, still read and installed the former names; since the release after it only the loomux
names work:

- `mux` and `mux-job` are no longer linked nor run: the loomux binary refuses them as any unknown name (exit 2).
  `mux-service`, which a v0.2.0 coordinator's `loomux-service --machine` runs on the machine it reaches, stayed a link
  one more release (v0.3.0) and is refused too since v0.4.0 ([cleanup](cleanup.md#former-command-names)): every machine
  a `--machine` call reaches is on v0.3.0 at least.
- A former `MUX_<NAME>` variable, a former configuration file (`~/.config/mux/config.toml`, `notify.toml`,
  `routing.toml`) and the former state directories `mux-job/`, `mux-service/` and `mux-notify/` are not read: a job
  or service recorded there is no longer listed, waited on or stopped. An overlay that names a `~/.config/mux/` file
  is refused.
- A call to another machine's `loomux-service` (`--machine`) runs `loomux-service` there (on Herdr too since v0.4.0,
  [Herdr backend](#herdr-backend)) with `LOOMUX_BACKEND` and `LOOMUX_SERVICE_MACHINE` only.
- Rex's Program Status source names (`loomatic:mux-job`, `loomatic:mux-service`) are unchanged, so a record a former
  runner wrote and one a loomux runner writes are the same program to Rex.

[cleanup.md](cleanup.md#loomux-switchover-310) lists what a home may still hold, to remove by hand.

## Parity between Rex and Herdr

**Rex and Herdr are peers in code, not in installs.** The rule:

- **Core orchestration moves in lockstep.** `lane` (start, send, wait, watch, read, result, checkpoints,
  close, prune, remote machines), `loomux-job`, `loomux-service`, `lane-heavy` and
  notifications behave the same on both backends. A change to one of
  them lands on both in the same change, kept honest by a shared core (`internal/lane`, `internal/job`,
  `internal/service`), one typed lane provider interface (`LaneBackend` in `internal/lane/backend.go`, which both lane
  backends, over a `RexProvider` and a `HerdrProvider`, implement: the compiler enforces it) and by
  tests that run against both fakes. The seams those tests use to run one scenario on either backend are
  `shared.Seams` and `shared.SeamEnv` (each tool's multiplexer CLI variables, pane variables and record
  directory per backend) and the dispatcher's `tools` (whether each tool has a Herdr backend; both backends' entries
  run in the launcher's process).
- **Backend-native extras are declared capabilities**, listed below with the reason. They are never emulated
  badly on the other backend; a command that needs one exits 69 on the backend without it and names the gap.
  The code reads the same table: `shared.Capability` (one per row, its `Flag` the Flag column),
  `shared.Capabilities` (which backend has each: the Rex and Herdr cells below begin with yes or no to match)
  and `shared.RequireCapability`, the exit-69 refusal. Today `loomux-service closed` (the hook a pane's state
  change runs, Herdr's laneguard plugin) needs `pane-state-hook`: on Rex it exits 69 naming the gap.
- **No backend is preferred.** Rex-first or Herdr-first wording, ordering or defaults are bugs. There is no
  built-in default backend (see [Backend choice](#backend-choice)).
- **One backend per machine.** Each machine installs and runs only the backend it
  chose; the other is an opt-in component, kept where a machine already has it (the development machines keep Herdr
  installed and stopped beside Rex for live smokes). The install's default selection brings the chosen backend's
  component and none when nothing chose one ([one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine));
  `installer/sync verify` probes only the backends a machine has. A profile may name its backend as the owner's
  selection (`access-only`: Rex only).

Known gaps against this rule are tracked in [#141](https://github.com/whirmill/loomatic/issues/141); they are bugs
to fix, not capabilities.

### Providers

Rex and Herdr are two providers of one interface, `provider.Provider` (`tools/loomux/internal/provider/provider.go`, a
Go interface): `rex.go`'s `RexProvider` and `herdr.go`'s `HerdrProvider` are thin adapters over the `rex` and `herdr`
CLIs. `loomux backend set` and `LOOMUX_BACKEND` choose the provider (the [backend choice](#backend-choice));
`provider.New` builds one for a tool's seam. Its primitives:

| Group | Primitives |
|---|---|
| identity | `own_ids` (this process's terminal), `own_workspace`, `resolve_workspace` (an ID or a unique label: its ID), `workspaces` (every workspace's ID and label), `server_id` (the server whose pane IDs these are: Rex's `host_id`, Herdr's session socket), `pane_instance` (the pane holding an ID now, never shared by a later pane given the same ID: the Rex block ID, a Herdr pane's shell PID and start time; none once gone) |
| panes | `open_pane` (a pane, on Rex a window, labeled, unfocused, running a command; a gone workspace is the `WORKSPACE_GONE` error), `open_workspace` (a new workspace, unfocused, whose one pane runs a command: `rex new`, or Herdr's workspace with its idle shell pane closed), `pane_busy` (a program, not the pane's shell, holds its foreground), `locate` (a recorded pane where it is now, a moved Herdr pane followed by its label and shell PID; none once gone), `pane_alive` (the ID only: never proof the pane is still the program's), `list_panes` (one workspace, or every one), `close_pane`, `describe` (its workspace's and its own label) |
| input and screen | `send_text`, `send_keys`, `capture` |
| agents | `agent_state`, `named_agent_state` (the agent called so, wherever its pane moved: Herdr; none on Rex, which names no agents), `events` (the event stream about some panes) |
| outputs | `notify` (a notification: Herdr's, its body's first and last lines cut at 400 characters unless `whole`, as the lane guard's and loomux-service's notices ask; or OSC 9 on Rex), `sidebar_status` (a program's status beside its pane: OSC 7501 on Rex, pane metadata on Herdr) |
| machines | `list_hosts` (the saved machines, as [`loomux hosts --json`](#backend-choice)'s host records: `backend`, `name`, `id`, `enabled`, `ssh_target`, `unusable`) |
| presentation | `where`, `read_hint` (a listed pane and how to read it), `agent_read_hint` (how to read a named agent, for a notice: `herdr [--machine M] agent read`, or `lane read` on Rex), `child_env` |

Each primitive's contract (arguments, return value, errors, timeouts, a gone pane, what "alive" means) is the
`Provider` interface's documentation in `provider.go`; every provider, the in-memory fake included, keeps it, and the
contract suite holds them to it. The capability query is `provider.Has` (and `provider.Require`, the exit-69 refusal)
over the table below. The generic logic of `loomux-job` (`internal/job/core.go`), `loomux-service`
(`internal/service/core.go`: the lifecycle; `runner.go`: the runner in the service's pane), `lane-heavy`'s
queued and slot badges, the notifier's terminal names and the lane guard (`internal/lane/guard.go`, the handler Herdr's pane-state
hook passes its events to: [lanes nobody waits on](orchestration.md#lane-on-herdr)) call only the
provider; the lane engine calls its `LaneBackend`, the `Provider` primitives and a lane's agents (look, submit, wait
for a state, open a lane, start its agent, close it, ...): its backends sit on the providers themselves
(`internal/lane/backend_rex.go`'s `RexBackend` over a `RexProvider`, `backend_herdr.go`'s `HerdrBackend` over a
`HerdrProvider`, on the lane's route), and the event streams are the providers' (`Provider.Events`; a stream's
failure carries the code `events_unavailable`, readable by `provider.CodeOf` whatever the tool's error).
Every tool is on the interface ([#211](https://github.com/whirmill/loomatic/issues/211)). A capability can change what the generic logic does, never
how: a job's end notifies with `--notify` where the provider shows a program's status by itself (`program-status`,
Rex), and always where it does not (Herdr); a service's runner reports its state as a program status where the
provider shows one (an OSC 9 notice beside a failure), and tells each transition as a notification where it does not. Tests: the provider contract suite
(`tools/loomux/internal/provider/contract_*_test.go`, one case per primitive and per capability over the Rex and
Herdr subprocess fakes, the cases every provider keeps alike over the in-memory fake too, and the lane provider's cases
over the lane backends and the fake; the capability table and the seams), the
generic suites in process against the in-memory fake provider (`tools/loomux/internal/fakes`: the job suites of
`internal/job`, whose end-to-end cases run the runner in panes of the running fake, the service suites of
`internal/service`, the lane guard's and the lane engine's in `internal/lane`: start, send, wait, watch, read, result,
status and close with the fake standing in for each backend), each provider's own suites (the Herdr provider's
pane-state hook plugin end to end, the Herdr service entry on the panes an older herdr-service started; the Rex lane engine's
`internal/lane/rex*_test.go`), and one live smoke per provider,
`installer/sync check check_provider_smoke.py --provider rex|herdr [--write]` (it builds this checkout's loomux with the
pinned Go and module cache, read-only, and runs its provider calls, `loomux --as=provider-smoke`; read-only without
`--write`; with it, that build's `loomux-job` and `loomux-service` in a scratch state directory; it never starts or stops a server;
`installer/sync verify --live` runs it with `--write` for each backend the home has, never under CI; bare `verify`
runs only Herdr's offline part, `check_herdr_runtime.py`, [Validation](bootstrap.md#validation)).

### Capability differences

Differences that come from the multiplexers themselves; closing them needs the multiplexer's vendor, or an
emulation that costs more than it gives.

| Capability | Flag | Rex | Herdr | Why, and what would close it |
|---|---|---|---|---|
| Status of any program in the sidebar (jobs, services, waits as child records) | `program-status` | yes: OSC 7501 Program Activity, root and child records, also in the iOS app | no: agents only; approximated with tab labels, pane metadata (`$activity`, `$waits`) and notifications; pane metadata is one per `--source`, not per record, so two `lane-heavy` side by side in one pane share its badge and the first to end clears it | Herdr shows lifecycle only for known agents: [upstream request](backlog.md#herdr-upstream-request-program-status-for-non-agent-panes) |
| A hook on a pane's state change (laneguard: a lane blocked or settled with no wait armed, a coordinator idle with unwatched lanes, a coordinator lane's for its own lanes too, a coordinator or service pane gone) | `pane-state-hook` | no: Rex runs no server hook on a block's state; the armed `lane wait`/`watch` or the coordinator's [event listener](orchestration.md#4-sending-waiting-and-watching) cover lanes (`lane start`, an uncovered `send --no-wait` and a wait or watch ending with lanes still working print one line naming `lane watch --mine`, #479), `loomux-service list` shows a service closed by hand (its runner records it); `loomux-service closed` exits 69 | yes: the `laneguard` plugin, on pane events | a Rex server hook; an emulating supervisor was retired |
| Timer-based checks: a stalled-lane notice, a fallback notice for an unhooked prompt | `timer-checks` | no | no: the plugin runs on pane events, with no timer | `lane wait`/`watch` (at their timeout), Pi's `lane_wait` bound and `lane read` still see a stalled lane, an [event listener](orchestration.md#4-sending-waiting-and-watching) does not; the harness hooks notify the user directly |
| Local interface on Linux | `linux-local-ui` | no: Rex on Linux is a server, driven from the macOS or iOS app or the CLI | yes: full terminal UI | product scope of Rex |
| Apps | `native-apps` | yes: native macOS app and iOS app | no: terminal UI (the Herdr desktop and mobile apps belong to herdr-core, a separate program) | product scope |
| agy's sign-in at `lane start` | `agent-blocked-kind` | yes: its status report says it is blocked on sign-in (kind `auth`): the start waits out agy's "Signing in..." and exits 3 with `login_required` when it stays signed out | no: agent status has no blocked kind: a signed-out agy ends the start as any startup dialog (exit 3, read it in full); whether `herdr agent start` waits out "Signing in..." is not verified on Herdr 0.9.5 | Herdr reporting why an agent is blocked; a screen-text emulation was rejected |

### Same result, different mechanism

Not gaps; listed so nobody "fixes" them:

- **Notifications:** Herdr in-app notifications (they reach SSH clients); Rex has no notification API, so
  notices are OSC 9 on the caller's terminal, which the Rex app forwards to iOS.
- **Pane and tab names:** Herdr's `autoname` plugin; Rex shows the terminal title natively and `lane start`
  labels lane windows.
- **`loomux-job run --notify`:** a no-op on Herdr, where jobs always notify.
- **A quota error at `lane start`:** Rex reads the harness's `error` report during the readiness wait (no
  readiness) and its error line on the screen it called ready; Herdr reads the first screen once after `herdr agent
  start`. On both, a quota or credit error of the harness rolls the start back and an auto walk goes on to the
  role's next route ([route chain](orchestration.md#route-chain-and-quota-markers)).
- **Session ids for `lane start --resume`:** Herdr records `agent_session` for all four harnesses; on Rex, Claude and
  Pi report a resume record and Codex and agy are captured by the lane session hook (`loomux --as=lane-session`).
- **App install:** both apps come from their vendors' Homebrew casks with `--adopt` (an app installed by hand
  is adopted, not reinstalled) and update themselves; the bootstrap never upgrades either. Rex.app
  (`rex-app`) comes with the `rex` component (a machine's backend) on macOS ([rex.md](rex.md#install)); the Herdr desktop
  app (`herdr-app`) with the optional `herdr-app` component, never the lanes' TUI (herdr-core on Linux is a manual
  step: [herdr.md](herdr.md#herdr-app-and-herdr-core)).
- **Agent skill and hooks:** both run from the bootstrap: `rex skill setup` from the `rex` component, and
  `herdr integration install <harness>` from the `herdr` component for each harness set up in the home whose
  integration is missing or outdated (`LOOMATIC_HERDR_AGENT_SETUP=0` skips it).
- **Internals:** event streams (`rex events` vs the Herdr socket), pane identity (Rex block ids are permanent;
  Herdr reuses short pane ids, so records also check label and shell PID). File events are no multiplexer capability:
  `lane wait`/`watch` watch a lane's files with `shared.FileWatcher` (kqueue on macOS, inotify on Linux; a watched
  directory changes with its entries, as `watch --mine` sees a lane directory made) on either backend, their ticks
  unchanged as backstops ([outcomes](orchestration.md#outcomes)).

## Backend choice

The first match wins:

1. `LOOMUX_BACKEND=rex` or `LOOMUX_BACKEND=herdr`. Any other value is an error (exit 2).
2. Inside a Herdr pane (`HERDR_ENV=1`): herdr. A Herdr pane wins over a Rex terminal, because Herdr
   started inside a Rex terminal inherits `REX_BLOCK`, while Rex starts its terminals from a login
   shell and never inherits `HERDR_ENV`.
3. Inside a Rex terminal (`REX_BLOCK`): rex.
4. `backend = "rex"` or `"herdr"` in `${XDG_CONFIG_HOME:-~/.config}/loomux/config.toml`: this machine's choice.
   The file is machine-local; set it with `loomux backend set rex|herdr` (an atomic write that keeps the file's
   other keys and comments), `installer/sync install --mux-backend rex|herdr` (or the interactive selector's `m`
   while nothing tells the machine one), or the [overlay](bootstrap.md#overlay-your-machine-local-files-from-a-repository-of-your-own)
   (`~/.config/loomux/config.toml` is an allowed target, checked for a valid `backend`). The bootstrap writes it
   only when asked, and its default selection installs that backend's component only
   ([one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine)). On Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI.

Nothing else: there is no built-in default backend, and
a machine installs only the backend it chose (the other is opt-in). With no choice (outside a session, no `LOOMUX_BACKEND`, no config):

- `loomux backend` prints `none (...)` and exits 0 (`--json`: `"backend": null`).
- Commands that create something exit 2 with the fix (`loomux backend set rex|herdr`, or `LOOMUX_BACKEND`) and run
  nothing: `lane start`, `lane reroute`, `loomux-job run`, `loomux-service start`, and any
  `--machine` (a Rex host and a Herdr machine are different lists).
- Commands keyed by existing records run on those records' backend. `lane` runs its engine with no backend of
  its own: a lane's start record names its backend, so `status` (its own-pane line then reads `own pane: unknown
  (no backend chosen ...)`), `read`, `result`, `send`, `wait`, `watch` and `close` work, and a lane name with no
  record exits 2. `loomux-job` (`wait`, `status`, `log`, `stop`, `clean`,
  `prune`) and `loomux-service` (`list`, `stop`, `restart`) look for the named records under
  `${XDG_STATE_HOME:-~/.local/state}/loomux-job/<backend>/`, `loomux-service/rex/` and `herdr-service/`. When the
  records do not decide (a name recorded under neither backend or both, names on different backends, a listing
  with records under both), the command exits 2 with the fix. A listing with nothing recorded answers empty.
- `--help` works: `lane --help` is the engine's own help, and the other tools name each backend's.

## Machine registry

`loomux hosts [--json] [--timeout SECONDS]` lists the saved machines of both backends: the Rex hosts (`rex hosts --json
--autostart=false --timeout=10s`) and the Herdr machines (`herdr machine list --json`). Each backend has one host
lister, its provider's `ListHosts` (`internal/provider/rex.go`, `herdr.go`); the dispatcher (`internal/dispatch`) runs both in
parallel, each bounded at `--timeout` (default 30 s, at most a day) and at 4 MiB of output. It never connects to a
machine and never starts a server, and it needs no [backend choice](#backend-choice): with none, `backend` is null and
both backends are still listed.
`forge-task finish` reads it for its [saved machines](#forge-task-and-the-saved-machines).

`--json` prints one document, schema 1 (a change that removes or retypes a key raises `schema`):

```json
{
  "schema": 1,
  "backend": "rex",
  "listings": {
    "rex": {"command": "rex hosts", "status": "listed", "error": null},
    "herdr": {"command": "herdr machine list", "status": "missing", "error": "herdr not found on PATH"}
  },
  "hosts": [
    {"backend": "rex", "name": "box3", "id": "host:01a2", "enabled": true, "ssh_target": "me@box3", "unusable": null},
    {"backend": "rex", "name": "tailnet", "id": null, "enabled": true, "ssh_target": null,
     "unusable": "no ssh:// endpoint to drive it over SSH (endpoints: tailnet.example)"}
  ]
}
```

- `"backend"`: this machine's backend as `loomux backend` picks it; null with no choice, or with an invalid one (a
  `LOOMUX_BACKEND` or `config.toml` value that is no backend: `loomux backend` reports it, `loomux hosts` warns on stderr).
- `"listings"`: one entry per backend, always both. `"command"` names the listing; `"status"` is `"listed"`,
  `"missing"` (its CLI is not installed, or the managed rex shim exits 127 without Rex.app) or `"failed"` (it exited
  non-zero, timed out, printed more than 4 MiB, no JSON or JSON of another shape, a literal `null` included; an
  empty output is no hosts); `"error"` says why when not listed.
- `"hosts"`: Rex hosts, then Herdr machines (a fixed order, not a preference), each backend's in its own order, never
  merged: a machine both backends saved appears twice. `"name"` is the backend's label (a Herdr row without one: its
  id, else its target); `"id"` the backend's own key (Rex's host id, the `herdr machine` id) or null; `"enabled"`
  false for a host disabled there (`enabled: false`, or `disabled: true` on a Rex host); `"ssh_target"` the SSH
  destination that drives it, or null with the reason in `"unusable"`: a Rex host is driven through its first usable
  `ssh://` endpoint, a Herdr machine through its target, and an option-like or blank target is never passed to ssh.
  Rex's `home` entry (the machine the list comes from) and a row marked `this_machine` are not listed. No key reports
  whether a machine is reachable: neither listing knows without connecting.

Exit status: 0; 1 when a listing failed; 69 when neither CLI is installed, or the chosen backend's is not. Each
missing or failed listing is one line on stderr, and `--json` prints the document whatever the status. Without
`--json`, one line per host (backend, name, SSH target or `-`, and why it is disabled or unusable).

Tests: `tools/loomux/internal/dispatch/hosts_test.go`; its consumer, `tools/forge/internal/forgetask/machinelist_test.go`.

### Lane placement

`lane start` reads the registry when this machine's `config.toml` has a `[placement]` table (#407): its weighted order
places review, ops and writer lanes on this machine or a saved one, each choice printed as one `PLACEMENT: <lane> on <machine>
(<why>); skipped ...` line and logged as a `place` row of the usage log; `--arch amd64|arm64` keeps only machines of
that architecture (native, never emulated), `--local` keeps the lane here and `--machine` always wins. A saved machine
labeled `local` (the table's name for this machine) refuses every start. Rex and Herdr place alike (the saved
machine's backend forwards the start). The rules: [placement](orchestration.md#placement).

The commands around a lane on another machine (#407), the same on Rex and Herdr; each one's rules are behind its link:

| Command | What it does |
|---|---|
| `lane put <lane> <file> [--name N]` | copies a local file (at most 1 MB) into the lane's directory on its machine and prints that path |
| `lane fetch <lane>` | brings the lane's branch into this machine's clone, fast-forward only ([results back](orchestration.md#results-back-and-left-behind-records)) |
| `lane cleanup <lane>` | removes the worktree a closed lane, or a start that failed there (#679), left on another machine, only when nothing would be lost; the branch stays ([left-behind records](orchestration.md#results-back-and-left-behind-records)); first, reconciles this machine's retained-checkout intents of the lane (#651), `--drop-intent ID` drops one after a check |
| `lane prune` | lists the left-behind records and never removes them ([lane directories](orchestration.md#lane-directories-and-prune)) |
| `lane locate <origin> [--machine M]` | finds a repository's clone by its normalized origin ([clones](orchestration.md#ssh-clones-and-memory)) |
| `lane clone <origin> --machine M` | makes the clone a saved machine lacks; `lane start` never clones ([clones](orchestration.md#ssh-clones-and-memory)) |
| `lane version [--machine M] [--json]` | the forwarding interface a machine's lane speaks and the features it gives ([forwarding interfaces](#forwarding-interfaces-and-lane-version)) |

`--machine` names a saved machine of the backend that runs the command; on `fetch` and `cleanup` it only picks among
several left-behind records. A start whose base origin lacks travels there as a `git bundle` over the same SSH channel
([forwarding](orchestration.md#forwarding)).
A lane that needs development `.env` files gets them from [`wt-env`](orchestration.md#development-env-files), never
from placement.

### Bound operations

A reroute's close and its brief's resend are bound to one instance of the lane (#651): its pane and start identity
(generation, else start time) and, for a lane on another machine, that machine. The close takes only the instance the
reroute read; the resend only the one its restart made, holding the lane's start/close claim from the check to the
submission; another instance of the name by then is refused and left alone. Ordinary `lane close` and `lane send` act
on whatever the name records when they run. A close or send forwarded to another machine already carries its
pointer's identity (`Expect`), checked there before the command runs; since #651 the target also checks it at the
point of the close and of the submission, so a replacement made between the two is left alone. No forwarding
interface was added for it (it stayed 4): a target older than #651 checks only before the command runs, so a reroute
against it is bound on this side (its pointer) and there only up to that first check. A reroute of a lane there
restarts on the pointer's exact target and reads the target's remote pause from its forwarded `status` trailer
(`paused`: null or the marker), which a target older than #651 does not send: such a reroute is refused until that
machine is synced. A panel seat's reroute there also reads the trailer's `interface`, refused below 5 before the close
(#686). Both backends behave alike: the binding is in the lane core, not in a provider.

### Forwarding interfaces and lane version

Each wire-visible change has its own interface constant (`tools/loomux/internal/lane/config.go`), and every message is
sent at the highest its content needs, never at the newest because it is the newest (#650): a start at 3, with a base
bundle or holders of its branch at 4 (`BundleInterface`, `HoldersInterface`), placement's probe at 4
(`ProbeInterface`), an `env-files` at 4 (`EnvFilesInterface`), a start carrying a review panel seat at 5
(`PanelSeatInterface`), a start carrying a role at 6 (`ClassInterface`, #649: its class a verb), every other command
at 2. `ForwardInterface()` (6) is the highest this machine implements; a target serves its own interface and every
older one down to each content's floor, and refuses a newer one before it reads the envelope. `lane version` prints
this machine's interface and features (`panel_seat` from 5, `class_verbs` from 6); with
`--machine M` it asks M over SSH with a read-only forwarded `status` at 2, so a machine one version behind answers
too, and trusts only a trailer bound to that request's nonce that refused nothing and exited 0 (`--json`: `machine`,
`interface`, `features`). It says nothing of the overlay or the Pi assets there.

The old peer of the forwarding tests is the lane installed from main, never this version's code with another number:
`tools/loomux/internal/lane/testdata/oldpeer/` holds the requests (`requests/`), what that lane answered
(`responses/`) and its provenance (`SOURCE`: the main commit and the binary's SHA-256), replayed by the tests' old-peer
fake with each request's nonce, start nonce and lane name rebound. When main's forwarding changes, regenerate them on
a workstation whose installed lane is that main (`installer/sync install` after the merge; `shasum -a 256
~/.local/bin/loomux` matches a `go build -trimpath -buildvcs=false ./tools/loomux/cmd/loomux` of the commit):
`tools/loomux/internal/lane/testdata/oldpeer/record.sh --commit <main commit> [LANE]` (LANE defaults to the `lane` on
PATH; needs `jq`), then commit `responses/` and `SOURCE`. It runs each request with `lane forwarded --interface N` in
an empty temporary home (no multiplexer, no SSH), and is never run in CI. `testdata/oldpeer5/` is a second old peer,
the lane of interface 5 before the class verbs (#649), recorded with `record.sh --commit <main commit> --dir
testdata/oldpeer5 [LANE]`; `oldpeer/requests/role-start-at-6.json` was added to the first from a `-trimpath
-buildvcs=false` build of its `SOURCE` commit, which answers the other requests byte for byte.

### forge-task and the saved machines

`forge-task finish` reads the saved machines afresh on every run through one list,
`tools/forge/internal/forgetask/machinelist.go` (in the installed forge-task, which the mux component does not
install), built from `loomux hosts --json --timeout` with this
machine's backend first (with none chosen, neither comes first):

- Rex hosts, driven over SSH through their first `ssh://` endpoint (`rex hosts add LABEL ssh://user@host`); a host with
  none is listed as skipped with its endpoints; the `home` entry is not listed. Herdr machines: the rows with a target.
- One entry per SSH target, as `ssh -G` resolves it without connecting: this machine's backend's entry wins and records
  the other source. Entries of the other backend name their source (`Machine  box2 (Rex host): …`); with no backend
  chosen every entry does.
- A missing CLI (or the rex shim's exit 127) lists nothing from that source; a failing or hung one (each bounded at
  `MACHINE_LIST_TIMEOUT_S`, default 30 s, both in parallel) is one line and the other is still listed. No usable
  registry (`loomux` missing, failing or hung, an exit other than 0, 1 or 69, output that is not schema-1 JSON or over
  16 MiB) is one `Machines skipped (...)` line. A host whose `ssh_target` is option-like, blank or has whitespace, or
  whose `enabled` is not a boolean, is skipped with the reason; disabled entries stay disabled.
- After its own fast-forward, finish asks each enabled machine in parallel over SSH (`ssh -o BatchMode=yes -o
  ConnectTimeout=5 <target> zsh -lc …`, on its own connection) for its checkouts of the repository (by normalized
  origin, under that machine's `$SOURCES_ROOT` at the origin's depth, `*/*` for `host/owner/repo` and `*/*/*` for a
  GitLab subgroup's `host/group/subgroup/repo`, walked as the clone locator walks it (never a checkout, a hidden
  directory or a link on the way; #443), and at the coordinator checkout's path; paths are never mapped),
  runs `git-ff-default` on them (a checkout in use there is skipped) and prints one `Machine  <label>: …` line each,
  skipped with the reason when the machine is disabled, unreachable, or has no checkout or `git-ff-default`. It never
  fails the finish; no saved machine prints nothing. The `[post_merge]` command runs on the same machines.
- The remote post-merge watchdog (#307) is that machine's own forge-task (the git component installs
  `~/.local/bin/forge-task` beside `git-ff-default` on every full machine): finish sends only the command line
  `forge-task __post-merge-watchdog --protocol 1 '<payload>'` (a hidden subcommand, not in the help) with a JSON payload
  of at most 64 KiB (the merge commit, the checkouts, the command, its timeout and the SIGTERM grace), never a program.
  The launcher starts the watchdog in a session of its own (it survives an SSH drop) and prints its one status line;
  the watchdog runs the command under `zsh -f -c` in the first checkout at the merge, in the process group of an
  anchor it never reaps before the last signal, its output only in `~/.cache/forge-task/post-merge-<sha12>.log` (mode
  0600), and at the monotonic deadline sends the group SIGTERM, then SIGKILL after the grace, confirming the stop
  with `ps`. A machine without forge-task (exit 127) or with one lacking the subcommand (exit 2) runs nothing:
  its line says `post-merge not run (forge-task not installed there | forge-task there has no watchdog: an explicit
  install of the git component there installs it)` (#311: the legacy Python watchdog is gone); a target that does not speak the protocol is
  `post-merge skipped (target forge-task does not speak watchdog protocol 1; ...)`. Code and protocol:
  `tools/forge/internal/forgetask/watchdog.go`.
- `--machine` names a saved machine of the backend that runs the command: a Herdr machine for `lane start --machine` and
  `loomux-service --machine` on Herdr, a Rex host on Rex.

## Herdr backend

`loomux-job` and `loomux-service` on Herdr run the binary's Herdr entry (`herdr-job`, `herdr-service`) in the same
process, as they run the Rex one, with arguments, stdin, stdout, environment and exit status unchanged: no
environment name is mapped and no `herdr-*` command is looked up on PATH ([#334](https://github.com/whirmill/loomatic/issues/334)).
Each setting has one neutral name on both backends, which the Herdr entries read themselves: `LOOMUX_SERVICE_*`
(the service entry, including `LOOMUX_SERVICE_MACHINE`), `LOOMUX_JOB_*` and `LOOMUX_JOB_HERDR` (the job entry), and
`LANE_CALL_S`/`LOOMUX_CALL_S` (the call bound, [lane settings](orchestration.md#lane-settings)). Herdr's own variables (`HERDR_ENV`, `HERDR_PANE_ID`,
`HERDR_SOCKET_PATH`, `HERDR_PLUGIN_*`) keep their names.

The Herdr service entry is named `loomux-service` (its usage line, the runner's stop and restart hints, `list` and its
notifications), and `loomux-service --machine` on Herdr runs `loomux-service` on that machine with
`LOOMUX_BACKEND=herdr`, which routes it to the Herdr entry there (a v0.3.0 machine's too). A v0.3.0 coordinator sends
`herdr-service`, which v0.4.0 refuses: every coordinator whose `--machine` reaches a v0.4.0 machine is on v0.4.0. A pane an
older `herdr-service` started (before v0.1.0) typed `herdr-service run`, `exited` and `shell` by name: those hooks are
gone with the name, so restart it (`loomux-service restart <name>`; [Former command names](cleanup.md#former-command-names)
lists them).

### Lane settings

The `LANE_<X>` settings (one name on both backends, read by `lane` and `loomux-job` on either backend themselves) and
lane-heavy's three are in [orchestration.md](orchestration.md#lane-settings).

## Rex backend

Each tool's Rex side is in the loomux binary (`tools/loomux/internal/entries` for the job and service runners, over
`internal/job` and `internal/service` with the Rex provider). It uses the neutral environment names and talks to Rex
through the `rex` CLI ([Rex](rex.md)).

## Rex service

`loomux-service` on Rex has the commands, options and record semantics of `loomux-service` on Herdr
([Herdr](herdr.md#persistent-services)): `start`, `restart`, `stop` and `list`, with `--cwd`, `--ready`, `--timeout-s`,
`--respawn` and `--workspace`. A Rex session is Herdr's workspace, a window its tab, a block its pane. With no backend
chosen, `start` exits 2 with the `loomux backend set` hint; `list`, `stop` and `restart` follow the backend holding the
named records ([backend choice](#backend-choice)).

```sh
loomux-service start web --cwd ~/code/app --ready 'Listening on' --respawn 5 -- npm run dev
loomux-service list
loomux-service restart web
loomux-service stop web
```

- **Placement.** `start` defaults to the dedicated `"services"` session (created unfocused and unique under a lock; the
  first service opens it with `rex new services --window svc-<name>`, so no idle window is left; found with `rex ls`, so
  it works outside a Rex terminal, over plain SSH). `--workspace SESSION` (or `--session`) pins a service elsewhere;
  `--workspace services` is the unpinned default. `restart` moves an unpinned service into `"services"`. `loomux-service`
  on Herdr matches this default with a `"services"` workspace. `loomux-job` stays in the caller's session.
- **From a lane.** A service started from a lane records it, and the runner runs its command (and the shell after it)
  with the lane's markers (`LOOMATIC_LANE`, `LOOMATIC_LANE_SERVICE`); `restart` keeps the recorded lane.
- **Start.** The window runs the runner (`loomux --as=rex-service`) through your interactive login shell (the PATH of an
  interactive shell). A `--cwd` that is not a directory is refused (Rex would start in your home). `--ready` waits for
  the regex on the service's own output after the run's marker; a service that does not get ready exits 1 with its last
  output and stays up, and one that exits or whose window closes meanwhile is reported at once. A name whose block is
  open, or a `svc-<name>` window without a record in any session, is refused. Until a new start succeeds, `restart` and
  `stop` keep the previous record's spec (`retry_spec`).
- **Respawn.** With `--respawn SECONDS` the runner runs the command again after each exit: SECONDS after a run that
  lasted `LOOMUX_SERVICE_FAST_S` (60), else doubling up to `LOOMUX_SERVICE_BACKOFF_MAX_S` (300), never giving up. A Ctrl-C in
  the window stops it for good; when it ends for good the runner execs your login shell, so the output stays on screen
  ("exited, shell idle"). Before each run it prints a header (start time, run number, cwd, command, restart policy, stop
  command) and after each exit one line (the code, with the signal's name for 128 + N, and whether it runs again), all
  carrying the runner's token, so readiness never matches them (`ServiceCore.header`, `exit_text`; the same on Herdr).
- **Notices** come from Rex: the runner reports the service's state with OSC 7501 (`app=loomux-service`) on transitions
  only, plus an OSC 9 notification on an unexpected exit:

  | Event | Report |
  |---|---|
  | starting, until ready (or `LOOMUX_SERVICE_FAST_S` alive without `--ready`) | `working` |
  | up the first time | `idle` |
  | down: the first exit after it was up | `error` (+ OSC 9), `done` for a clean exit 0 without `--respawn` |
  | back up | `done` |
  | interrupted by hand (Ctrl-C) | `idle` |
  | window closed by hand while running | `gone_at` recorded (best effort), shown by `list` |
  | `stop` | `clear`, otherwise quiet |

  Whether a report shows on a tab or as a notification is Rex's Program Activity setting, never changed here.
- **Stop** reads the record first (no Rex call for one already closed or stopped), marks the service stopping (its exit
  stays quiet), sends Ctrl-C, waits up to `LOOMUX_SERVICE_STOP_S` (15) for the runner, then closes the block. It keeps a
  stopped record: `list` says `stopped` with the restart command, a second `stop` says `already stopped`. `start`,
  `stop` and `restart` of one name run one at a time (a second is refused), and names are lowercase kebab.
- **List** checks each block: running, down with the respawn countdown, exited (code, time, shell idle, interrupted),
  stopping, stopped, `gone (closed by hand at ...)`, `running, detached` (its block left the session but its runner,
  by PID and start time, still runs: end it first) or `gone`.
- **Records:** `${XDG_STATE_HOME:-~/.local/state}/loomux-service/rex/<name>.json` (Herdr's are in `herdr-service/`); a
  block keeps its ID when it moves, so the record follows it. Knobs are `LOOMUX_SERVICE_*`, one name on both backends,
  passed to the window; `LOOMUX_SERVICE_REX` names the `rex` CLI. Every `rex` call runs with `--autostart=false`.
- **`--machine HOST`** (a Rex host with an `ssh://` endpoint) runs the whole command on that host's `loomux-service` over
  SSH (`LOOMUX_BACKEND=rex`): window, records and runner live there and `--cwd` is a path there. `--machine` is dropped
  from what is forwarded (no second hop); from a lane, the lane's name goes along. An unreachable host exits 255.

Not on Rex, by design: a window closed by hand is only recorded by its runner's SIGHUP handler (Rex has no server hook
to tell it later); `loomux-service closed` exits 69 on Rex, naming the missing pane-state hook.

## loomux-job

`loomux-job` runs a one-shot background job (a build, a full test suite, a benchmark, a CI watch, a download: anything
over about 30 s to work beside) in its own Rex window or Herdr tab, and tells you when it ends. A persistent server
stays a [service](#rex-service), a database stays in Docker, a short command stays in the foreground. Both backends share
one core (`internal/job`: CLI, records, runner, waits, result file, stop rules); a backend (its entry,
`loomux --as=rex-job` or `--as=herdr-job`) says where the job runs and how it is shown. This section describes Rex; [on Herdr](#loomux-job-on-herdr)
lists what differs. With no backend chosen, `run` exits 2 with the `loomux backend set` hint; the other commands follow the
backend holding the named records.

```sh
loomux-job run tests --cwd ~/code/app -- lane-heavy pnpm test   # returns at once: log and result paths
loomux-job wait tests --foreground                              # blocks; see the per-harness table below
loomux-job status [tests] [--json]
loomux-job log tests --lines 80
loomux-job stop tests
loomux-job clean [tests] [--keep-files]
loomux-job prune [--dry-run]
```

- **`run <name> [--cwd DIR] [--keep-open] [--notify] [--workspace SESSION] -- <command>...`** opens window `job-<name>`
  in your session (`$REX_BLOCK`'s, else `--workspace`) without focus, runs the runner through your interactive login
  shell (it reads the command from the job's record: no arguments in a process listing) and returns the log and result
  paths. Names are lowercase kebab, at most 28 characters. A running name is refused; a finished one is replaced, except
  one owned by another lane still open (its evidence: `run` names the lane and suggests `tests-2`). A `job-<name>` window
  with no record is refused.
- **Owners.** Each record keeps, from the environment, its owner lane (`LOOMATIC_LANE`), generation
  (`LOOMATIC_LANE_GENERATION`) and pane (`REX_BLOCK`; on Herdr `HERDR_PANE_ID`). A lane is open while this machine holds
  its start record. A job with an owner lane runs with that lane's markers (`LOOMATIC_LANE`, `LOOMATIC_LANE_SERVICE`),
  also in the `--keep-open` shell. A job takes no lane budget.
- **Jobs and lanes.** A lane's jobs are not tied to it: `lane close` lists its running jobs (by owner lane and
  generation), each with `LOOMUX_BACKEND=<backend> loomux-job stop <name>`, and leaves them. A running job whose cwd is or lies
  in a worktree keeps it from another writer (`lane start --wt-branch` refuses, without it warns; forwarded starts alike)
  and from `forge-task finish`'s removal, whoever owns the job. Both fail closed: a `loomux-job status` that fails or
  answers garbage refuses a `--wt-branch` start and stops finish with the worktree kept (finish goes on when loomux-job or a
  backend's tool is not installed, exit 127).
- **The runner** gives the command its own process group, `/dev/null` as stdin (unattended: a prompt gets end of input)
  and a pseudo-terminal of its own for stdout and stderr (colors and line buffering as in a shell), sized and resized
  like the window; without one it falls back to a pipe. It copies the output to the window unchanged and to `<name>.log`
  as plain lines (escape sequences removed, CRLF made LF, a carriage return starting its line over; an unfinished line
  written after a second). It sets `PAGER=cat` and `GIT_PAGER=cat` and no color variable (your shell's `NO_COLOR`
  reaches the command; one set only by the caller does not).
- **The result.** At the end it writes `<name>.result`: exit code, duration, start and end, cwd, log path, the last 20
  output lines and a last line `RESULT: done` (exit 0) or `RESULT: BLOCKED exit N` (`stop` is `exit 143`, a window
  closed by hand `exit 129`, a missing program `exit 127`; a stopped or hung-up job that exited 0 is `RESULT: BLOCKED
  stopped (exit 0)` or `gone (exit 0)`). Once the direct child exits, the output is drained for at most a second, then
  its terminal closes and the group gets SIGHUP. The window then closes by itself (a failed job's after its report);
  `--keep-open` execs your login shell there until `clean`.
- **Identity.** The record keeps the runner's PID with its start time (`runner_started`): a PID that is gone or reused
  makes the job `gone`, so `stop` never signals a stranger's group.
- **Notices** come from Rex: OSC 7501 (`app=loomux-job`), `working`, then `done` on exit 0 or `error`, `clear` on `stop`;
  with `--notify` finish and failure also send OSC 9. That is the provider's `program-status` capability: without it a
  job's end always notifies. Titles name only the window and the program plus one allowlisted subcommand (wrappers such
  as `env`, `lane-heavy`, `nice`, `timeout` looked through), never other arguments.
- **`wait <name>... [--timeout-min N] [--foreground | --thread ID]`** ends at the first job to finish (others finishing
  within a second are reported too) or at the timeout (default 60 min), printing each finished job's result and a
  `Still running:` line. It watches the state files (`shared.FileWatcher`: kqueue on macOS, inotify on Linux, else a 0.25 s
  stat poll, `LOOMUX_JOB_WAIT_STAT_POLL=1` forces it; a 5 s backstop) and spawns no process. Its modes are `lane wait`'s:
  `--foreground` is implied in Claude Code; without it the wait detaches and wakes the Codex thread with `codex queue`
  (a failure is a notice and a line in `wait.log`); `... &` in a compound command is refused. Exit 0 once an outcome is
  printed, 1 on a refusal or an unknown job, 2 on usage. Two waits on one job do not replace each other.
- **`status`** lists every job (or the named ones): running, done, failed, stopped or gone, exit code, duration, window,
  and owner (the lane, else the pane, tagged `(closed)` or `(pane gone)`); `--json` adds paths, block, window, session
  and the owner fields. `log` prints the last `--lines` (default 80; 0 all, rotated part first).
- **`stop`** checks the record first, marks the job stopping, sends SIGTERM to its process tree, SIGKILL after
  `LOOMUX_JOB_STOP_S` (10) to any process left, waits up to `LOOMUX_JOB_KILL_S` (5) for them, closes the window and waits
  up to `LOOMUX_JOB_STOP_RECORD_S` (3) for the runner's record (#599). The tree is the job's process group and every
  process descended from one of its processes, those that moved to a group or session of their own included (`go
  test`'s test binaries under `lane-heavy`, a test's foreground wait that took a group of its own, a fixture in a session
  of its own), and the members of their groups: one `ps -A` before the first signal, then at each poll, so a process the
  TERM orphans stays known. Each is known by its start time (within the 2 s a runner's identity allows), so a reused PID
  is never signalled; PIDs 1 and below, the caller, its group, the runner and every group the runner was seen in are never
  part of it, and a recorded `job_pgid` that is not a number above 1 or is the caller's own group is never signalled.
  Once a table shows the job's group empty, that group number is neither taken in nor signalled again, whoever reuses
  it. It fails closed: a `ps` that fails, or whose table lacks the caller, counts as no answer, never as an empty tree,
  and the next poll tries again; a process still running after the SIGKILL's wait, or one it could not confirm gone, is
  named, and the stop exits 1. Out of reach, on macOS and Linux alike, on Rex and Herdr alike (the stop is the shared core's): a process
  the job left behind before the stop, outside its group, whose parent had ended, init or launchd adopting it (a
  daemon: `ssh -f`, a double fork; run servers as services); and the remote side of a command run through `ssh`. The stop
  ends the local `ssh` only: the remote command gets no signal and goes on until it writes to the closed connection (a
  `go test` that prints at its end runs to its end; with `ssh -t` the remote terminal's hangup reaches only the remote
  shell and its foreground group, not a test binary in a group or session of its own). `loomux-job` cannot see another
  machine's processes nor tell what a remote command started, and rewriting your `ssh` command would change how it
  runs, so this stays a documented limit: run a long remote command as that machine's own job (`loomux-job run` there,
  `--workspace` outside its multiplexer's terminals) and stop it there, `ssh HOST loomux-job stop NAME`. **`clean`** closes finished jobs' windows and removes their files (`--keep-files`: windows
  only); inside a lane a bare `clean` touches only that lane's jobs.
- **Expiry:** `prune [--dry-run]` removes done jobs ended over 24 h ago (`LOOMUX_JOB_PRUNE_DONE_H`) and the others over 7
  days (`LOOMUX_JOB_PRUNE_FAILED_D`), then the oldest finished ones while the records exceed 100
  (`LOOMUX_JOB_PRUNE_MAX_JOBS`) or 1 GiB (`LOOMUX_JOB_PRUNE_MAX_BYTES`); never a running job, an open `--keep-open` window or
  one it cannot check. `run` and `clean` prune at most once an hour (`.pruned`; `LOOMUX_JOB_AUTO_PRUNE=0` turns it off).
- **State:** `${XDG_STATE_HOME:-~/.local/state}/loomux-job/rex/` (0700): `<name>.json`, `<name>.log`, `<name>.result`
  (0600). The log is capped at `LOOMUX_JOB_LOG_MAX_BYTES` (64 MiB) in two halves (`<name>.log.1`). `LOOMUX_JOB_REX` names the
  `rex` CLI; `run` passes `XDG_STATE_HOME` and the `LOOMUX_JOB_*` knobs set to the window. Every `rex` call runs with
  `--autostart=false`.

Per harness: start the job with a plain shell call, then wait so that the harness keeps working and wakes on the
outcome.

| Harness | Wait | How the outcome arrives |
|---|---|---|
| Claude Code | `loomux-job wait <name>` as a `run_in_background` Bash command (`--foreground` is implied) | the background command's exit notifies the session, mid-turn or idle, with the printed result |
| Pi | the `job_wait` tool (`{"jobs": ["<name>"]}`, [loomatic-core](pi-harness.md)) | a steer at the next tool boundary while Pi works, a new turn when idle; the turn does not end |
| Codex (shared app-server) | `loomux-job wait <name>` (detaches; `--thread`, default `CODEX_THREAD_ID`) | `codex queue` wakes the thread |
| Codex (embedded, `--no-daemon`, lanes) | `loomux-job wait <name> --foreground`, polled with long `write_stdin` waits | the command's output when it exits (`codex queue` cannot reach an embedded Codex) |
| Antigravity | `run_command` `loomux-job wait <name> --foreground` with `WaitMsBeforeAsync` 500 | agy moves it to the background and wakes the agent with its output |
| A shell | `loomux-job wait <name> --foreground`, or nothing | the output; Rex's Program Activity (Herdr: a notification) tells `done` or `error` either way |

Tests: `tools/loomux/internal/job`'s, for every provider, in process against the in-memory fake and end to end over the
running fake of `tools/loomux/internal/fakes`; the shared watcher's cases in `internal/shared/watch_test.go`; Rex's and
Herdr's own forms in the provider contract suite.

### Background launches

Inside Rex or Herdr the launch is `loomux-job run` (one-shot work) or `loomux-service start` (servers and watchers);
a harness's own background mode only hosts the waits above and lane waits (`lane wait|watch|send`; [who waits, per harness](orchestration.md#4-sending-waiting-and-watching)). A harness
background launch has no pane, no notification and no `loomux-job status`/`logs`, and dies with the session. Only
explicit background intent is judged, never a command's likely duration: the classifier of long commands was retired
in [#159](https://github.com/whirmill/loomatic/issues/159).

| Harness | Guard against a background launch | Why |
|---|---|---|
| Claude Code | `loomux --as=bg-guard`, a `PreToolUse` hook on `^Bash$` in `~/.claude/settings.json` (claude component) | `run_in_background` is an explicit flag: the hook denies it unless the command is one allowed wait. The hook matches only `^Bash$`, so `permissions.deny` also denies `Monitor` ([lean tools](claude-code.md#lean-tools)) |
| Codex | none (in a lane, the [lane guard](#the-lane-guard) refuses a shell `&`) | no explicit background flag (`unified_exec` yields on its own) |
| Antigravity | none (in a lane, the [lane guard](#the-lane-guard) refuses a shell `&`) | agy 1.5.28's hooks docs (`builtin/skills/agy-customizations/docs/hooks.md`) show `PreToolUse`'s `toolCall.args` with `CommandLine` only, not `IsDaemon` or `WaitMsBeforeAsync`; a live check needs a signed-in agy and a model run, not done. With those fields confirmed, the same deterministic guard can follow, never a heuristic |
| Pi | none needed (in a lane, the [lane guard](#the-lane-guard) refuses a shell `&`) | Pi's `bash` has no background mode: `job_run` launches, `job_wait` is its wait; a coordinator's lanes reach it through its [listener](pi-harness.md), `lane_wait` waits where that follows none |

`bg-guard` (`tools/loomux/internal/bgguard`) runs only with `REX_BLOCK` set or `HERDR_ENV=1`, lanes included. It
first denies a non-interactive harness run, foreground or background ([below](#non-interactive-harness-runs)); then it denies
a Bash call with `tool_input.run_in_background` true unless the command is `lane wait|watch`, `lane send` without a
`--no-wait` flag (as `internal/cli` reads it: `--no-w` up to `--no-wait`; the shorter `--n`, `--no` and `--no-` are
ambiguous there, exit 2, and denied too; the prompt text may mention the flag), or `loomux-job wait`. The command word is matched by its base name, after leading `VAR=value` assignments, `env` wrappers (`-i`,
`-u NAME`) and one optional `cd [-L|-P]... [--] [<dir>] &&`. The wait may pipe (`|`, `|&`) only to plain stdin
filters, which open, follow or write no file and run nothing: `tail` or `head` with only counts (`-N`, `-n`, `-c`,
`--lines`, `--bytes`; never `-f`, `-F`, `--follow` or `--pid`), a bare `cat`, or `cut` with only `-c`/`-f` lists and
`-d`; none takes a file operand or a redirection (`| tail -5 >/tmp/last` and `| tail -5 </dev/null` are denied). The
wait itself may redirect only with `2>&1` (any other `<` or `>`, an IO number or zsh's `<m-n>` range glob makes it no plain wait). Comment and blank lines and a line break after
`&&` or `|` are layout. Any other chaining (`&&`, `||`, `;`, `&`, a newline between two commands), any other pipe or a
here-document or here-string is not an allowed wait.

The guard models no shell expansion: a wait must be a plain command line, every word one it reads with certainty in
Bash and zsh alike. Unquoted text holds only letters, digits and `_./:=,@%+-`, a `~` that starts a word, blanks,
newlines as layout, comments (a `#` that starts a word, to the line's end) and the operators and redirections above.
`'...'` holds anything, newlines included (a multi-line prompt; nothing in single quotes is special in either shell,
so the closing quote is the next `'` and a newline there separates nothing). `"..."` holds anything but `$`, a
backtick, `\` and `!`. Any `$`, `\`, backtick, `{`, `}`, `[`, `]`, `*`, `?`, `(`, `)`, `!` or other byte outside single
quotes is not a wait, so `$'...'` and `$"..."` are not decoded, `\<newline>` does not continue a line and `${X}`,
`$[...]`, brace expansion and globs never reach a wait. A mid-word `#` or `~` is denied too: zsh's `EXTENDED_GLOB`
reads them as glob operators. A word with a quote before its first `=` (`'X=1' lane wait x`) is a command name, not an assignment, and a lone `-` ends `env`'s options (GNU env's rule).
This replaces an earlier lexer that modelled Bash's quoting and expansions, which the reviews of #345 kept
desynchronizing (`$$'...'`, `\<newline>` inside two-byte constructs, nested quotes in `"${X:-"..."}"`).

The denial (Claude Code's `permissionDecision: deny`, exit 0) names `loomux-job run <name> -- <command>`, then
`loomux-job wait <name>` in the background, `loomux-service start`, the filters a wait may pipe to and the plain
command line rule. It fails open: malformed input or an internal error is a diagnostic on stderr and exit 0, never
exit 2. Its hook command is a POSIX `sh`
prefilter that returns without spawning `loomux` when `LOOMUX_BG_GUARD=0` (the user's switch, in Claude Code's own
environment), outside Rex and Herdr, without the binary, or when the payload neither asks for a background run nor
names a harness as a word: `codex`, `claude`, `agy` or `pi` after a character that is no letter, digit, `_`, `.` or `-`
(or a JSON `\n`/`\t`) and before a blank, a quote, a backslash (a JSON escape) or a redirection; a `.claude/` path,
`my-api` or `claude-tools` does not count, nor a name the shell assembles (`c\odex`, `co''dex`, `$H`), which is left to
the contract. A future Claude Code that renames `run_in_background` makes the
background check a silent no-op: check the field on a pin bump.

#### The lane guard

In a delegated lane the same entry is also the lane guard ([#478](https://github.com/whirmill/loomatic/issues/478),
owner decision 2026-12-24; [principle 2](principles.md#2-lean-tools-shell-first-nothing-extra-plain-clis)), for every
harness the routing table uses: Claude Code through the `bg-guard` hook line above (`loomux --as=bg-guard`), Codex
through a PreToolUse hook in `~/.codex/hooks.json` (orchestration component; `--as=bg-guard codex`), Antigravity
through the `loomatic-lane-guard` PreToolUse group on `run_command` (`--as=bg-guard agy`), and Pi through
loomatic-core's `lane-guard.ts` (`--as=bg-guard pi`, for `bash` and `job_run`). Each hook returns at once outside a lane
(no `LOOMATIC_LANE` or `LOOMATIC_LANE_GENERATION`), with `LOOMUX_BG_GUARD=0`, or for a payload with neither `git` nor
`&`; otherwise loomux reads the shell command with the headless check's reader (simple commands, the nested ones in
`$(...)`, backticks, subshells, `sh -c` strings, `eval` and `xargs` included, here-document bodies skipped as data; the
same wrappers), in a stricter mode the root's headless check does not use: a backslash-newline is a line
continuation, a shell's clustered `-o`/`-O` (`bash -euo pipefail -c ...`) takes its option's name, and `<<` inside
`((...))` is a shift. It refuses:

| Form (`lane brief --git-grant`) | Refused |
|---|---|
| `reset-hard` | `git reset --hard` |
| `discard` | `git checkout --` (a path form), `git checkout <tree-ish> <path>...` (two operands without `-b`, `-B` or `--orphan`), `git checkout -f|--force|.|./|:/|--ours|--theirs|-2|-3`, `git restore` without `--staged` or with `--worktree`, `git switch -f|--discard-changes` |
| `clean` | `git clean -f|--force` (not with `-n`/`--dry-run`) |
| `stash-drop` | `git stash drop`, `git stash clear` |
| `branch-delete` | `git branch -D`, `--delete --force` (`-df`) |
| `force-push` | `git push --force|-f|--force-with-lease|--mirror`, a `+refspec` |
| none | a backgrounding `&` (not `&&`, `|&`, `&>`, `>&N`, `;&`, quoted, in a here-document or in `((...))`/`$((...))`) |

A form passes only when the lane's start record (`<state dir>/<lane>/.meta/lane.json`, by `LOOMATIC_LANE`) lists it
in `git_grant`, which `lane brief --git-grant <form>` writes (an empty list without one; a forwarded lane's brief
writes it there; a restart or reroute drops it). Only a root coordinator, or a coordinator lane for a lane it started
(the target's record names it as `parent`), may give a grant: `lane brief` refuses a worker lane (or a caller with any
lane marker but no name), a lane granting itself and a coordinator lane granting a lane it did not start, before it
writes or forwards anything. The refusal tells the lane to ask its coordinator, never to brief itself. It fails closed
in a lane: no lane name, no readable record, a record whose `generation` is not `LOOMATIC_LANE_GENERATION` (either one
missing included), no `git_grant` or a malformed one refuses the form; so does a payload it cannot read (a JSON `null`
where a string or an object belongs included), nesting past its depth, an internal error or, in the hook, a missing
loomux binary or one that exits non-zero (Antigravity's hook also denies an empty answer, so it always answers; for
Claude Code and Codex an empty answer with exit 0 is loomux's allow). A root session is never judged by it, and Claude
Code's root checks are unchanged (in a lane they run after it). The git options are read as git reads them (global
options before the subcommand, long options by unique prefix, short clusters); a word holding an expansion is read as
written, so `git push $FLAGS`, an alias, a script, `sudo git` or a git the shell assembles passes: friction against
mistakes, never a security boundary. Codex's hook has no matcher: Codex 0.179's PreToolUse input schema leaves
`tool_name` and `tool_input` free, so loomux reads a command (a string or an argv, under `command` or `cmd`) from the
shell tools by every name Codex uses (`Bash`, `bash`, `shell`, `shell_command`, `local_shell`, `exec_command`,
`unified_exec`, `container.exec`) and from any other Codex tool that names one, but never from `apply_patch`,
`write_stdin` or an `mcp__` tool; a root Codex asks once to trust it, lanes bypass hook trust. Tests:
`tools/loomux/internal/bgguard/laneguard_test.go`, `tools/installer/internal/hconfig/lane_guard_hooks_test.go`,
`pi-packages/pi-loomatic-core/test/test_pi_lane_guard.mjs`, `tools/loomux/internal/lane/gitgrant_test.go`.

#### Non-interactive harness runs

A root delegates and reviews only by `lane start --role` ([#370](https://github.com/whirmill/loomatic/issues/370),
[delegation is a lane](orchestration.md#1-the-model)). The same `bg-guard` entry and hook line judge every Bash call,
foreground or background, before the wait allow-list: one hook per harness, one payload read, and a background
`codex exec` gets the lane advice, never the `loomux-job run` one (which once steered a root to `loomux-job run ...
-- codex exec`). It denies, with a message naming `lane start <name> --role review` and no job command, a command that
runs these forms (each harness's `--help`: codex-cli 0.177, Claude Code 2.1, agy 1.5.28, pi 1.9):

| Harness | Denied | Allowed |
|---|---|---|
| `codex` | the subcommand `exec`, its alias `e`, `review` (after the global options, values skipped) | a bare or prompted start, `resume`, `login`, `logout`, `help`, any other subcommand |
| `claude` | `-p`, `--print`, a `-cp` cluster, `--bg`, `--background` | a start, `--continue`, `auth`, `mcp` and the other subcommands (as the first word after the name, never an option's value; so for agy and pi) |
| `agy` | `-p`, `--print`, `--prompt` (one or two dashes, `=value` but `=false`) | a start, `-i`/`--prompt-interactive`, `login` and the other subcommands |
| `pi` | `-p`, `--print`, `--mode json`, `--mode rpc` | a start, `--mode text`, `auth` and the other subcommands |

`-h`, `--help`, `-help`, `-v`, `-V`, `--version` allow any of them; words after `--` are a prompt. The command word is
matched by base name in every simple command the reader finds: chained, piped or on its own line; inside `$(...)`,
backticks, `(...)`, `{ ...; }`, `<(...)`, an `if`/`while` body; after `VAR=value`, `!`, `env` (`-i`, `-u`, `-C`, `-P`,
`-S` split; its `VAR=value` even with an expansion), `command` (not `-v`/`-V`), `exec`, `nohup`, `nice`, `time`,
`timeout`, `gtimeout`; and as the command of `loomux-job
run ... --`, `loomux-service start ... --`, `lane-heavy`, or a `sh`/`bash`/`zsh`/`dash`/`ksh` `-c` string. Here-document
bodies and comments are data; a word in another command's arguments (`grep "codex exec" file`) is not a run.

Unlike the wait allow-list it reads leniently and denies only what it reads with certainty: the command word and the
words that select the mode hold no expansion, glob or brace (`"$(cat brief)"` as a prompt is fine; `$H exec` or
`codex "$SUB"` is not read). Anything else is allowed: it fails open, as on malformed input, since failing closed would
deny every command holding a `$`. It stops a confused root, not a hostile one; `xargs`, `sudo`, `script`, a script file
or a here-document fed to a shell are not followed. The lane engine's own starts never pass through it. Codex,
Antigravity and Pi have no such hook (the table above); there the contract is the control. A run the user asks for,
they type themselves, in their own shell.

Tests: `tools/loomux/internal/bgguard`'s decision tables (`bgguard_test.go`, `headless_test.go`) and fail-open cases,
`tools/loomux/cmd/loomux/bg_guard_test.go` (the binary's entry) and `tools/installer/internal/hconfig/bg_guard_hooks_test.go`
(the prefilter, foreground harness payloads included, the merge of several matcher groups per event, the notifier and
the guard across syncs, the replacement of the background-only form).

### loomux-job on Herdr

`loomux-job` in a Herdr pane (or with `LOOMUX_BACKEND=herdr`) runs the Herdr job entry in-process (`herdr-job`, the
binary's internal entry; no longer a command name since v0.4.0). Commands, options, result file, exit codes, stop rules and lane behaviour are the ones above. What
differs:

- `run` opens tab `job-<name>` (its pane labeled the same) in your workspace without focus (`$HERDR_PANE_ID`'s, else
  `--workspace`). Herdr opens a tab only on a shell, so `run` types one `exec env <state and knobs> <loomux>
  --as=herdr-job runner <name> --token <t>` line: the runner replaces the shell and reads the command from the record,
  so the command is never typed. A pane labeled `job-<name>` with no record is refused.
- Notices: while the job runs its pane's metadata title (`loomatic:mux-job`) names it; at the end a Herdr notification
  says done or failed (it reaches SSH clients); a stop shows nothing; `--notify` is a no-op. Herdr shows no state for a
  non-agent pane ([the gap](#capability-differences)).
- `wait` watches the records as on Rex, with no Herdr connection. A moved pane is found again by its label and shell
  PID, and the record follows it. Herdr reuses pane IDs, so no close, title or status trusts an ID alone: the pane must
  carry the label `job-<name>` and the runner's shell PID.
- State: `${XDG_STATE_HOME:-~/.local/state}/loomux-job/herdr/`; knobs are `LOOMUX_JOB_*`; `LOOMUX_JOB_HERDR` names the `herdr`
  CLI. No `--machine`: run `loomux-job` on that machine.

## lane on Rex

The lane engine runs on Rex as on Herdr, with the same commands; what differs for lanes on Rex (the window and its
runner, harness state reports, notices, no lane guard, Rex hosts) is in
[orchestration.md](orchestration.md#lane-on-rex).

## Files

| Source | Target |
|---|---|
| `tools/loomux/cmd/loomux` (the one binary; its packages in `tools/loomux/internal`) | `~/.local/bin/loomux`, built with the pinned Go (the mux component's go sync root) |
| the same binary's command names | links to `loomux` in `~/.local/bin`: `lane`, `lane-heavy`, `loomux-job`, `loomux-service` (mux component; the former names `mux`, `mux-job`, `mux-service`, `herdr-job` and `herdr-service` are no longer linked: [Former command names](cleanup.md#former-command-names)); `git-ff-default` (git component) |
| `tools/loomux/herdr-plugins/{autoname,laneguard}/herdr-plugin.toml` | `~/.local/share/herdr/plugins/` (herdr component): each event runs `loomux --as=herdr-autoname` or `--as=herdr_laneguard`, and nothing while loomux is not built |
| `skills/orchestration/SKILL.md` | `~/.agents/skills/orchestration/` and `~/.claude/skills/orchestration/` (the `orchestration` component, not this one: [orchestration](orchestration.md)) |

The binary's name picks the command (a link keeps it), and an internal entry comes as a first argument
`--as=<entry>`: the job and service runners (`rex-job`, `herdr-job`, `rex-service`, `herdr-service`), the hooks
(`loomux-notify`: the [root notifier](notify.md)'s harness hooks and its sender; `lane-session`: a lane's own Codex or
agy session; `claude-status-line`: the managed Claude Code status line helper, which records a Claude lane's rate-limit windows
and, without a status line of the user's, prints the rate-limit usage (`5h 42% · 7d 18%`)
([claude-code.md](claude-code.md#managed-surface), #542); `bg-guard`: Claude Code's background-launch guard and, for every harness, the lane guard; `lane-runner`: the Rex lane runner; the Herdr
plugins' entries) and `provider-smoke` (the runtime probe's
read-only provider calls). Its packages: `dispatch` (the backend choice and `loomux hosts`, the
[machine registry](#machine-registry)), `provider` (the Rex and Herdr providers, the one Rex CLI client: which `rex` to
run, `--autostart=false`, REX_BLOCK/REX_SESSION stripped on explicit block targets, bounded tracked calls and the event
stream; the Herdr library), `job` and `service` (the backend-neutral cores), `entries` (their Rex and Herdr runners),
`lane` (the lane engine, with its Herdr and Rex backends), `lanesession`, `claudestatus`, `bgguard` (Claude Code's
[background-launch guard](#background-launches)), `heavy` (the `lane-heavy` slot limiter), `notify`, `gitff`
(`git-ff-default`), `autoname`, `shared` (atomic state files, SSH to a saved machine and its ControlMaster policy, a
remote's `host/owner/repo` key, the exit-69 refusal, Rex notices on the caller's terminal, the backends' capabilities
and seams, the configuration and state paths) and `smoke`.

Without the pinned Go the component builds nothing and links nothing (#308): a machine keeps what an earlier sync
installed, the former Python launchers and `~/.local/lib/mux` included (leftovers, [cleanup](cleanup.md)), until a sync
with Go replaces them; a hook line runs loomux when it is there, else nothing (never the former Python notifier, #311). A Rex-only machine needs only
this component: the Herdr provider is in the same binary. Tests: each package's `*_test.go`, run by `unit-loomux.yml`
(the lane package in three jobs, the others in another) and by `on-demand.yml` when dispatched (`scope=linux`
adds the lane package under `-race`; `scope=macos` runs the packages with macOS code, and with `lane=true`
the lane package's os test layer only, `LANE_TEST_LAYER=os`, through `_go-unit.yml`'s `lane-layer` input).
The lane package's three jobs (`loomux-lane`, on-demand's `go-loomux-lane`) each run one shard of its os test layer
(#505: `LANE_TEST_SHARD=i/3` through `_go-unit.yml`'s `lane-shard` input) and the whole logic layer and pure tests: its
`testdata/os_shards.txt`, generated from measured timings, puts each os test in one shard, and a test it does not list
yet runs in the shard its name's hash gives (`TestEveryOSTestRunsInExactlyOneShard`). Unset, every os test runs (the
workstation gate). Rebalance, after slow tests are added or the shard count changes (then the matrices and
`.agents/forge.toml`'s job names too), with `LANE_TEST_SHARD_REBALANCE=3 lane-heavy go test -count=1 -timeout 60m -run
'^TestRebalanceTheOSShards$' ./tools/loomux/internal/lane` (it runs the os layer once to time it).

The engine's closed sets of states are typed strings in `tools/loomux/internal/lane/kinds.go`: `Outcome` (the verdict
`Judge` gives one observation of a lane) and `Submitted` (what a send's submission showed), so the records and rows
that carry them stay plain strings. A switch on one ends in a default that panics (Python's `assert_never` before the
port), and `kinds_test.go` checks every switch covers every member.

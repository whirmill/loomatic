# Multiplexer-neutral commands

`lane`, `lane-heavy`, `mux-layout`, `mux-service` and `mux-job` choose a terminal multiplexer backend, Rex or
Herdr, and run the tool there. `lane` (the lane engine) and `lane-heavy` run in-process on both backends and have
no Herdr name; `mux-layout`, `mux-service` and `mux-job` run `herdr-layout`, `herdr-service` and `herdr-job` on
Herdr. Rex and Herdr are peers: inside a session that session decides, outside one the machine's
[backend choice](#backend-choice). The `herdr-*` commands keep working unchanged.

| Neutral | Herdr backend | Rex backend |
|---|---|---|
| `lane` | the lane engine (`mux_lane`) in-process | the lane engine in-process too: [lane on Rex](#lane-on-rex) |
| `lane-heavy` | `mux_heavy` in-process; a waiter shows "heavy: queued" in its pane's sidebar | `mux_heavy` in-process too; a waiter shows an OSC 7501 child record on its block. One set of slots and one first-come, first-served queue for Herdr and Rex lanes; slots and waiters record their pane or block, lane (`LOOMATIC_LANE`, else the lane record naming that pane or block) and project ([heavy commands](orchestration.md#heavy-commands-and-machine-load)) |
| `mux-layout` | `herdr-layout` | `mux_rex.layout`: both thin adapters (`HerdrLayout`, `RexLayout`) over `mux_layout_plan`, the planner and the commands' lifecycle |
| `mux-service` | `herdr-service` | `mux_rex.service`: both thin adapters over `mux_service.core`, which holds the lifecycle |
| `mux-job` | `herdr-job` (`mux_herdr.job`) | `mux_rex.job`: both over `mux_job.core`, [mux-job](#mux-job) |
| `mux backend [--json]` | which backend, and why (its source) | |
| `mux backend set rex\|herdr` | this machine's choice, in `~/.config/mux/config.toml` | |
| `mux handoff [OPTIONS] [TARGET]` | [break-glass coordinator handoff](#break-glass-handoff-mux-handoff) between Rex and Herdr (dry run by default) | |
| `mux notify on\|off\|status\|test` | the [root notifier](notify.md): forward a root session's questions to an ntfy server | |

A Rex module that is missing makes its command exit 69 on the Rex backend; all of
them have landed. A tool with no Herdr backend would exit 69 on the Herdr backend and say why
(none today: the [parity rule](#parity-between-rex-and-herdr)). The lane authority guard unwraps
`lane-heavy` like `nice`, and checks the command after `--` of `mux-job run` (and `herdr-job run`).

## Parity between Rex and Herdr

**Rex and Herdr are peers** (owner decision, 2026-12-11). The rule:

- **Core orchestration moves in lockstep.** `lane` (start, send, wait, watch, read, result, checkpoints,
  close, prune, suspend and resume, remote machines), `mux-job`, `mux-service`, `mux-layout`, `lane-heavy`, the
  lane authority guard, notifications and `mux handoff` behave the same on both backends. A change to one of
  them lands on both in the same change, kept honest by a shared core (`mux_lane`, `mux_job.core`,
  `mux_service.core`, `mux_layout_plan`), one typed lane backend interface (`mux_lane/backend.py`'s
  `LaneBackend` Protocol, which both lane backends implement and `scripts/check_lane_types.py` enforces) and by
  tests that run against both fakes. The seams those tests use to run one scenario on either backend are
  `mux_shared.SEAMS` and `mux_shared.seam_env` (each tool's multiplexer CLI variables, pane variables and record
  directory per backend) and `mux_dispatch.core.TOOLS` (what runs the tool on each).
- **Backend-native extras are declared capabilities**, listed below with the reason. They are never emulated
  badly on the other backend; a command that needs one exits 69 on the backend without it and names the gap.
  The code reads the same table: `mux_shared.Capability` (one member per row, its `flag` the Flag column),
  `mux_shared.CAPABILITIES` (which backend has each: the Rex and Herdr cells below begin with yes or no to match)
  and `mux_shared.require_capability`, the exit-69 refusal. Today `mux-service closed` (the hook a pane's state
  change runs, Herdr's laneguard plugin) needs `pane-state-hook`: on Rex it exits 69 naming the gap.
- **No backend is preferred.** Rex-first or Herdr-first wording, ordering or defaults are bugs. There is no
  built-in default backend ([#142](https://github.com/whirmill/loomatic/issues/142); see
  [Backend choice](#backend-choice)).

Known gaps against this rule (found by the audit of 2026-12-11, both directions) are tracked in
[#141](https://github.com/whirmill/loomatic/issues/141); they are bugs to fix, not capabilities.

### Capability differences

Differences that come from the multiplexers themselves; closing them needs the multiplexer's vendor, or an
emulation that costs more than it gives.

| Capability | Flag | Rex | Herdr | Why, and what would close it |
|---|---|---|---|---|
| Status of any program in the sidebar (jobs, services, waits as child records) | `program-status` | yes: OSC 7501 Program Activity, root and child records, also in the iOS app | no: agents only; approximated with tab labels, pane metadata (`$activity`, `$waits`) and notifications | Herdr shows lifecycle only for known agents: [upstream request](#herdr-upstream-request-program-status-for-non-agent-panes) |
| A hook on a pane's state change (laneguard: a lane blocked or settled with no wait armed, a coordinator idle with unwatched lanes, a coordinator lane's for its own lanes too, a coordinator or service pane gone) | `pane-state-hook` | no: Rex runs no server hook on a block's state; the armed `lane wait`/`watch` cover lanes, `mux-service list` shows a service closed by hand (its runner records it); `mux-service closed` exits 69 | yes: the `laneguard` plugin, on pane events | a Rex server hook; the `lane guard` supervisor that emulated it (and its timer checks: `LANE_STALL_S`, the root notifier's fallback, the notice spool) is retired and removed (#141) |
| Timer-based checks: stalled lane (`LANE_STALL_S`), fallback notice for an unhooked prompt | `timer-checks` | no (they lived in the retired Rex supervisor) | no: the plugin runs on pane events, with no timer | `lane wait`/`watch` and `lane read` still see a stalled lane; the harness hooks notify the user directly |
| Local interface on Linux | `linux-local-ui` | no: Rex on Linux is a server, driven from the macOS or iOS app or the CLI | yes: full terminal UI | product scope of Rex |
| Apps | `native-apps` | yes: native macOS app and iOS app | no: terminal UI (the Herdr desktop and mobile apps belong to herdr-core, a separate program) | product scope |
| `mux handoff` resume data | `handoff-resume-data` | yes: Rex to Herdr keeps the session's command and environment | no: Herdr to Rex rebuilds the resume command without the original flags and environment | Herdr does not expose them |
| agy's sign-in at `lane start` | `agent-blocked-kind` | yes: its status report says it is blocked on sign-in (kind `auth`): the start waits out agy's "Signing in..." and exits 3 with `login_required` when it stays signed out | no: agent status has no blocked kind: a signed-out agy ends the start as any startup dialog (exit 3, read it in full); whether `herdr agent start` waits out "Signing in..." is not verified on Herdr 0.9.5 | Herdr reporting why an agent is blocked; a screen-text emulation was rejected |

### Same result, different mechanism

Not gaps; listed so nobody "fixes" them:

- **Notifications:** Herdr in-app notifications (they reach SSH clients); Rex has no notification API, so
  notices are OSC 9 on the caller's terminal, which the Rex app forwards to iOS.
- **Pane and tab names:** Herdr's `autoname` plugin; Rex shows the terminal title natively and `lane start`
  labels lane windows.
- **Layout pickers:** Herdr prefix keys and popups; Rex's command palette action (`init.lua`).
- **`mux-job run --notify`:** a no-op on Herdr, where jobs always notify.
- **`lane adopt`:** the harness of an adopted session comes from Herdr's agent (`agent get`, its kind or its
  session's agent) or Rex's program status (its app), else the Rex foreground process (argv0, name, or the script
  a runtime such as node runs), each through the harness aliases (`claude-code`, `antigravity-cli`), else `--kind`;
  the session takes the lane's name as Herdr's pane label and agent name (`pane rename`, which tells a lane's own
  pane, and `agent rename`, how Herdr finds a lane) or as the Rex block's label (the block ID is the identity).
- **Session ids for `lane suspend`:** Herdr records `agent_session` for all four harnesses; on Rex, Claude and
  Pi report a resume record and Codex and agy are captured by `lane_session.py` hooks.
- **App install:** both apps come from their vendors' Homebrew casks with `--adopt` (an app installed by hand
  is adopted, not reinstalled) and update themselves; the bootstrap never upgrades either. Rex.app
  (`rex-app`) comes with the default `rex` component on macOS ([rex.md](rex.md#install)); the Herdr desktop
  app (`herdr-app`) with the optional `herdr-app` component, which installs herdr-core on Linux and never
  the lanes' TUI ([herdr.md](herdr.md#herdr-app-and-herdr-core)).
- **Agent skill and hooks:** both run from the bootstrap: `rex skill setup` from the `rex` component, and
  `herdr integration install <harness>` from the `herdr` component for each harness set up in the home whose
  integration is missing or outdated (`LOOMATIC_HERDR_AGENT_SETUP=0` skips it).
- **Internals:** layout rebuilds (Rex detaches blocks, Herdr routes panes through a holding tab), event
  streams (`rex events` vs the Herdr socket), pane identity (Rex block ids are permanent; Herdr reuses short
  pane ids, so records also check label and shell PID).

### Herdr upstream request: program status for non-agent panes

Drafted for Herdr, not filed (filing is the user's):

> **Program status for non-agent panes and child tasks.** Herdr shows lifecycle state only for panes it
> knows as agents (`pane.report_agent` accepts only the integration agent IDs; an unknown `agent` is
> ignored). Background jobs and services run in ordinary panes, so their state (running, done, failed)
> appears nowhere in the sidebar, and an agent's own background work (a test run, a wait on another
> agent) has no place either. Please consider (1) a `pane.report_status` method (or OSC sequence) any
> program can call with `state` (`working`, `done`, `error`, `idle`, `blocked`), an `app` label and a
> short message, shown in the sidebar and the tab like an agent's state, with notifications on
> `done`/`error` following the agent rules; and (2) child records keyed by `id` (title, state) under a
> pane, for an agent's background tasks. Today we approximate (1) with the tab label, a pane metadata
> title and `notification show`, and (2) with one `$token` line in the agent row.

## Backend choice

The first match wins:

1. `MUX_BACKEND=rex` or `MUX_BACKEND=herdr`. Any other value is an error (exit 2).
2. Inside a Herdr pane (`HERDR_ENV=1`): herdr. A Herdr pane wins over a Rex terminal, because Herdr
   started inside a Rex terminal inherits `REX_BLOCK`, while Rex starts its terminals from a login
   shell and never inherits `HERDR_ENV`.
3. Inside a Rex terminal (`REX_BLOCK`): rex.
4. `backend = "rex"` or `"herdr"` in `${XDG_CONFIG_HOME:-~/.config}/mux/config.toml`: this machine's choice.
   The file is machine-local; set it with `mux backend set rex|herdr` (an atomic write that keeps the file's
   other keys and comments), `bootstrap.py install --mux-backend rex|herdr` (or the interactive selector's `m`
   while none is set), or the [overlay](bootstrap.md#overlay-your-machine-local-files-from-a-repository-of-your-own)
   (`~/.config/mux/config.toml` is an allowed target, checked for a valid `backend`). The bootstrap writes it
   only when asked. On Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI.

The same file holds the modes of gated guards, `[guards] <key> = "off" | "warn" | "enforce"` (default `warn`;
`MUX_GUARD_<KEY>` overrides it for one call), for example `lane_ownership`
([orchestration](orchestration.md#lane-ownership)).

Nothing else: there is no built-in default backend ([#142](https://github.com/whirmill/loomatic/issues/142)), and
both backends stay installed. With no choice (outside a session, no `MUX_BACKEND`, no config):

- `mux backend` prints `none (...)` and exits 0 (`--json`: `"backend": null`).
- Commands that create something exit 2 with the fix (`mux backend set rex|herdr`, or `MUX_BACKEND`) and run
  nothing: `lane start`, `whoami`, `suspend` and `resume`, `mux-job run`, `mux-service start`, `mux-layout`, and any
  `--machine` (a Rex host and a Herdr machine are different lists).
- Commands keyed by existing records run on those records' backend. `lane` runs its engine with no backend of
  its own: a lane's start record names its backend, so `status`, `read`, `result`, `send`, `wait`, `watch` and
  `close` work, and a lane name with no record exits 2. `mux-job` (`wait`, `status`, `log`, `stop`, `clean`,
  `prune`) and `mux-service` (`list`, `stop`, `restart`) look for the named records under
  `${XDG_STATE_HOME:-~/.local/state}/mux-job/<backend>/`, `mux-service/rex/` and `herdr-service/`. When the
  records do not decide (a name recorded under neither backend or both, names on different backends, a listing
  with records under both), the command exits 2 with the fix. A listing with nothing recorded answers empty.
- `--help` works: `lane --help` is the engine's own help, and the other tools name each backend's.

The machine report notes each machine with the mux commands and no choice.

## Herdr backend

The launcher execs the Herdr tool next to it in `~/.local/bin` (otherwise the one on `PATH`), with
arguments, stdin, stdout, environment and exit status unchanged: it maps no environment names. Each
setting has one neutral name on both backends, which the Herdr tools read themselves: `MUX_SERVICE_*`
(`herdr-service`, including `MUX_SERVICE_MACHINE`), `MUX_JOB_*` and `MUX_JOB_HERDR` (`herdr-job`), and
`LANE_CALL_S`/`MUX_CALL_S` (the call bound below). Herdr's own variables (`HERDR_ENV`, `HERDR_PANE_ID`,
`HERDR_SOCKET_PATH`, `HERDR_PLUGIN_*`) keep their names.

### Lane settings

A lane setting is `LANE_<X>`, its one name (no Herdr alias). The lane tools read it themselves
(`mux_shared.lane_env`), whichever launcher runs (`lane`, `mux-job` and `herdr-job`) and on either backend:
`LANE_ASYNC_OK=1 mux-job wait` works the same on both backends. This covers the lane engine's tuning
(`LANE_IDLE_GRACE_S`, `LANE_PRUNE_DAYS`, `LANE_AUTO_PRUNE`, `LANE_LOCK_TIMEOUT_S`...), the Rex backend's
(`LANE_REX`, `LANE_REX_HOST_TIMEOUT_S`, `LANE_REX_PASTE_SETTLE_S`, `LANE_REX_QUIET_READY_S`,
`LANE_REX_SUBMIT_S`, `LANE_REX_STREAM_READY_S` (3: how long a new `rex events` stream may stay silent before
the wait polls instead), `LANE_REX_NO_EVENTS_POLL_S` (1: that poll's interval), `LANE_REX_RUNNER`,
`LANE_START_READY_S`), Herdr laneguard's `LANE_GUARD_SETTLE_S` and `LANE_ASYNC_OK`. `lane help` names them by
these names on either backend.

The bound of one multiplexer call (default 60 s for the lane engine, 30 s for `mux handoff`) is one
setting under two names, the first one set winning: `LANE_CALL_S`, then `MUX_CALL_S`: with
`LANE_CALL_S=5`, a wedged `rex` or `herdr` call fails at 5 s.

## Rex backend

The tool's module is `mux_rex.<tool>` in `~/.local/lib/mux/` (`mux/lib/` in the repository). It
exposes `main(argv: list[str]) -> int`, uses the neutral environment names, and talks to Rex through
the `rex` CLI ([Rex](rex.md)). A module that exists but fails to import is a real error, reported
as such. Only a missing module is "not available yet".

## Layouts on Rex

`mux_rex.layout` is the Rex backend of `mux-layout`, with the commands and semantics of
`herdr-layout` ([Herdr](herdr.md#pane-layouts-on-demand)) in Rex terms: a session is the workspace, a
window the tab, a block the pane. The main pane is `$REX_BLOCK`, the calling pane, or the focused one
when the action below runs it. It never moves, the other panes keep their order, and the layout
changes only when the user runs a command.

| Command | Result |
|---|---|
| `main-left`, `main-top`, `grid` | as in Herdr: main left (or top) with the others in columns (rows) that wrap under 20 rows (80 columns), or an even grid |
| `offload` | main alone; every other pane in its own background tab named after its label, else its terminal title (status glyphs dropped), else `lane` |
| `collect WINDOW...` | every pane of the named tabs of this session comes beside main, as `main-left` around it |
| `gather BLOCK` | every pane of this tab goes beside the named pane of another tab of this session, as `main-left` around it, and focus follows |
| `menu`, `collect`, `gather` `--choices` | print the `rex.ui.pick` items of the picker (commands, other tabs, panes of other tabs) as JSON |

A `WINDOW` or `BLOCK` is a full ID, a unique ID suffix or a unique label (`mux_layout_plan.resolve`, as
`herdr-layout collect`/`gather` take a Herdr tab or pane); a target outside this
session, in the main pane's own tab, unknown or ambiguous is refused before anything moves. Exit
status: 0 done, 1 Rex refused or failed (the message says what), 2 usage, outside a Rex terminal
(no `REX_BLOCK`) or no `rex` (on `PATH`, else inside Rex.app). The pickers have no terminal form:
`menu`, and `collect` or `gather` without a target, exit 2 and point to the action.

It talks to Rex only through `rex --autostart=false api call` (never starting a server). Rebuilding
a tab detaches its other panes (`session.detach_block` keeps them running) and places each back with
`session.move_block` at its split ratio, so block IDs, programs and focus survive; if a call fails,
panes still detached go back beside the main one. Re-applying the current layout only resizes
(`session.resize_pane`). Rex opens a tab only with new panes, so `offload` opens each one with a
placeholder (`/bin/sleep`), moves the pane beside it and closes it. A pane that had focus in its own
tab takes focus when Rex moves it, so `collect` and the templates give focus back to the tab's
focused pane; `gather` focuses the destination. A zoomed tab is unzoomed by window, without moving
focus. Floating layers are left alone. The tab's size comes from a terminal size some app is driving
(Rex keeps a stale or default size for a tab no app shows); without one, `main-left` and `main-top`
do not wrap. Tests: `scripts/test_mux_rex_layout.py` (a fake
`rex` that simulates the session).

### Keys and pickers (`init.lua`)

The pickers are a Rex action in `~/.config/rex/init.lua`. It runs `mux-layout` through a login shell, for the `PATH` with `~/.local/bin` and
the repository's Python, with `REX_BLOCK` set to the focused pane, and `rex.ui.pick` asks in the
command palette. The managed `rex/.config/rex/init.lua` carries the action without the key bindings: run it from the command palette ("Layout…", `shift+cmd+p`). Rex's native shortcuts already split (`cmd+d`), move (`alt+shift+cmd+arrow`), zoom (`shift+cmd+enter`) and focus panes; the `rex.bind` lines below, which mirror Herdr's Prefix+Shift+L/M/O/C/I, are optional. Load it with
`rex config reload`; try it first with `rex do FILE --action mux_layout command=main-left`.

```lua
-- mux-layout on Rex (Loomatic docs/mux.md): the focused pane is the main one.
local function mux_layout(ctx, argv)
  local command = { "/bin/zsh", "-lc", 'exec mux-layout "$@"', "mux-layout" }
  for _, arg in ipairs(argv) do command[#command + 1] = arg end
  local r, err = rex.exec(command, { env = { MUX_BACKEND = "rex", REX_BLOCK = ctx.block_id }, timeout = 25 })
  if r == nil then error(err, 0) end
  if not r.ok then error(r.stderr ~= "" and r.stderr or ("mux-layout exited " .. r.code), 0) end
  return r.stdout
end

local function pick(ctx, command, title, multiple)
  local items = rex.json.decode(mux_layout(ctx, { command, "--choices" }))
  if #items == 0 then error("mux-layout: no other tab in this session", 0) end
  local answer, why = rex.ui.pick{ title = title, items = items, multiple = multiple }
  if answer == nil and why ~= "cancelled" then error("mux-layout: no answer (" .. why .. ")", 0) end
  return answer
end

rex.action{
  name = "mux_layout",
  title = "Layout…",
  description = "Arrange this tab around the focused pane (mux-layout)",
  category = "Layout",
  args = { command = "string?" },
  run = function(ctx, args)
    local command = args.command
      or pick(ctx, "menu", "Layout for the current tab (the focused pane is the main one)", false)
    if command == nil then return end
    local argv = { command }
    if command == "collect" then
      local tabs = pick(ctx, "collect", "Bring these tabs beside the main pane", true)
      if tabs == nil or #tabs == 0 then return end
      for _, id in ipairs(tabs) do argv[#argv + 1] = id end
    elseif command == "gather" then
      local pane = pick(ctx, "gather", "Bring this tab's panes beside", false)
      if pane == nil then return end
      argv[2] = pane
    end
    return { output = mux_layout(ctx, argv) }
  end,
}

rex.bind("ctrl+b>shift+a", "mux_layout")
rex.bind("ctrl+b>shift+m", "mux_layout", { command = "main-left" })
rex.bind("ctrl+b>shift+o", "mux_layout", { command = "offload" })
rex.bind("ctrl+b>shift+c", "mux_layout", { command = "collect" })
rex.bind("ctrl+b>shift+i", "mux_layout", { command = "gather" })
```

## Layout presets

With no backend chosen, `mux-layout` (presets included) exits 2 with the `mux backend set` hint
([backend choice](#backend-choice)).

Two ready-made pane layouts give an app-like workspace next to the agents, on Rex and on Herdr alike. They
open only when the user runs the command (no key, action or hook opens one), and every pane opens without focus,
so a running coordinator keeps it. Each is defined once, in `mux/lib/mux_layout_presets.py`; `mux_rex.layout`
and `herdr-layout` place the panes.

| Command | Opens |
|---|---|
| `mux-layout review [FILE]` | a new tab `review` (`review:<file name>` with a FILE): lazygit in the current Git worktree on the left, Neovim read-only on FILE on the right (`nvim -R`); without FILE, Neovim on the lane state directory (`${XDG_STATE_HOME:-~/.local/state}/lane`: lane results and briefs), else on the current directory |
| `mux-layout ops` | a new tab `ops`: btop on the left; on the right `tail -n 20 -F` on this backend's mux-job logs (`${XDG_STATE_HOME:-~/.local/state}/mux-job/<backend>/*.log`, the logs present when it opens; a note when there are none yet) above `watch -n 10 mux-service list` |

Each pane is an interactive shell in the current directory with the tool's command typed into it (Rex:
the shell block's `initial_input`; Herdr: `pane.send_input` with Enter), so quitting the tool leaves a shell
there. A tool that is not installed, lazygit outside a Git worktree, or no mux-job log yet, makes its pane
print a note instead, naming the fix (lazygit, Neovim, btop and watch are opt-in: the `nvim` component and the
`toolkit` alias; btop's note names the bootstrap command and the system package manager): the preset still opens, with exit status 0,
and the report line ends with `a note instead of: <panes>`. Panes are labeled `<preset>:<tool>`
(`review:nvim`, `ops:logs`). A preset already open (a tab of its label) is not opened again: the command says
so and changes nothing. Closing the panes or the tab is the user's, as for any pane.

On Rex, each preset is one `session.new_window` (`focus: false`). On Herdr, each preset opens a tab
(`tab.create`, `focus: false`) and splits its pane; `herdr-layout` loads the presets from the mux
component (`~/.local/lib/mux`), and says to sync it when they are missing. A FILE that does not exist is
refused before anything opens (exit 1). Tests: `scripts/test_mux_rex_layout.py` and
`scripts/test_herdr_layout.py` (each preset's panes, typed lines, no focus, the missing-tool notes, and a
preset already open).

## Rex service

With no backend chosen, `mux-service start` exits 2 with the `mux backend set` hint, while `list`, `stop`
and `restart` follow the backend that holds the named records ([backend choice](#backend-choice)).

`mux-service` on Rex (`mux_rex.service`) has the commands, options and record semantics of
`herdr-service` ([Herdr](herdr.md)): `start`, `restart`, `stop` and `list`, with `--cwd`, `--ready`,
`--timeout-s`, `--respawn` and `--workspace`. A Rex session is Herdr's workspace, a window its tab and
a block its pane.

```sh
mux-service start web --cwd ~/code/app --ready 'Listening on' --respawn 5 -- npm run dev
mux-service list
mux-service restart web
mux-service stop web
```

- `start` defaults to the dedicated `"services"` session (created unfocused and unique under a
  session lock, using `rex new services --window svc-<name> ...` for the first service so no idle
  shell window is left behind; subsequent services open `rex window new svc-<name> -s <id>
  --focus=false ...`; no `--keep-open`: the runner keeps the window by exec'ing your login shell, so
  typing `exit` there closes it). A `"services"` session that was closed by hand is recreated
  cleanly; a windowless `"services"` session (`session has no windows`) is reused via `window new`.
  Because `"services"` is looked up via `rex ls`, `start` works outside a Rex terminal (plain SSH,
  no `REX_BLOCK` / `REX_SESSION`). Pass `--workspace SESSION` (or `--session SESSION`) to place a
  service in another session instead. `session_label` is recorded in the service JSON record.
  (`mux-job` stays in the caller's session, not `"services"`.)
  `herdr-service` matches this default: it targets the `"services"` workspace (created unfocused and
  unique under a workspace lock, closing its initial idle shell pane once the service tab opens) and
  keeps `--workspace` / `--session` as the override.
- **From a lane.** A service started from a delegated lane records the lane, and the runner runs its
  command (and the login shell it execs afterwards) with that lane's exec-time guard: its markers, shims
  first on PATH and pre-push hook, whatever the window's environment holds; a start from a lane whose
  guard cannot be set up here is refused, and `restart` keeps the recorded lane (a lane restarting a
  service gives it its own). See [the exec-time guard](orchestration.md#exec-time-guard).
- **Upgrade path.** A service already running in a caller's session (or workspace) stays listed and
  stoppable and is never duplicated by `start`; `restart` stops it and moves it into `"services"`
  unless it was pinned with `--workspace`/`--session` or an override is passed to `restart`. Legacy
  records written with an explicit `--workspace` before this change lack `workspace_override` and
  move to `"services"` on their first `restart` (pass `--workspace` again to pin them).
  `--workspace services` / `--session services` is the unpinned default, not a pin: `restart
  <name> --workspace services` unpins a service and creates `"services"` when it is missing.
- A failed `start` (or `restart` of a service that is no longer running) keeps the previous `gone
  (closed by hand ...)` or exited record and its restart spec until the new record replaces it.
- The window runs the runner (`mux_rex/service.py run`) through your interactive login shell, so the
  service sees the PATH of an interactive shell, as in a Herdr pane. A `--cwd` that is not a
  directory is refused (Rex would silently start in your home directory). With `--ready` it waits for
  the regex on the service's own output (the runner prints a marker before each run and matches only
  what follows it, so there is no typed command line to match by mistake). A service that does not
  get ready exits 1 with its last output and stays up; one that exits or whose window closes during
  the wait is reported at once. It refuses a name whose block is open, and a window labeled
  `svc-<name>` it has no record of.
- The runner runs the command and, with `--respawn SECONDS`, runs it again after each exit: SECONDS
  after a run that lasted `MUX_SERVICE_FAST_S` (60), else doubling up to `MUX_SERVICE_BACKOFF_MAX_S`
  (300), never giving up. A Ctrl-C typed in the window stops it for good, also during the respawn
  wait. When the service ends for good the runner execs your login shell, so the window stays open
  with the output on screen ("exited, shell idle" in `list`).
- Before each run the runner prints a header, so a silent service (`caffeinate -ims`) shows what runs
  there: the start time, run number and cwd, the command, the restart policy and the stop command; after
  each exit one line: the exit code (with the signal's name for 128 + N) and whether it runs again (in
  how long) or not (why: no `--respawn`, interrupted by hand, stopped). Every one of these lines carries
  the runner's token, so neither readiness nor a notice's "last output" takes them for the service's;
  the header comes before the run's readiness marker. The command's own input and output stay its
  terminal's. `herdr-service` prints the same lines (`mux_service.core.ServiceCore.header`,
  `exit_text`).
- Notices come from Rex itself: the runner reports the service's state with the program status
  protocol (OSC 7501, `app=mux-service`) and Rex's Program Activity shows and notifies it. On
  unexpected exit while the terminal is still alive (crash / non-zero exit, or a respawning service
  going down), the runner also emits an OSC 9 terminal notification right beside OSC 7501 so notices
  reach the user directly. A block closed by hand takes the runner's terminal with it (the SIGHUP
  handler records `gone_at` and makes a best-effort write only) and is surfaced by
  `mux-service list`. Reports come on transitions only:

  | Event | Report |
  |---|---|
  | starting, until ready (or `MUX_SERVICE_FAST_S` alive without `--ready`) | `working` |
  | up the first time | `idle` |
  | down: the first exit after it was up (with the restart delay when it respawns) | `error` (+ OSC 9), `done` for a clean exit 0 without `--respawn` |
  | back up: its `--ready` line on a new run, or `MUX_SERVICE_FAST_S` alive | `done` |
  | interrupted by hand (Ctrl-C) | `idle` |
  | window closed by hand while running (SIGHUP, not `stopping`) | `gone_at` recorded (best-effort SIGHUP write only; terminal is already closing) — surfaced by `list` |
  | `stop` | `clear`, otherwise quiet (no OSC 9) |

  Whether a report shows on a tab or as a notification is Rex's Program Activity setting (Settings >
  Notifications), which this tool never changes.
- `stop` reads the record first (skipping Rex calls when closed by hand, and skipping Ctrl-C / idle
  polling when already stopped or the runner already exited), marks a running service as stopping
  (so its exit is quiet), sends Ctrl-C, waits up to `MUX_SERVICE_STOP_S` (15) via the record for the
  runner to end, then closes the block and checks it is gone. It keeps a stopped record (the launch
  specification), as on Herdr: `list` says `stopped` with the restart command, `restart` starts it
  again, and a second `stop` says `already stopped` (exit 0, no Rex call). `start`, `stop` and
  `restart` of one name run one at a time (a second one is refused, never queued), and every action
  checks the name (lowercase kebab), as on Herdr.
  `restart` stops it if its block is open and starts it again with the recorded cwd, command,
  `--ready`, `--timeout-s` and `--respawn` in `"services"` (unless it was pinned with
  `--workspace`/`--session` or `--workspace`/`--session` is passed to `restart`). `list`
  checks each recorded block: running, down with the respawn countdown, exited (code, time, shell
  idle, interrupted by hand), stopping, stopped, `gone (closed by hand at ...)` when `gone_at` was
  recorded, `running, detached` when Rex no longer finds its block but its recorded runner (PID and
  start time) still runs (the block left its session; `stop` keeps the record while that runner lives,
  so the hint is to end it first), or `gone` when its block is missing without `stopped_at` or
  `gone_at` and no runner of its own runs. Every `rex` call
  runs with `--autostart=false`.
- Records: `${XDG_STATE_HOME:-~/.local/state}/mux-service/rex/<name>.json`, apart from Herdr's
  `herdr-service/`. Rex keeps a block's ID when it moves to another window or session, so the record
  follows it without labels. The tuning variables are `MUX_SERVICE_*` (one name, as on Herdr);
  `MUX_SERVICE_REX` names the `rex` CLI (default: `rex` on PATH, else the one in Rex.app), and `start`
  passes the ones set to the window.

- `--machine HOST` (same CLI as `herdr-service --machine`): HOST is a Rex host (`rex hosts`, as `lane
  start --machine` on Rex takes) with an `ssh://` endpoint, and the whole command runs on that host's
  `mux-service` over SSH (a login shell, `MUX_BACKEND=rex`), so the window, the records and the runner
  live there and `--cwd` is a path there. Every `--machine` (by any prefix argparse accepts) is dropped
  from what is forwarded (no second hop); from a lane, `start` and `restart` forward the lane as the hidden
  `--lane-guard` (its name only). Hints printed there name `--machine HOST`. The output and exit code are
  the remote command's; an unreachable host exits 255.

Not on Rex, by design:

- Closing a window by hand takes the runner's terminal with it: on SIGHUP the runner records `gone_at`
  (any OSC 7501 / OSC 9 write is best-effort only and may not reach the user once the block closes),
  and `list` flags the service as `gone (closed by hand at ...)`; Rex has no server hook to tell it
  later (capability table).
- The hidden `exited` and `shell` commands of `herdr-service` (its shell hook and a lane service's post-exit
  shell) have no counterpart: the runner does their jobs. `mux-service closed` exists on both and exits 69 on
  Rex, naming the missing pane-close hook (capability table).

## mux-job

`mux-job` runs a one-shot background job (a build, a full test suite, a benchmark, a CI watch, a
download: anything over about 30 s that you want to work beside) in its own Rex window or Herdr tab, and
tells you when it ends. It is the sibling of [`mux-service`](#rex-service) for commands that end: a
persistent server stays a service, a database stays in Docker, and a short command stays in the
foreground. Both backends share one core (`mux_job/core.py`: the CLI, records, runner, waits, result
file and stop rules); a backend (`mux_rex/job.py`, `mux_herdr/job.py`) says where the job runs and how
it is shown. This section describes Rex; [on Herdr](#mux-job-on-herdr) lists what differs. With no
backend chosen, `run` exits 2 with the `mux backend set` hint, while `wait`, `status`, `log`, `stop`,
`clean` and `prune` follow the backend that holds the named records ([backend choice](#backend-choice)).

```sh
mux-job run tests --cwd ~/code/app -- lane-heavy pnpm test   # returns at once: log and result paths
mux-job wait tests --foreground                              # blocks; see the per-harness table below
mux-job status [tests] [--json]
mux-job log tests --lines 80
mux-job stop tests
mux-job clean [tests] [--keep-files]
mux-job prune [--dry-run]
```

- `run <name> [--cwd DIR] [--keep-open] [--notify] [--workspace SESSION] -- <command>...` opens window
  `job-<name>` in your session without taking focus (the session of `$REX_BLOCK`; outside a Rex
  terminal pass `--workspace`), runs the runner (`mux_rex/job.py runner`) through your interactive
  login shell and returns at once with the log and result paths. The name is lowercase kebab, at most
  28 characters; `--cwd` defaults to the current directory. A name whose job still runs is refused; a
  finished one is replaced (its window, if still open, is closed and its files are overwritten), except
  one owned by another lane that is still open (below): that is the lane's evidence, so `run` refuses,
  names the lane and suggests a free name (`tests-2`). A window labeled `job-<name>` it has no record of
  is refused, as `mux-service` does.
- Each record keeps who started the job, from the environment only: the owner lane (`LOOMATIC_LANE`), its
  generation (`LOOMATIC_LANE_GENERATION`, when set) and the owner pane (`REX_BLOCK`; on Herdr
  `HERDR_PANE_ID`). A lane counts as open while this machine's lane state directory holds its start
  record (`<lane>.lane`) or its mirror (`<lane>.mirror`), by name: `lane resume` restarts a lane with a
  new generation and its earlier jobs stay its own. A lane re-runs its own names, and the coordinator
  (outside any lane) the names it owns; a record without an owner lane (the coordinator's, or one
  written before owners were recorded) is never guarded.
- A job with an owner lane runs, on Rex and Herdr alike, with that lane's markers and exec-time guard
  (`LOOMATIC_LANE`, no capability, `LOOMATIC_LANE_SERVICE`, the shims first on PATH, the pre-push hook), as a
  service started from a lane does, whatever the fresh window or tab gave it; so a script the job runs meets
  the lane's refusals, forge-task's lane check included, and the `--keep-open` shell after it keeps them.
  When that guard cannot be set up the runner runs nothing and opens no shell (exit 126, fail closed).
- A lane's jobs follow the lane (`mux_lane/lane_jobs.py`), on the machine the lane runs on:
  - `lane close` refuses while the lane owns a running job, naming each (name, duration, summary);
    `--stop-jobs` stops them first (`mux-job stop`, then the close). Once the lane's pane is closed and
    before its record or mirror is released, its done jobs are deleted and its failed, stopped and gone
    ones are moved whole (rename, else a full copy; `.json`, `.log`, `.log.1`, `.result`) into
    `<state dir>/lane/<lane>/jobs/<name>/` (0700; `<name>-2` when that name is there already), so
    the evidence follows the lane directory's prune (`lane prune`, 14 days after the release). The close
    prints what went where. A finished job whose `--keep-open` window is open (or cannot be checked) is
    left alone and named. A `--machine` lane's jobs are handled there by the peer's guarded close
    (`close-mirror` with `jobs` in its payload, advertised by `remote version` as `lane_jobs`, no protocol
    change); a peer before it closes as before, and the close says its jobs there were left as they are.
  - `lane suspend` leaves the lanes' jobs as they are (a resumed lane keeps them: owners match by name).
  - `lane status` prints a `jobs:` line under each lane that has any (`--json`: `jobs`), and one footer
    warning per machine only for orphaned jobs (their owner lane is no longer open there) or failure
    windows left open (a failed, stopped or gone `--keep-open` job whose window is still open 4 h after it
    ended, `LANE_JOBS_LONG_OPEN_H`). A remote lane's jobs come in its machine's `status-batch`.
  - `lane watch` adds one passive `Jobs:` line to its closing summary (the told lanes' jobs, read when the
    summary is written); job events never wake it.
  - Tests: `LaneJobsTests` and `LaneJobsUnitTests` in `scripts/test_lane_close.py` (close, `--stop-jobs`,
    the archive, status, the watch note, the Herdr generation), the remote close, an older peer and remote
    status in `scripts/test_lane_machines.py`, and suspend in `scripts/test_lane_suspend.py`.
- The runner gives the command the terminal in its own process group (a Ctrl-C typed in the window
  reaches it), `/dev/null` as stdin (a job runs unattended: a command that checks for a terminal on stdin,
  such as the bootstrap's sudo deferral or a prompt, gets none and an end of input instead of waiting on a
  window nobody watches) and its stdout and stderr, merged, on a
  pseudo-terminal of their own, so the command sees a terminal: it colors and line-buffers its output
  as in a shell (Python, most CLIs block-buffer a pipe, which left the window empty until the end). That
  terminal has the window's size (24x80 without one) and follows it when the window is resized (checked
  every 0.2 s; the command gets SIGWINCH from the window itself). The runner copies the output to the
  window unchanged (colors kept) and to `<name>.log` as plain lines (`mux_job.core.LogText`): escape
  sequences and other control characters but tab removed, CRLF made LF, a carriage return starting its
  line over (a progress bar keeps its last state); a line still unfinished after a second (a prompt, a
  progress bar) is written as far as it is, and a carriage return after that starts a new line. There is
  no raw log and no `log --color`: the window has the colors, and `mux-job log`, the result file, `wait`,
  `job_wait`, the Pi `/jobs` view and the GPU kits read the same line-oriented text as before. The
  runner sets no color variable: a `NO_COLOR` in the window's environment (your shell's) reaches the
  command unchanged, and one set only by the caller of `mux-job run` does not (an agent harness that
  exports it would take the colors from every job). It does set `PAGER=cat` and `GIT_PAGER=cat`: on a
  terminal git, gh, systemctl and the like start a pager, which would hold an unattended job (a tool's own
  variable, such as `GH_PAGER` or `AWS_PAGER`, still wins over `PAGER`). If no pseudo-terminal is left,
  the output goes through a pipe as before.
  When it ends it writes `<name>.result`: exit code, duration, start and end, cwd, the log path, the
  last 20 output lines (from `<name>.log.1` too right after a rotation), and a last line `RESULT:
  done` (exit 0, neither stopped nor hung up) or `RESULT: BLOCKED exit N` (a job stopped by `stop`
  is `exit 143`, one whose window was closed by hand `exit 129`, a program not found `exit 127`; a
  stopped or hung-up job that caught the signal and exited 0 is `RESULT: BLOCKED stopped (exit 0)`
  or `gone (exit 0)`). Once the job's direct child exits, the runner drains the output for at most a
  second more, however fast it still comes (a process it left behind may hold its terminal open and keep
  writing, as `yes &` does); if one still does, its terminal
  closes and the job's process group gets SIGHUP, as in a closed terminal (with a pipe, such a process
  died of SIGPIPE on its next write). At the end the window closes by
  itself after the report, a failed job's too (the `error` report and, with `--notify`, its OSC 9
  first): `<name>.json`, the full log and `<name>.result` stay on disk (`mux-job log <name>`).
  `--keep-open` keeps the window whatever the exit: the runner execs your login shell for an
  interactive post-mortem, until `clean` closes it.
- The record keeps the runner's PID with its start time (`runner_started`, `ps -o lstart=` in UTC): a
  runner PID that is gone, or now another process (a reboot, a killed runner, the PID reused), makes the
  job `gone`, so `stop` never signals its recorded process group, `run` may reuse the name and `prune`
  expires it. A record from an older mux-job, without the start time, trusts the PID as before. `wait`
  checks the PID only (it spawns no process, so no `ps`): on a reused PID it waits until its timeout.
- Notices come from Rex: the runner reports with the program status protocol (OSC 7501,
  `app=mux-job`), and Rex's Program Activity shows and notifies them: `working` while it runs, `done`
  on exit 0, `error` on any other exit, `clear` on `stop`. With `--notify`, finish and failure also
  emit an OSC 9 terminal notification right beside OSC 7501, so job notices arrive as OSC 9 on their
  own; a deliberate `stop` stays quiet (`clear` only).
  Titles and messages name only the window (`job-<name>`) and the program plus at most one subcommand
  from the allowlist Pi's Herdr activity uses (`activity.ts`; `pnpm test`, `cargo build`; `env`, `lane-heavy`, `nice`,
  `timeout` and similar wrappers are looked through), never other arguments, which may hold secrets.
- `wait <name>... [--timeout-min N] [--foreground | --thread ID]` ends at the first of the jobs to
  finish, reporting any other that finishes within a second of it, or at the timeout (default 60
  min). It prints each finished job's result file and, for the others, a `Still running: ...` line
  with the command to wait on them. On Rex it watches its local state files directly (0 `rex events`
  processes spawned): on macOS via `kqueue` (`KQ_FILTER_VNODE`) on the parent state directory so an
  atomic `os.replace` of `<name>.json` wakes it immediately, and on Linux (or with
  `MUX_JOB_WAIT_STAT_POLL=1`) via a 0.25 s `stat()` poll on the watched state files, with a 5 s
  backstop for a runner killed without updating its record. Its modes and exit codes are `lane wait`'s:
  `--foreground` waits here and prints the outcome, implied in Claude Code (`CLAUDE_CODE_SESSION_ID`
  set and no Codex thread); without it the wait detaches and wakes the Codex thread (`--thread`,
  default `CODEX_THREAD_ID`) with `codex queue` (a failure is an OSC 9 notice on the remembered
  terminal on Rex, a Herdr notification on Herdr, and a line in `wait.log` either way). A foreground wait run as `... &` inside a compound command is refused (exit 1): its
  outcome would wake nobody. Exit 0 once an outcome is printed (finished, gone or timeout), 1 on a
  refusal or an unknown job, 2 on a usage error. Waiting is read-only: two waits on one job do not
  replace each other.
- `status` lists every job (or the named ones): running, done, failed, stopped or gone (its runner
  died, or its window was closed before it started), with the exit code, the duration and whether
  its window is open, and its owner: the lane, else the owner pane, else `-` (a record from before
  owners were recorded), tagged `(closed)` when that lane is no longer open here or `(pane gone)` when
  its terminal no longer exists (one check per pane). `--json` adds the paths, block, window and
  session, and `owner`, `owner_state` (`live`, `closed`, `pane gone` or null), `owner_lane`,
  `owner_generation` and `owner_pane`. `log` prints the last
  `--lines` (default 80; 0 prints everything, the rotated part first). `stop` checks the record first
  (skipping Rex calls when the job is already finished, stopped or gone), marks a running job
  stopping, sends SIGTERM to its process group, then SIGKILL after `MUX_JOB_STOP_S` (10) to any
  member still alive (even when the direct child already ended), waits up to `MUX_JOB_KILL_S` (5) for the
  group to go, and closes the window, then waits up to `MUX_JOB_STOP_RECORD_S` (3) for the runner to record
  the end; the runner
  records the stop (a job stopped while still starting never runs, and `stop` records it with exit
  143). `clean` closes the windows of finished jobs and removes their files (`--keep-files`: only
  the windows); a running job is left alone. Inside a lane (`LOOMATIC_LANE`) a bare `clean` touches
  only that lane's jobs and says how many of other owners it left; named jobs are cleaned wherever
  they belong, and the coordinator's bare `clean` still takes every finished job. Every `rex` call
  runs with `--autostart=false`.
- Expiry: `prune [--dry-run]` removes done jobs ended over 24 h ago (`MUX_JOB_PRUNE_DONE_H`) and failed,
  stopped or gone ones over 7 days ago (`MUX_JOB_PRUNE_FAILED_D`), then, while the records exceed 100
  (`MUX_JOB_PRUNE_MAX_JOBS`) or their files 1 GiB (`MUX_JOB_PRUNE_MAX_BYTES`), the oldest finished ones,
  done jobs before the others. It never touches a running job, an open `--keep-open` window, or a job
  whose window it cannot check; an expired job's window that is still open (not `--keep-open`) is
  closed first. `--dry-run` lists what would go. `run` and `clean` prune by themselves at most once an
  hour (the stamp is `.pruned` in the state directory; a line on stderr names what went), never
  `status`, `log` or `wait`; `MUX_JOB_AUTO_PRUNE=0` turns that off.
- State: `${XDG_STATE_HOME:-~/.local/state}/mux-job/rex/` (0700): `<name>.json`, `<name>.log` and
  `<name>.result`, all 0600. The log is capped at `MUX_JOB_LOG_MAX_BYTES` (64 MiB) in two halves: past
  half of it, the current log moves to `<name>.log.1` (replacing the older one) and a new log begins
  with a line saying so. `MUX_JOB_REX` names the `rex` CLI (default: `rex` on PATH, else Rex.app's);
  `run` passes `XDG_STATE_HOME` and the `MUX_JOB_*` knobs that are set to the window.
- Inside a delegated lane (`LOOMATIC_LANE`) `mux-job` works as anywhere: a job is not a lane, takes no
  lane budget and needs no capability. The [lane authority guard](orchestration.md#lane-authority)
  checks the command after `--` of `mux-job run` as if it ran directly, in its `--cwd` (as `env -C`).
- A job that daemonizes out of its process group (`setsid`, a detached server) escapes `stop`, as in
  `mux-service`: run servers as services.

Per harness: start the job with a plain shell call, then wait so that the harness keeps working and
wakes on the outcome.

| Harness | Wait | How the outcome arrives |
|---|---|---|
| Claude Code | `mux-job wait <name>` as a `run_in_background` Bash command (`--foreground` is implied) | the background command's exit notifies the session, mid-turn or idle, with the printed result |
| Pi | the `job_wait` tool (`{"jobs": ["<name>"]}`, [loomatic-core](pi-harness.md)) | a steer at the next tool boundary while Pi works, a new turn when idle; the turn does not end |
| Codex (shared app-server) | `mux-job wait <name>` (detaches; `--thread`, default `CODEX_THREAD_ID`) | `codex queue` wakes the thread |
| Codex (embedded, `--no-daemon`, lanes) | `mux-job wait <name> --foreground`, polled with long `write_stdin` waits | the command's output when it exits (`codex queue` cannot reach an embedded Codex) |
| Antigravity | `run_command` `mux-job wait <name> --foreground` with `WaitMsBeforeAsync` 500 | agy moves it to the background and wakes the agent with its output |
| A shell | `mux-job wait <name> --foreground`, or nothing | the output; Rex's Program Activity (Herdr: a notification) tells `done` or `error` either way |

Native background features stay for what they are good at: Claude Code's `run_in_background` and
agy's async `run_command` host these waits (and `lane wait --foreground`), and Ctrl+B rescues a
foreground command that turned out slow. Plan long jobs as `mux-job` from the start.

Tests: `scripts/test_mux_rex_job.py` (a fake rex whose windows really run the runner and assert
`--autostart=false` with 0 `rex events` spawned; tests both kqueue parent-directory watching and stat-poll
watching, record-first `stop`, `--notify` OSC 9 + OSC 7501 notices, failed jobs
closing their window, owners, the lane-scoped `clean`, the overwrite guard and `prune`).

### mux-job on Herdr

`mux-job` in a Herdr pane (or with `MUX_BACKEND=herdr`) runs `herdr-job` (herdr component), which runs
`mux_herdr/job.py` from the mux library. The commands, options, result file, exit codes, stop rules and
lane behaviour are the ones above; its messages and result file say `mux-job` too. What differs:

- `run` opens tab `job-<name>` (its pane labeled the same) in your workspace without focus: the
  workspace of `$HERDR_PANE_ID`, else `--workspace` (an ID, or a unique label as Rex takes a session's).
  Herdr opens a tab only on a shell, so `run`
  types one line there, `exec env <state and knobs> <python> -B mux_herdr/job.py runner <name> --token
  <t>`: the runner replaces the shell (same PID) and reads the command from the job's record, so the
  command is never typed (no line-length limit, no arguments in the shell's history). A Ctrl-C typed
  before the shell has run that line is the shell's, not the job's. A pane labeled `job-<name>` with no
  record is refused.
- Notices: while the job runs, its pane's metadata title (source `loomatic:mux-job`) names it and the
  program; when it ends, a Herdr notification says done (exit 0, sound `done`) or failed (sound
  `request`), so it reaches SSH clients too; a stop shows nothing. `herdr-job run --notify` is
  accepted and is a no-op because Herdr already notifies. Herdr shows no state for a pane that is not
  an agent: [the gap](#parity-between-rex-and-herdr).
- `wait` watches the job records as on Rex (`mux_job.core.StateFileWatcher`: kqueue, else the 0.25 s stat
  poll; no Herdr connection), with the same 5 s backstop for a tab closed before its runner wrote.
  A pane that `herdr-layout` moved (a new pane ID) is found again by its label and shell PID, and the
  record follows it; the runner finds its own moved pane the same way for its title and its auto-close.
  (Herdr 0.9.5 still answers a moved pane's former ID with the pane as it is now; the record then takes
  its current IDs.)
  Herdr reuses pane IDs (`w1:p2` again after a restart), so no close, title or status trusts an ID alone:
  the pane must carry the label `job-<name>` and the recorded shell PID (the runner's), else it is not the
  job's and is left alone. A `codex queue` that fails is also a Herdr notification (first and last lines of
  the outcome).
- State: `${XDG_STATE_HOME:-~/.local/state}/mux-job/herdr/`. Knobs are `MUX_JOB_*`, one name as on Rex;
  `MUX_JOB_HERDR` names the `herdr` CLI.
- A failed job's tab closes after its failure notification, as on Rex. The owner pane is `$HERDR_PANE_ID`
  (`pane get` tells whether it is gone). Lane start exports `LOOMATIC_LANE_GENERATION` on Herdr as on Rex,
  so a Herdr lane's jobs record their generation too.
- No `--machine`: run `mux-job` on that machine, as on Rex.

Live on Herdr 0.9.5 (2026-12-05, before failed jobs closed their tab): success with auto-close, failure
keeping the tab, `stop` killing the group (grandchild included), Ctrl-C (exit 130), a tab closed by hand
(exit 129, `gone`), and a wait woken by an event about a second after the job ended. Tests:
`scripts/test_mux_herdr_job.py` (a fake herdr whose tabs run a shell that execs the typed line; a fake event
bus on a Unix socket).

## lane on Rex

`lane` on Rex is the lane engine with Rex as its process backend, as on Herdr: the same commands,
options, records, briefs, waits, ledger and release (one package, the lane engine `mux_lane`, with a backend
seam in `mux_lane/backend.py`: the `LaneBackend` Protocol that `backend_herdr.py` and `backend_rex.py` implement). A Rex session is the workspace, a window the tab, a block the pane.
What it prints names itself and its multiplexer: every hint says `lane <command>`, a lane's messages
begin "Rex lane <lane>" (`mux_label()`, the lane's backend) and a watch's "Rex watch". Help, the
brief's standing rules and the re-arm hints name `lane`, `lane-heavy` and the `LANE_<X>` settings
(`mux_lane/texts.py`; `tool_words` only names the launcher's multiplexer). State lives in
`${XDG_STATE_HOME:-~/.local/state}/lane/`, and a peer is called as `lane remote`.

- **The record decides.** A lane's start record names its backend (`"backend": "rex"`; a record
  without one is a Herdr lane). Every command on an existing lane goes through that backend, whichever
  launcher runs it: `lane read` on Herdr works on a Rex lane, `lane status` on Rex lists Herdr lanes. A new lane
  and a call that names no recorded lane use the launcher's backend. `--machine HOST` runs the lane on
  a Rex host (below).
- **Start.** `lane start` opens a window labeled after the lane in your session (the one holding
  `$REX_BLOCK`; else `--workspace SESSION`), without focus, labels its block the same, and passes the
  lane's environment with `rex window new --env`: `LOOMATIC_LANE`, `LOOMATIC_LANE_ALLOW`,
  `LOOMATIC_LANE_GENERATION` and the harness defaults (a lean Claude lane). The window runs
  `mux_rex/lane_runner.py` through your interactive login shell. The runner waits for the lane's start
  record with its generation (`LANE_START_READY_S`, 30 s; without it, it exits and the window closes),
  runs the harness (the CLI the login check ran) as the terminal's foreground job, and when it exits
  clears the block's program status and execs your login shell: the block stays, like a Herdr pane, and
  a harness restarted there is still the lane for the authority guard.
- **State.** The harnesses report it themselves (OSC 7501), read with the block's `program_status`
  and followed on `rex events --all --json` (all sessions: a block keeps its ID when it moves):

  | Harness (`app`) | Reports (live, 2026-12-05) |
  |---|---|
  | Claude Code (`claude-code`) | `idle` at startup, `working`, `done`, `blocked` with `kind` and the dialog text (its workspace-trust dialog is `blocked`, `permission`, "trust this folder") |
  | Codex (`codex`) | `idle` at startup, `working`, `done` (root records, like the others) |
  | Pi (`pi`) | `idle` at startup, `working`, `error` with the provider's message |

  `error` is a settled lane with a harness failure (`failed`, with the message). `blocked` wakes a
  wait or watch at once with the dialog text, and a send to a blocked lane is refused with it. With no
  report, the runner's shell in front (or no process left in a block Rex keeps open) means the harness
  exited (`gone`), Claude's trust dialog or a Codex startup dialog on the screen (not the scrollback)
  means `blocked`, else `unknown`. A harness that reports nothing at startup is ready once its screen is
  still for `LANE_REX_QUIET_READY_S` (3 s); one that exits at startup fails the start at once. Each round
  of the start (an event of the block, at least every half second) asks `program_status` and, while
  nothing reports, one `process` and one `capture`.

  Only the root record (no `id`) is the harness's state; child records (Claude's background tasks, Pi's
  `lane_wait`/`job_wait`) never decide a lane. Stream rules: a root report on the stream is
  judged as it comes, with no rex call; a child record, or a removal naming only child ids, costs nothing;
  a removal naming the root (`""`), no ids or an unknown shape, a process change, an exit, a closed block or
  a destroyed session (`session_destroyed`: Rex sends no `block_closed` for a session kept for undo) looks
  again (`program_status`, then the processes and screen). A report strictly older than the block's last
  look (its `updated_at`) is dropped, so a queued stale `idle` never ends a wait; an equal one is kept (Rex
  writes nanoseconds, which Python's `datetime.fromisoformat` truncates to the microsecond). A wait that
  hears nothing looks again every 60 s (`LANE_FILE_BACKSTOP_S`): a burst of 20 tool reports and the
  final `idle` cost one look.
- **Send.** One `program_status` before the paste (no look before it: Rex has no agent name to give back;
  a harness with no report is looked at from that record on, with its processes and screen), the session
  from the start record (no `block inspect`), the stream's readiness probe (`whoami`) kept.
  A prompt is pasted (`block.event` paste, so a multi-line brief stays one input), then Enter
  after `LANE_REX_PASTE_SETTLE_S` (0.3 s; enough for Claude Code, Codex and Pi live), then the send waits
  up to `LANE_REX_SUBMIT_S` (60 s) for the harness to report work, stop on a dialog or exit on the prompt:
  on the stream that report decides with no rex call (a look every 5 s of silence; another root report
  counts only when strictly newer than the one read before the paste). What it showed is the
  send record's `submitted` (`working`, `blocked`, `exited`, else `unconfirmed`); a confirmed one lets a
  later wait skip its 20 s resume phase (orchestration.md, as on Herdr).
- **Waits.** Event-driven: the stream is queued, so a burst of reports is never lost. A watch that wakes
  on one lane waits up to a second for the others' news and reads every lane again before it reports,
  so lanes that finish together are reported together; a result delivered once is not news again, and
  a later one is (delivery is per send, even with the same text). Without the stream (no server, an old
  rex, a stream that carries nothing within 3 s or ends mid-wait) the waits poll, as on Herdr without
  its event bus. A watch keeps one `rex events` across its rounds and the sends to its lanes,
  judges a lane (its result file and checkpoints) only when what is seen of it changes, those files' stats
  changed, or a backstop or grace falls due (a working lane reported working again costs no read), checks its lanes' records by
  their stats every `LANE_WATCH_TICK_S` (10 s) and at each event, and wakes at once on another
  machine's news (a pipe its threads write to), not at the tick; polling, it opens no stream at all.
  `--coalesce-s` batches summary checkpoints the same way on Rex and Herdr, streamed or polled.
- **Across backends.** A lane is driven through the backend its record names, whichever launcher runs:
  `lane status` and `close` judge a Rex lane on Rex and a Herdr lane on Herdr, whichever backend runs them. A coordinator
  pane is judged on its own multiplexer by its ID (`block:…` is Rex), so a lane whose coordinator still
  lives is refused `close` to any other caller without `--take-over`, from either launcher, and `send`, `allow`,
  `brief` and `put` go through the gated `lane_ownership` guard the same way, on Rex and Herdr alike (a
  `--machine` lane's `send` is judged on its own machine too, from its mirror record;
  [orchestration](orchestration.md#lane-ownership)). One writer per
  worktree and the lane budget count the live lanes of both, and the budget their live coordinators and
  mirrored lanes too ([lane start admission](orchestration.md#heavy-commands-and-machine-load)).
- **Sub-coordinators.** A coordinator lane (`lane start --role coordinator`, from a root) is engine-level: its
  grant (its own record, by name, pane and generation, bound to the caller's process tree through the record's
  `multiplexer` route as the exec-time guard binds a lane), its depth and scope (its lanes' `coordinator` pinned
  to its own pane, `--take-over` refused), the status tree and `close --cascade` work the same on Rex and Herdr, locally and with `--machine` (the mirror carries `depth`, `parent` and
  `orchestrate`); [orchestration](orchestration.md#sub-coordinators-coordinator-lanes).
- **Gated guards.** A new restriction is gated by `guards.guard_mode(key)` (`mux/lib/mux_lane/guards.py`):
  `MUX_GUARD_<KEY>` for one call, else `[guards] <key>` in this machine's `mux/config.toml`, else `warn`
  (proceed, one line, recorded in the lane history); `enforce` refuses with its way through, `off` is silent.
  The same on both backends; `lane_admission` and `lane_ownership` use it.
- **Close.** `rex block close`, checked gone; the record is released with its generation as on Herdr.
- **Notices.** Rex has no notification call: what Herdr shows as a notification (a checkpoint, a refused
  async wait, a Codex thread a wait could not wake) is an OSC 9 notification on the caller's terminal, and a
  line on stderr. The caller's terminal is its Rex block's: the controlling terminal of the program
  Rex started in `REX_BLOCK` (`rex block call process`), when that program is an ancestor of the lane
  command, so Rex turns it into a desktop notification for that block and never a harness's own tool pty
  sees it (agy, Codex's `unified_exec`). When Rex cannot say, it is the outermost terminal of the contiguous
  run up the command's chain (past a shell tool's terminal-less commands, the tool pty, the harness and the
  block's program, below the Rex server); when Rex names a program that is not an ancestor, none. It is
  looked for only on a Rex terminal: `REX_BLOCK` set, no Herdr (`HERDR_ENV=1`, `HERDR_PANE_ID`), tmux,
  screen or zellij in between and no other `TERM_PROGRAM` than Rex's; a Herdr pane, an SSH session Rex does
  not vouch for or another terminal gets no OSC 9. A wait that detaches remembers the terminal first
  (`MUX_NOTICE_TTY`, which also names a terminal explicitly, or `none` for no terminal notice: the hermetic
  checks set it) with its anchor (`MUX_NOTICE_TTY_ANCHOR`: pid and start time of the block's own program);
  the detached wait writes there only while that process still runs on that terminal, since a closed block's
  device path is soon another terminal's. The write is the whole OSC 9 sequence (at most 400 bytes of text,
  waiting up to a second for a busy terminal) to a character device this user owns. A notice no terminal
  took (a remote command over SSH, a detached wait whose block closed) keeps only its stderr line (and a
  detached wait's `wait.log`); nothing is spooled for later. Rex's own Program Activity still shows each
  lane's `blocked`, `error` and `done`.
- **No autoname.** Rex titles each tab after its program, and `lane start` labels a lane's window and
  block, so Herdr's autoname plugin has no Rex counterpart.
- **Hand-made tabs are not lanes.** A Rex tab you open yourself (`rex window new … -- claude`) carries
  no `LOOMATIC_LANE`, so the lane authority guard does not apply to it and no lane command knows it.
- **On a Rex host (`lane start --machine HOST`).** HOST is a Rex host (`rex hosts`; set
  one up with `rex server install --label HOST ssh://USER@HOST`) with an `ssh://` endpoint. The lane's
  block lives on that host's Rex server and outlives this machine: every call about it (window, status,
  events, paste, keys, capture, close at rollback) goes there with `rex -S HOST --timeout=15s`
  (`LANE_REX_HOST_TIMEOUT_S`); the caller's own block is always asked here. The rest is the Herdr
  remote path, over SSH to the host's `lane remote`: preflight (login and cwd checked there; it
  also names the host's Python, lane runner and harness), the mirror record (`"backend": "rex"`, which
  the runner there waits for and the authority guard reads), waits and watches (followed on the host's
  own `rex events`), read, result, put, allow and the guarded close with release evidence. A peer whose
  `lane remote version` lacks `rex_mirror` is refused (sync the mux component there), and one
  whose preflight `rex` record lacks `guard_checked` (a lane runner that would start the harness without the lane's
  exec-time guard) is refused before anything is created (sync the mux component there).
  The window opens in the host's session named like yours (created, with the lane as its first window,
  when missing; `--workspace` names one there), and the runner checks it runs in the lane's cwd (`--cwd`:
  Rex starts a terminal in the home directory when `-c` names no directory). A host that does not answer
  is rex's exit 4 within the timeout (`rex_host_unreachable`; rex never falls back to another server);
  SSH down is `unreachable`, as for a Herdr machine; neither releases the record. The host's Rex is the
  Linux `rex` pin (`config/bootstrap.toml`); the machine report names a drift.

The tuning variables are `LANE_*` ("Lane settings" above):
`LANE_REX` names the `rex` CLI (default: `MUX_SERVICE_REX`, then `rex` on PATH, then the one in Rex.app). Every rex call runs
with `--autostart=false`. Tests: `scripts/test_lane_rex*.py` (a fake rex with a host, a fake agent, and a fake
ssh for lanes on a Rex host; the fakes are `scripts/fake_mux_fixtures.py`'s).

### SSH to a lane's machine: ControlMaster

Every SSH call of the lane tooling to a saved machine (a Herdr machine or a Rex host) goes through
`mux_shared.ssh_argv`, which applies one multiplexing policy:

- **Short calls share a master.** `ControlMaster=auto`, `ControlPath=<dir>/%C` and `ControlPersist=60`
  (`SSH_CONTROL_PERSIST_S`): the first call's ssh backgrounds a master connection, the next ones to the same
  machine open a session on it, and the master exits 60 s after its last session. A remote start's 10 calls
  pay one handshake instead of 10 (about half the start's time on a local network); consecutive `lane status`
  or `lane read` calls keep reusing it. Past sshd's `MaxSessions` (10 by default) a call falls back to a
  connection of its own, with a notice on its stderr.
- **Held streams have their own connection.** `lane remote watch` (a remote lane's wait) and
  `remote lanes` (a coordinator's `watch`), and `herdr-service --machine` (the user's command, which may
  wait): `ControlMaster=no` with `ControlPath=none`, so they never use a master, even one `~/.ssh/config`
  names. A held stream never takes one of the master's sessions, and a master that ends (its persist
  timeout, a dead link, `ssh -O exit`) never cuts it. Closing the local side still ends the remote watcher
  within about a second, with or without a master (checked live on a Linux machine, 2026-12-08).
- **Socket directory.** `${XDG_STATE_HOME:-~/.local/state}/mux-ssh` (mode 0700), or `/tmp/mux-ssh-<uid>`
  when a long HOME would push the socket past the Unix socket address limit (104 bytes on macOS, with the
  `.<16 random>` suffix ssh binds first; `%C` is 40 hex digits). Either must be a real directory of this
  user, mode 0700; with neither the calls run without multiplexing.
- **Not multiplexed:** `forge-task finish` pins a connection of its own too (`ControlMaster=no`,
  `ControlPath=none`: two short calls per machine, in parallel across machines, then the long post-merge
  command); the machine report and `check_all.py --machine` (one call per machine) keep their SSH options
  as they were. A master would save at most one handshake per machine per run.

A master is an ordinary `ssh: <path> [mux]` process: `ssh -o ControlPath=<dir>/%C -O check <target>` shows
it, `-O exit` ends it (sessions on it end too). To debug a call, add `-v -E <file>`: with `-v` alone the
backgrounded master keeps logging to the caller's stderr, so a captured call waits for it to exit.

### Lane guard on Rex

Retired and removed (#141). Herdr's laneguard plugin runs on each pane state change; Rex runs no hook then,
and an `init.lua` action cannot wait for one, so a supervisor (`mux_rex/lane_guard.py`, `lane guard`) once
followed `rex events` and ran laneguard's checks on Rex. It had been off by default since coordinators arm
their waits and watches; with it went its opt-in extras (the `LANE_STALL_S` stall notice, the
`notices.jsonl` spool, the root notifier's `fallback_s` fallback). On Rex: armed `lane wait`/`watch` tell a
lane's coordinator, `mux-job` and `mux-service` runners notify on the caller's terminal (OSC 9), a service
window closed by hand is recorded by its own runner and shown by `mux-service list`, and the harness hooks
notify the user ([notify.md](notify.md)). laneguard keeps its multiplexer seam (`MUX`), so a Rex server hook
could drive it again (capability table). `lane guard` now only says it is retired, names the stop command
and exits 2; a `lane-guard` service left running from before is stopped with `mux-service stop lane-guard`.
The installed `~/.local/lib/mux/mux_rex/lane_guard.py` is retired by fingerprint on the next mux sync
(`config/retired-paths.json`): an exact copy moves into the bootstrap backup, an edited one stays and is
reported.

## Break-glass handoff (`mux handoff`)

`mux handoff [OPTIONS] [TARGET]` moves a running coordinator session between Rex and Herdr from the
CLI alone, including over SSH with no GUI focus. Run it from SSH or another terminal, not from inside
the coordinator pane being stopped.

```bash
# Dry run (default): prints planned source, target, cwd and redacted command; mutates nothing
mux handoff block:<id>
mux handoff w1:p1 --adopt-lanes

# Execute: preflight target, stop source gracefully, verify gone + record cleared, start 1 instance
mux handoff block:<id> --yes --adopt-lanes
mux handoff w1:p1 --to rex --workspace project --yes --adopt-lanes
```

- **Target resolution.** `TARGET` is a Rex block ID (`block:...`), a Herdr pane ID (`w1:p1`), a
  unique block/pane label or Herdr agent name, or omitted to use `$REX_BLOCK` / `$HERDR_PANE_ID`.
  `--from rex|herdr` and `--to rex|herdr` override inference (`--to` defaults to the other
  multiplexer). `--workspace <id-or-label>` picks an explicit target session or workspace; otherwise
  `mux handoff` matches the source session/workspace label or creates a new unfocused
  session/workspace with that label.
- **Resume sources.**
  - **Rex -> Herdr (first class, break-glass):** reads `rex block call -b <block> program_resume_records`
    and requires a record with both `chosen: true` and `trusted: true`, plus `cwd` and `command`.
    Trusted Rex `env` values pass through Herdr's `--env` flag (never printed in dry-run, JSON or
    error output).
  - **Herdr -> Rex (first class):** reads `agent_session` (`agent`, `kind`, `value`) and `cwd` from
    `herdr agent get` / `herdr pane get`, rebuilding the harness resume command (`claude --resume`,
    `codex resume`, `pi --session`, `agy --conversation`) from `agent_session` without original CLI
    flags or env.
- **Dry run and redaction.** Without `--yes`, nothing is mutated (no keys sent, no tabs/windows
  created, no lane records edited). Both dry-run and execution output (plain text or `--json`) print
  only allowlisted argv flags (replacing unknown flags, their values and extra positionals with
  `<redacted>`) and omit environment variables completely.
- **Execution (`--yes`).** Before touching the source, `mux handoff` verifies the working directory
  exists and the target multiplexer/workspace is reachable. It then sends `ctrl+c` (following up with
  a second `ctrl+c`, and `ctrl+d` only if the source process is still running after a brief poll),
  polls until the source process has exited **and** its resume/status record (`program_resume_records`
  + `program_status` on Rex; `agent_session` + `agent get` on Herdr) has cleared within `--grace`
  seconds (default 10 s, env `MUX_HANDOFF_GRACE_S`), and only then starts **exactly one** unfocused
  resumed instance (`--no-focus` on Herdr, `--focus=false` on Rex) in the same `cwd`.
- **Lane adoption (`--adopt-lanes`).** After the target starts, updates `coordinator` (and
  `coordinator_workspace`) on every local `*.lane` record owned by the source coordinator in one
  atomic `mux_lane.state.records_locked()` hold (remote `.mirror` records keep the old coordinator
  field, which remote machines do not judge). Re-arm any active `lane wait`/`watch` from the resumed
  coordinator afterwards.
- **Four explicit refusals** (non-zero exit, zero mutations, no target started):
  1. inside a delegated lane (`LOOMATIC_LANE` set);
  2. targeting a delegated lane block/pane (matching a `.lane`/`.mirror` record or running
     `lane_runner.py`);
  3. missing or untrusted resume record / missing or unsupported `agent_session` (prints the harness's
     manual resume command instead);
  4. source process still alive or resume/status record still present after `--grace` (never starts a
     duplicate second instance).

Tests: `scripts/test_mux_handoff.py` (fake rex with `fake_rex_hygiene.py` and fake herdr, including
`pane report-agent-session` -> `agent get` round-trip).

## Suspend and resume (`lane suspend`, `lane resume`)

Maintenance that needs zero running lanes (a harness, Rex or Herdr upgrade, a server restart, a
reboot) suspends every lane and coordinator and brings them back afterwards, each on its own
multiplexer or all on the one `--to` names. It shares its core with `mux handoff`: the per-kind resume arguments
(`mux_lane/sessions.py`), the coordinator's resume record, graceful stop and start
(`mux_dispatch/handoff.py`). There is no "suspended" record state: suspend closes each lane the normal
way, resume starts it again.

```bash
lane suspend --all                          # dry run: the plan, nothing stopped
lane suspend --all --yes [--wait-settled 120] [--interrupt] [--skip-unresumable] [--exclude-self]
lane resume                                 # dry run
lane resume --yes [--to rex|herdr]
lane start <name> --kind claude --cwd <path> --resume <session>   # one lane, on its own
```

- **`lane start --resume <session>`.** The harness resumes that session: `claude --resume`,
  `pi --session`, `codex resume`, `agy --conversation` (never `--last`/`--continue`, which can pick
  another session in the same cwd). Every other flag (access, model, effort) comes from the start, never
  from a reported command. The start record keeps `resume`, `model` and `effort` (additive fields);
  the log, the ledger (`"resumed": true`) and the output never show the session ID.
- **Preflight (before anything stops).** A Rex lane's session comes from its block's
  `program_resume_records`: a lane's record is untrusted (`untrusted_reason: "wrapped"`, the lane
  runner wraps the harness) and still names the session. Codex and agy write no OSC 7577, so Rex keeps
  no session for them: a Codex or agy lane's on Rex comes from the lane session hook
  (`mux/lib/lane_session.py`, below), the `<lane>.session` of this lane's generation and kind. A Herdr
  lane's comes from its agent's `agent_session` (`herdr agent get <lane>`, else in its recorded pane
  while no other agent is named there): the `{agent, kind, source, value}` Herdr learned from the
  harness's hook or report, used only when its `agent` is the lane's kind and its `kind` is `id` or
  `path` (all four harnesses report one on Herdr). Else, on either, the session its start resumed. A
  Rex coordinator needs a chosen and trusted record, a Herdr one an `agent_session`, as for `mux
  handoff`. A lane or coordinator without any session reference is refused (exit 1, "not a lane
  result"), naming why and the manual resume command (in the lane's cwd: `codex resume <session-id>`,
  or `codex resume` for the picker; `agy --conversation <conversation-id>`). `--skip-unresumable`
  leaves those running and suspends the rest. For Herdr maintenance alone, `herdr update --handoff`
  keeps the PTYs and needs no suspend.
- **The lane session hook** (`~/.local/lib/mux/lane_session.py`, mux component). Codex hands its
  session to a SessionStart hook (`session_id`) and agy its conversation to a PreInvocation hook
  (`conversationId`): the same fields Herdr's own integration reads. The orchestration component adds
  the Codex hook to `~/.codex/hooks.json`, the antigravity component the `loomatic-lane-session` group
  to `~/.gemini/config/hooks.json`. Inside a lane the harness runs it in the lane's environment, and
  it writes `<state dir>/<lane>.session` (0600, atomic: harness, session, cwd, generation, pane) only
  when the lane's record here (start record or mirror) has this `LOOMATIC_LANE_GENERATION` and this
  harness as its kind, the harness is the lane's own (a harness started from the lane's tool shell
  inherits its parent's `CODEX_THREAD_ID` or `ANTIGRAVITY_CONVERSATION_ID`, which differs from its own:
  Herdr's Codex hook makes the same test) and the ID is one safe argv word. A newer report replaces it
  (Codex's `/clear` or `/new`; agy reports before every model call, so a lane that never ran a turn has
  none). Outside a lane it returns at once without Python; it never refuses or fails the harness. The
  harnesses' own stores (`~/.codex/state_5.sqlite`, agy's `conversation_summaries.db`) are never read:
  by cwd and time they cannot tell two sessions in one worktree apart, and `codex resume --last` /
  `agy --continue` can pick the wrong one. A lane on another machine keeps its file there: suspend asks
  that machine's lane engine for it (`remote session`, checked against the mirror's generation and kind);
  when it cannot answer, such a Codex or agy lane is refused (resume it by hand). Lanes started
  before the hook was installed have no file until their harness starts a session again.
- **Self-kill guard.** A caller whose own pane (`REX_BLOCK`, `HERDR_PANE_ID`) is a coordinator to stop
  is refused unless `--exclude-self`, which snapshots it and leaves it running.
- **Suspend (`--yes`).** Waits up to `--wait-settled` seconds for working lanes; still working: refused
  with nothing stopped, or with `--interrupt` sent Escape (then up to `LANE_SUSPEND_INTERRUPT_S`, 30 s,
  to settle; the resume prints a continue prompt for it). Then it stops the waits and watches armed on
  them, read again once they settled (each ends "replaced by a newer `lane suspend`", exit 5: not an
  event; a watch that also covered lanes left running prints the `lane watch` to re-arm for those now),
  writes the snapshot
  `<state dir>/.suspend/snapshot.json` (0600 in a 0700 directory: start-record fields, sessions,
  coordinators' commands with allowlisted flags only, no environment), closes each lane with a normal
  `close` (record released: Herdr's laneguard tells nothing; its mux-jobs left as they are, unlike `lane
  close`) and stops the coordinators last, as `mux
  handoff` does (Ctrl-C, verified gone: on Herdr its agent and `agent_session` cleared, its pane left
  holding its shell; only a coordinator whose lanes here all closed). The snapshot is written again once
  they are stopped, even when a step fails. A pending snapshot refuses a second suspend.
- **Unacknowledged results stay pending.** Suspend's `close` acknowledges nothing (`close_lane(...,
  ack=False)`; `lane close` still does). A result a wait or watch printed and nobody read is noted
  in the plan (`note: N result(s) not acknowledged yet: they stay pending after resume: <lanes>`, never a
  refusal), and the snapshot keeps that lane's delivery record (`<lane>.sent`, as `acks.py` reads it:
  send time, result file, delivered event, digest and line; no session ID) under `pending`, read again
  (under the records lock) once the waits it stopped have exited: each is waited for, 5 s at most, so one
  printing a result has flushed its delivery. Resume writes it back inside the lane's `start --resume`,
  in the records lock where the start checks its own new record and would remove `<lane>.sent`, before
  the lane runs, and notes the result file in that record (the delivery's file first, else the recorded
  one): `lane status` marks it `RESULT UNACKED` again, `lane watch` and `lane wait` refuse to arm (exit 2)
  until `lane result` reads it or `lane ack` acknowledges it, and resume says so (`<lane>: its
  unacknowledged result is pending again: read it with lane result <lane>`, or `lane ack` when no result
  file is known). A send or another start after that start is never overwritten. A result
  acknowledged while the lane is suspended (`lane ack` or `lane result` on it: its `<lane>.sent`, or an
  `ack` event after that delivery) is not owed again: resume says `its result was acknowledged while it
  was suspended: nothing pending`, and its dry run does not name it pending. A live check found
  the earlier close acknowledging it.
- **Resume (`--yes`).** Each lane and coordinator resumes on the multiplexer it ran on (the snapshot
  names it per entry; `backend` is null when they were mixed), or on the one `--to` names. Coordinators
  first: a Rex block found by its old ID or by label in its session's label whose resume record names
  the coordinator's session (Rex restored it) is adopted, even with `--to herdr`, as is a Herdr pane
  whose `agent_session` is a Herdr coordinator's session (resumed by hand); a coordinator the suspend
  did not stop (`--exclude-self`, a lane of it left open, a failed stop) is never started again: its
  block is adopted while it lives, and left to its owner once gone. Else exactly one is started, through
  the handoff core (on Herdr a new tab in the workspace labeled like its old one, else a new workspace).
  Then each lane, through `lane start --resume` (the lane runner, `LOOMATIC_LANE*`, a new generation,
  the recorded kind, model, effort, capabilities, branch (its worktree never switched) and machine, its
  coordinator in the one record it writes: the resumed one, or the one that kept running), in its
  session found again by label (on Herdr a Herdr lane's own workspace while its label still matches,
  else the workspace labeled like its Rex session or Herdr workspace; a coordinator's workspace only on
  its own multiplexer). A lane whose coordinator did not resume waits for the rerun. On Rex it closes
  the plain-shell blocks a restart leaves: a lane's old block by ID, or one with its label in its own
  session and its cwd, unrecorded, nothing but a shell or an exited program (never a block still
  starting, a same-label shell elsewhere or the caller's); a stopped coordinator's old block. On Herdr
  it closes the shell a stopped coordinator left in its old pane (no agent, nothing but its shell; never
  the caller's) once its new one started; a Herdr lane's pane was closed by the suspend. It prints `lane
  watch` per coordinator (for a lane whose coordinator is gone, `re-arm in your pane: ...`, naming the
  gone one: the lane reports to the caller now), `lane wait --until-file` for a wait that had a result
  file, and a continue prompt for an interrupted lane (with its result file); it never types into a
  coordinator's pane. Without `--yes` it starts, adopts and closes nothing ("would ..."); a coordinator
  it would start in a new workspace or session names it, and its lanes are planned there, as the real
  run puts them. The snapshot is saved after each start, so a rerun never starts one twice; a full
  resume archives it (`resumed-<time>.json`), a partial one keeps it for a rerun. A Rex or handoff error
  ends with a clean message (not a lane result), never a traceback.
- **Block IDs across a Rex restart** are not relied on: blocks and sessions are found again by label
  (and the coordinator by its session). Rex's native restore brings a coordinator back (trusted record)
  and a lane's block back as a plain shell (a wrapped harness never resumes).
- **Observed on Rex 1.0.1** (live check, 2026-12-08: a throwaway `rex server run --listen
  unix://DIR/rex.sock --state-dir DIR --restore --config DIR/init.lua`, fake harnesses that report OSC
  7501 and a signed OSC 7577 record as Pi does, no model). A clean `rex server stop` then `--restore`
  kept every session, window and block ID and label. Restored blocks drop their creation command (server
  log `not replaying creation options on restore`) and start the login shell, except one whose chosen
  record is trusted: a coordinator's block runs its `claude --resume <session>` again, same block. A lane
  still open across the restart (a suspended one's block is already closed) comes back as a plain shell
  in its cwd (`lane status`: `unknown`); so does a Codex lane left running by `--skip-unresumable`, whose
  harness is then gone (its record stays: resume it by hand, or `lane close` it). A coordinator started
  as its window's command (`rex window new ... -- claude`) closes its block when it stops: resume starts
  it in a new block, in a window labeled like the old one. `lane resume --yes` after a restart started
  the stopped coordinator, resumed each lane's session in a new block for it and archived the snapshot;
  after an unplanned restart, `lane suspend` took a lane's session from its start record (the session its
  `lane start --resume` named; its block a plain shell with no resume record) and `lane resume` resumed
  it.

Tests: `scripts/test_lane_suspend.py` (fake rex, lane runner, fake agent; a fake herdr for
Herdr lanes and coordinators and `--to herdr`) and `scripts/test_mux_handoff.py`.

## Files

| Source | Target |
|---|---|
| `mux/bin/lane`, `lane-heavy`, `mux-layout`, `mux-service`, `mux-job`, `mux` (one file under six names) | `~/.local/bin/` |
| `mux/lib/mux_dispatch/` | `~/.local/lib/mux/mux_dispatch/` |
| `mux/lib/mux_rex/` | `~/.local/lib/mux/mux_rex/` (the Rex backends, the lane runner, and `client.py`: the one Rex CLI client of the mux tools, which `rex` to run, `--autostart=false`, REX_BLOCK/REX_SESSION stripped on explicit block targets, and the PID identity helpers) |
| `mux/lib/mux_job/` | `~/.local/lib/mux/mux_job/` (mux-job's backend-neutral core) |
| `mux/lib/mux_service/` | `~/.local/lib/mux/mux_service/` (mux-service's backend-neutral core: the lifecycle of start, restart, stop, `--machine` and the hidden hooks, records and locks, knobs, exits and respawn backoff, the CLI parser and `list`; `herdr/bin/herdr-service`, herdr component, imports it) |
| `mux/lib/mux_layout_plan.py` | `~/.local/lib/mux/mux_layout_plan.py` (mux-layout's tree planner and the lifecycle of its commands, apply, offload, collect and gather, for both backends; `herdr/bin/herdr-layout`, herdr component, imports it) |
| `mux/lib/mux_herdr/` | `~/.local/lib/mux/mux_herdr/` (mux-job's Herdr backend; `herdr/bin/herdr-job`, herdr component, runs it) |
| `mux/lib/mux_lane/` | `~/.local/lib/mux/mux_lane/` (the lane engine `lane` runs, with its Herdr and Rex backends) |
| `mux/lib/mux_shared.py` | `~/.local/lib/mux/mux_shared.py` (atomic state files, SSH to a saved machine and its ControlMaster policy, a remote's `host/owner/repo` key, the exit-69 placeholder for an unimplemented combination, Rex notices on the caller's terminal, and the backends: their capabilities and each tool's seams) |
| `mux/lib/lane_authority.py`, `mux/lib/lane_auth/` | `~/.local/lib/mux/lane_authority.py` (the lane authority guard the harness hooks call) and `~/.local/lib/mux/lane_auth/` (its package: lexer, rules, exec-time shims and `lane-env`) |
| `mux/lib/lane_session.py` | `~/.local/lib/mux/lane_session.py` (the lane session hook: a lane's own Codex or agy session for `lane suspend`) |
| `mux/lib/mux_heavy.py` | `~/.local/lib/mux/mux_heavy.py` (the `lane-heavy` slot limiter, shared by both backends) |
| `mux/lib/mux_notify.py` | `~/.local/lib/mux/mux_notify.py` (the root notifier the harness hooks and `mux notify` call, [notify](notify.md)) |
| `mux/lib/mux_layout_presets.py` | `~/.local/lib/mux/mux_layout_presets.py` (the `mux-layout` presets review and ops, for both backends: [Layout presets](#layout-presets)) |
| `mux/skills/orchestration/SKILL.md` | `~/.agents/skills/orchestration/`, `~/.claude/skills/orchestration/` (the `orchestration` component, not this one: [orchestration](orchestration.md)) and `~/.gemini/config/skills/orchestration/` (the `antigravity` component) |

The launchers need the repository's Python (3.11+, for `tomllib`), as the Herdr tools do: started on an older
one (macOS's `/usr/bin/python3` through their `#!/usr/bin/env python3` line), each runs again on the interpreter
the bootstrap records (`~/.local/lib/loomatic/python3`), or stops with one line naming the fix. It runs again
once: the `LOOMATIC_PYTHON_REEXEC` marker it sets stops an old interpreter there (any pid, a forking wrapper
included), and a launcher on 3.11+ clears it, so `mux-service` or `mux-layout` on the Herdr backend, which
exec `herdr-*` (started again on the old `python3` by its `#!` line), runs that one again too. The lane shims run
the guard on the lane's `LOOMATIC_LANE_PYTHON`, else on that one, and refuse without either; a remote Herdr lane
computes its guard setup (`lane-env`) on the interpreter and guard the remote's preflight reported, and a remote that
reported none, or one without `lane_env_checked` (its `lane-env` predates the per-shim check and would export a shims
directory missing `git`), is refused before anything starts (never a `python3` on its PATH): sync that machine first.
Tests:
`scripts/test_mux_launchers.py`, `scripts/test_mux_handoff.py`, `scripts/test_mux_rex_layout.py`, `scripts/test_mux_rex_service.py`, `scripts/test_mux_rex_job.py`,
`scripts/test_mux_herdr_job.py`,
`scripts/test_lane_rex*.py`, `scripts/test_mux_notify.py`, `scripts/test_mux_herdr_library.py`. The Herdr library the
lane engine imports (`herdr_shared`, `herdr_events`) is this component's (`mux/lib`, in `~/.local/lib/mux`), so
`import mux_lane.api` works without the herdr component: a Rex-only machine needs only this component, and
`lane` runs the engine in-process on Herdr too (the former Herdr-named launcher in `~/.local/bin` is retired by
fingerprint, `config/retired-paths.json`).

The engine's closed sets of states are enums in `mux/lib/mux_lane/kinds.py`: `Outcome` (the verdict
`engine.judge` gives one observation of a lane), `Submitted` (what a send's submission showed) and `Delivery`
(where a send's result stands with the coordinator: none, predating acknowledgements, unacknowledged,
acknowledged). The string ones are `StrEnum`, so the records, events and rows that carry them stay plain
strings. A function that branches on one is an exhaustive `match` ending in `assert_never` (`waiting.outcome`,
`waiting.submission_confirmed`, `ledger.unacked`), and `scripts/check_lane_types.py` (in the gate) runs
basedpyright (the lsp-python dependency, opt-in with the nvim component; CI installs the same pin) over the modules
holding them, failing on any diagnostic, and proves its reach with a probe that leaves one member of each enum out;
without basedpyright on `PATH` it prints one `SKIP` line and passes on a workstation, and fails in CI (`CI` or
`GITHUB_ACTIONS` set), where a skip would leave every pull request unchecked. The watch's message and summary (`watching.py`)
still branch with `if` chains on the outcome.

Formerly the engine was a package in the herdr component's `~/.local/lib/herdr/`, the guard
`~/.local/lib/herdr/lane_authority.py` and the Herdr library `~/.local/lib/herdr/herdr_shared.py` and
`herdr_events.py` (retired by fingerprint by this component, with no fallback import from there). A leftover copy of
the former package shadows nothing (no code imports it) and can be deleted by hand. The shim that later stood at
the old guard path is retired by fingerprint (`config/retired-paths.json`): sync moves an exact copy into the
bootstrap backup and reports an edited one, which stays. Remote protocol 6 calls a peer as `lane remote ...`, with
the coordinator's `--backend`, and keeps lane state in `~/.local/state/lane/`; a peer speaking another protocol
refuses every op and names the machine to sync. There is no migration: lanes are closed before the cutover, and
the old `~/.local/state/` directory of the former engine is moved to `~/.local/state/lane` by hand on each machine
after its sync.

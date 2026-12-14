# Herdr preferences and agent integration

Two Herdr programs exist. This page is about the `herdr` TUI: a terminal multiplexer usable from any terminal or
SSH session, like tmux, and the one Loomatic orchestrates. Herdr's native macOS and iOS apps run on herdr-core, a
separate program with its own terminals and server, installed by the opt-in `herdr-app` component and not
orchestrated ([Herdr app and herdr-core](#herdr-app-and-herdr-core)).

Herdr 0.9.5 owns persistent terminals. One **workspace per project**, tabs for
views within it, panes for splits. A shell `cd` never changes its workspace.
Native layout remains unchanged; the selected theme is Dracula. Configuration is
not a tmux profile.

## Managed preferences

`herdr/.config/herdr/config.toml` syncs to `~/.config/herdr/config.toml` as a real
file. Conflicting files are backed up. The **whole config file** is managed;
future local edits are overwritten on sync, so put durable preferences in the
source after review. Remote machine profiles, sessions, logs and integration
hooks remain local. `HERDR_CONFIG_PATH` is an upstream runtime override; this
component intentionally manages the conventional path only.

The baseline is this repository's default set of Herdr preferences (change them in
`herdr/`):

- Dracula theme, with automatic theme switching off.
- Distinct static state **symbols**, not just colored dots and not animation.
- In-app (`herdr`) notification delivery instead of OS banners: it works the same
  locally and over SSH. Native active-tab suppression/delay still apply. Herdr
  is the only notifier.
- Onboarding completed.
- Pi's sidebar entry (`[ui.sidebar.agents.rows_by_agent] pi`) keeps Herdr's default rows and adds a dim
  third row, the `$activity` token that the loomatic-core package's `herdr-status.ts` reports: what Pi
  is doing and the waits it runs (the Herdr side of Rex's tab tooltip; [parity](mux.md#parity-between-rex-and-herdr)).
  Other agents keep the default rows.

No sound setting is managed: sound remains at its native default (off). Keys (except the
layout commands below), pane layout, sidebar grouping, new working directory,
update channel and restore likewise remain upstream defaults (currently Ctrl+b, native layout, spaces, follow,
stable, supported-agent restore). New projects still need a new workspace,
not only `cd` in a tab. Change preferences in Herdr and explicitly import the
reviewed config back into Loomatic; there is no live symlink or automatic capture.

```sh
python3 scripts/bootstrap.py install --yes --packages herdr --dependencies none
python3 scripts/bootstrap.py install --yes --packages herdr --skip-dependency-install
herdr config check
herdr server reload-config
```

Install selects only Herdr: in-app delivery needs no OS notification helper, so
`terminal-notifier` is no longer installed (an existing copy is left alone).

Bootstrap never launches, stops or reloads Herdr and never sends a notification.
`reload-config` applies preferences to the current server without terminating
panes. Some upstream preferences are startup-only; don't restart a server merely
to apply one while work is active. The optional native test emits an in-app
message with a sound (it is not proof of an OS banner):

```sh
herdr notification show "Herdr test" --body "Notification and sound check" --sound done
```

## Pane layouts on demand

Herdr has no tiling engine, so `herdr/bin/herdr-layout` (installed to
`~/.local/bin`) arranges the active tab only when the user asks. Its tree
planner is the mux component's `mux_layout_plan` (`~/.local/lib/mux`), shared
with `mux-layout` on Rex. The focused
pane is the main one and stays put; the others keep their order:

| Template | Result |
|---|---|
| `main-left` | main full height on the left; the others in a column on its right, wrapping into more columns when rows would drop under 20 |
| `main-top` | main full width on top; the others side by side below, in more rows when columns would drop under 80 |
| `grid` | every pane in an even grid, main first |
| `offload` | main alone in its tab; every other pane in its own new tab named after the pane's label (else its terminal title) |
| `collect` | the reverse: the panes of the tabs picked from the other tabs of the workspace come beside the main pane, as `main-left` around it |
| `gather` | every pane of the current tab goes beside a destination pane chosen from the other tabs of the workspace (a pane in another workspace is refused before any move), as `main-left` around it, and focus follows |

| Key (after `Ctrl+b`) | Action |
|---|---|
| `L` (Shift+l) | Popup menu with every template |
| `M` (Shift+m) | `main-left` |
| `O` (Shift+o) | `offload` |
| `C` (Shift+c) | `collect`: popup listing the other tabs (label · panes · agent status); keys toggle, Enter applies |
| `I` (Shift+i) | `gather`: popup listing the panes of the other tabs (tab · agent or title) to pick the destination |

Herdr 0.9.5 cannot reorder panes inside one tab (a same-tab `pane move` is a
no-op, `layout.apply` recreates panes and `pane swap` takes focus), so the
command passes the other panes through a transient holding tab, rebuilds the
target tree with `pane move` and sets proportions with `layout.set_split_ratio`.
Pane IDs, processes and the user's focus survive; re-applying the current
template only rebalances. Panes keep their tab order; only `collect` and
`gather` bring panes from other tabs, and they need no saved state because the
user names the tabs or the destination (`herdr-layout collect <tab>...` and
`herdr-layout gather <pane>` from a shell, each a full ID, a unique ID suffix or
a unique label; `herdr-layout --help` lists the commands). A tab name survives a round trip
through the pane's label. A failure from a key shows as a Herdr toast.
Agents never call it: the orchestration skill opens each delegated lane in
its own tab named after the lane's branch slug, which reads the same on a
desktop and on a phone, and the user collects lanes beside the coordinator when
they want a split view.

`herdr-layout review [FILE]` and `ops` (or `mux-layout`) open the layout
presets: a new tab with lazygit and Neovim, or btop, the mux-job logs and the services; every pane opens without
focus and a missing tool leaves a note in its pane
([mux](mux.md#layout-presets)). No key binds them.

## Root-only orchestration

Pi, Claude Code, Codex and Antigravity use separate roots through Herdr or Rex (peers, chosen per
machine, [mux](mux.md#backend-choice)) for all delegation,
not native subagents. The common orchestration component installs one
canonical skill into native discovery paths. Worktrunk places writers; Herdr
coordinates terminals; the coordinator owns authority, questions and acceptance.
See [root-session policy, migration and limits](orchestration.md). This
adds no scheduler, implicit paid calls or automatic permission handling.

The lane engine is the mux component's `lane` (in-process on Herdr and Rex;
`mux/lib/mux_lane`, installed in `~/.local/lib/mux`,
with the lane authority guard `mux/lib/lane_authority.py`). The Herdr library the
engine, `herdr-service` and `herdr-job` import (`herdr_shared`, `herdr_events`) is
the mux component's too (`mux/lib`, installed in `~/.local/lib/mux`). The former
copies the herdr component installed (`~/.local/lib/herdr/herdr_shared.py` and
`herdr_events.py`) and the former guard shim
`~/.local/lib/herdr/lane_authority.py` are retired by fingerprint
(`config/retired-paths.json`): sync moves an exact copy into the bootstrap backup and
reports an edited one, which stays.

The herdr component also installs two Herdr plugins: `autoname`
([naming](orchestration.md#naming-every-root-session)) and `laneguard`
([lanes nobody waits on](orchestration-coordination.md#lanes-nobody-waits-on)),
and the optional `via-mac-egress` helper
([borrowed network egress](orchestration.md#borrowed-network-egress)).

## Agent integrations

Herdr detects supported CLIs automatically. After its sync the herdr component
runs `herdr integration status` and, for each of Claude Code, Codex, Pi and
Antigravity whose configuration directory is in the home and whose integration
is missing or outdated, `herdr integration install <target>` against the
bootstrap home (nothing on a dry run; `LOOMATIC_HERDR_AGENT_SETUP=0`, or any
value other than `1`, skips the step). A current integration is never rewritten;
no Herdr or a Herdr error is a skip or a warning, never a failed install. Herdr's
Codex install adds `[features] hooks = true`, which the next Codex render drops
(the hooks run without it). A harness set up after the install gets its
integration on the next install, or by hand:

```sh
herdr integration status
herdr integration install claude
```

Claude's hook records the native conversation/session reference for restore;
state detection still comes from Herdr's screen detector. Restore after a server
restart can launch the agent again, subject to valid authentication and session
availability. Detach does not stop processes and is different from a restart.
No restart is needed to install the Claude hook; start a new Claude session.
The CLI owns integration versions; do not edit its generated hooks or copy them
into Loomatic. A Claude bootstrap sync preserves these hooks/settings entries.

## Everyday controls

Press `Ctrl+b`, release, then the second key:

| Key | Action |
|---|---|
| `q` | Detach; processes stay alive |
| `v` / `-` | Split right / down |
| `h j k l` | Focus left / down / up / right |
| `c` | New tab in the current workspace |
| `N` (Shift+n) | New workspace |
| `w` | Workspace picker |
| `W` (Shift+w) | Rename workspace |
| `s` | Settings |
| `?` | Active keybindings |

Move an existing current pane without restarting its process:

```sh
herdr pane move "$HERDR_PANE_ID" --new-workspace --label project-name --no-focus
```

Only run controls inside Herdr and target the intended pane. Agents first check
`HERDR_ENV=1` and read `herdr --skill`; tool availability is not permission to
move, close, focus or type into another person's pane. Never `server stop` for
routine configuration: it stops the server and its processes.

## Background jobs

`herdr-job` (herdr component, `~/.local/bin`) is `mux-job`'s Herdr backend: a one-shot job (a build, a
test suite, a CI watch) in its own owned tab `job-<name>`, without focus, with a Herdr notification when
it ends. `mux-job` in a Herdr pane runs it. See [mux-job](mux.md#mux-job) and
[mux-job on Herdr](mux.md#mux-job-on-herdr).

## Persistent services

`herdr-service` (herdr component, `~/.local/bin`) runs a long-lived process, such
as a dev server or a watcher, in its own owned tab `svc-<name>` of the dedicated
`"services"` workspace (created unfocused and unique under a workspace lock when
missing, its initial idle shell pane closed once the service tab opens), without
taking focus. `--workspace ID` (or `--session ID`) pins a service to another
workspace instead; `--workspace services` is the unpinned default:

```sh
herdr-service start web --cwd ~/code/app --ready 'Listening on' -- npm run dev
herdr-service list
herdr-service restart web
herdr-service stop web
```

`start` refuses a name whose pane is still open. With `--ready` it waits for a
matching output line (60 s by default); if the line never appears, it exits 1
with the last output and leaves the service up for you to inspect. Without
`--ready` it waits up to 30 s for the typed command to begin, as on Rex, and
exits 1 with the pane's last lines if it does not. `herdr-service --help` (and
`<action> --help`) names every option. `stop` marks
the service as stopping, sends Ctrl-C, waits up to 15 s for the shell to be back
in the foreground, then closes the pane and checks it is gone. A service that
ignores Ctrl-C is reported and left alone. A successful stop keeps the launch
spec in `~/.local/state/herdr-service/` but no pane binding; repeating stop is
harmless. Only verified service panes are signalled or closed. `herdr-service`
never splits panes or kills by name. Its records, knobs, exit bookkeeping, CLI
parser and `list` are the mux component's service core (`mux_service.core`, in
`~/.local/lib/mux`), shared with `mux-service` on Rex.

A service that exits on its own is reported at once. `start`
types, in the pane's zsh, `{ herdr-service run <name> --token T -- <command> }
always { herdr-service exited <name> $? --token T --proto 2 }`: `run` starts the
command and notes a Ctrl-C, and the `always` block runs the exit hook however
the command ended. The hook records the exit code and time and shows a Herdr
notification with the code, the last output line (the last one that is not a
debug line such as `ssh -v`'s `debug1:`, so the real reason shows) and
`herdr-service restart <name>`; after a `stop` it stays quiet. A pane that goes
away without `stop` (closed by hand, its shell ended) is reported by the
laneguard plugin with the same restart command. The command runs as a program
under `run` (not a shell function or alias).

A service started from a delegated lane runs its command with that lane's
exec-time guard: the record keeps the lane (`lane`: its name, or `(unnamed)` for
a lane whose name is gone) and `run` gives the command the lane's markers (never
an empty `LOOMATIC_LANE`, an empty `LOOMATIC_LANE_ALLOW`), its shims first on
PATH and its pre-push hook, so a gated `git`, `gh`, `glab`, `kubectl` or `helm`
call there is checked like one in the lane and holds no capability (the window
is outside the lane's process tree); `lane allow` and `forge-task ready|finish`
refuse there. When the command is over, the pane's shell is the lane's too: a
login shell with the same guard (a hidden `shell` action the `always` block
runs; if the guard cannot be set up, no shell opens and the pane's shell ends),
as the Rex runner does. A start from a lane whose guard cannot be set up here is refused;
`--machine` (or any abbreviation of it) forwards the lane's name, never an allow
list, to the other machine's `herdr-service`, which does the same (an older one,
which does not know the forwarded option, refuses the start). See [Lane authority](orchestration.md#exec-time-guard).

Ctrl-C typed by hand in the pane stops the service for good: the
runner sees it even when the command catches it and exits otherwise (ssh exits
255), so the hook records "interrupted by hand", never respawns it, and tells
once if the service was up. `list` shows `exited (..., interrupted by hand
(Ctrl-C))`. Ctrl-C during a respawn delay ends the loop the same way.

`--respawn SECONDS` runs the command in a loop instead (`while :; do { run ... }
always { exited ... --respawn }; ... || break; done`), and never gives up: after
a run that lasted `MUX_SERVICE_FAST_S` (60 s) it waits SECONDS, after quicker
exits the wait doubles from SECONDS up to `MUX_SERVICE_BACKOFF_MAX_S` (300 s);
the hook itself sleeps it, and `list` shows `down, respawn in N s`. Notifications
come on transitions only: one when the service goes down (the first exit after
it was up, or after a run of 60 s or more), one when it is back up (its
`--ready` line matched on a new run, after the marker line `herdr-service:
<name> run N (...)` that `run` prints then; without `--ready`, once a run lasted
60 s). `stop` still ends it: the hook sees the stopping mark and breaks the loop.

Before each run `run` prints a header (start time, run number and cwd, the
command, the restart policy, the stop command), before the marker line; after
each exit the hook prints one line: the exit code (the signal's name for
128 + N) and whether the command runs again. These lines carry the run's token,
as Rex's runner prints them. Herdr reports the first `--ready` match only: when
that match is a line carrying the token (the header), `start` reads the pane
until a line without it matches, the command ends or the timeout passes.

The pane is followed by its `svc-<name>` label and shell identity (PID and
start time). A herdr-layout move changes the pane ID but not the shell; an
unrelated pane or a restored shell using the old ID is not the service. The
readiness watcher follows a verified move even if `list` or the close handler
already recorded it. If the binding changes during `stop`, it may refuse and
ask you to list or inspect the pane before retrying. Herdr cannot atomically
compare pane identity and send keys or close it; a pane can still change
between verification and the action.
`start` refuses while a pane with that label is open, even if it cannot verify
ownership. Inspect such a pane before closing or renaming it yourself.

`restart <name>` stops the service if its verified pane is open, then starts it
with the recorded cwd, command, `--ready`, `--timeout-s`, `--respawn` and
workspace: the `"services"` workspace (recreated if it was closed) unless the
service was pinned elsewhere. If a pinned workspace no longer exists after a
reboot, use `herdr-service restart <name> --workspace <current-ID>`, or
`--workspace services` to unpin it; restart refuses before stopping a live
service rather than picking an arbitrary destination. A failed
setup preserves the previous spec. If setup succeeds but `--ready` fails, the
new pane remains inspectable; when there was a previous spec, `restart` retries
it. `list` distinguishes `stopped` (only a retained spec) from `gone` (a missing
service pane; `gone (closed by hand at <time>)` when its pane was closed by
hand), `running`, `down, respawn in N s`, `exited (code N at <time>,
shell idle)` and `stopping`, and prints the restart or stop command. The typed
line carries its hook protocol (`--proto 2`);
a pane typed by an older herdr-service (no `--proto`) keeps working with
transition notifications, its own fixed `sleep` and no give-up, but needs one
`restart` for backoff and the Ctrl-C rule. `--machine` runs over SSH with
`ConnectTimeout=10` and `ServerAlive` (15 s × 4), so a machine that freezes
ends the command within about a minute.

## Heavy commands

`lane-heavy <command>` (mux component, `~/.local/bin`, the same on Herdr and
Rex; the herdr component has no heavy command of its own) runs an install,
typecheck, lint or build under `nice` once one of a few machine-wide slots is
free; `lane-heavy status` shows holders, waiters and load, and `lane-heavy
doctor` warns when Spotlight indexes the worktree volume. Why and how lanes use
it: [orchestration.md](orchestration.md#heavy-commands-and-machine-load).

## Herdr app and herdr-core

herdr-core (`hc`) is a separate program from the `herdr` TUI this page is about: the core behind Herdr's
desktop and mobile apps, with its own terminals and server. It does not see Rex or Herdr TUI lanes, panes or
sessions, and nothing in the `herdr`, `mux` or orchestration components talks to it. The optional `herdr-app`
component installs it, apart from the `herdr` component (the TUI, pinned and in the defaults), which it
leaves unchanged:

| Platform | What `herdr-app` installs | Updates |
|---|---|---|
| macOS | the Herdr desktop app: `brew install --cask --adopt herdr-app`, only while Homebrew has no `herdr-app` cask (an `/Applications/Herdr.app` installed by hand is adopted, not reinstalled); the app installs herdr-core itself (`~/.local/share/herdr-core`, `~/.local/bin/herdr-core` and `hc`) when it is missing | the app updates itself and the core (the cask is `auto_updates`); the bootstrap never upgrades either and never touches herdr-core there |
| Linux (x86_64, aarch64) | herdr-core only, while no working `herdr-core` is on PATH or in `~/.local/bin`: the build `https://releases.herdr.dev/core/latest.json` names for this architecture, refused unless its SHA-256 matches that manifest and it is served over https from `releases.herdr.dev`, written to `~/.local/bin/herdr-core` in one rename; `~/.local/bin/hc` links to it only when no `hc` exists (some window managers ship one) | `hc update`; the bootstrap never replaces a working copy |

The Linux install follows the official `install.sh`, but never runs it: same manifest, target names, checksum
and `hc` rule, implemented by the bootstrap. It differs where the script does more: no `?src=` download
counter, no `hc update --from` swap of an existing copy (a working one is left alone, a broken one in
`~/.local/bin` moves to the bootstrap backup), and no mirror outside the manifest's origin. Neither platform
starts a core server; the first `hc` command does.

```sh
python3 scripts/bootstrap.py install --yes --components herdr-app --dependencies none
python3 scripts/bootstrap.py doctor --components herdr-app --dependencies herdr-app,herdr-core
```

The install writes `~/.local/state/loomatic/herdr-app.installed` (nothing with `--skip-dependency-install`),
so `--changed-since installed` keeps the component where it is installed, and `check_machines.py` warns when
a machine whose install record lists it lacks the app's cask (macOS) or herdr-core (Linux). Rex.app comes
the same way, from its `rex-app` cask with `--adopt`, but with the default `rex` component
([rex.md](rex.md#install), [same result, different mechanism](mux.md#same-result-different-mechanism)).
Hermetic tests: `scripts/test_herdr_app_bootstrap.py`.

## Verification

Run them with `uv run --locked pytest <files>`. `scripts/test_herdr_bootstrap.py`
covers preferences, key bindings, backup, dry-run and runtime preservation without
a live server or sound; `scripts/test_herdr_layout.py` checks the templates against
a fake server that enforces Herdr's move rules; `scripts/test_lane_core.py` and
`scripts/test_lane_*.py` cover `lane`; `scripts/test_orchestration.py`
the orchestration skill and the Codex lane hooks; `scripts/test_herdr_autoname.py`
and `scripts/test_herdr_laneguard.py` the two plugins; `scripts/test_herdr_service.py`
`herdr-service`; `scripts/test_mux_herdr_job.py` `herdr-job`; `scripts/test_herdr_agent_setup.py` the agent-integration step; and
`scripts/test_lane_heavy.py` the heavy-command slots, waits and the Spotlight
check. After a Herdr bump, `python3 scripts/check_herdr_runtime.py` checks the
installed CLI still has every command, flag, value and JSON field the helpers use
(lanes, services, jobs, layouts, the plugins, agy lanes, the machine, status and
config commands), plus herdr-layout's read-only socket methods, and that
`herdr config check` passes on the managed config and the installed mux and herdr
helper modules match the repository (a drift is a warning); it mutates nothing.
Inside Herdr it uses its own pane; outside Herdr (a Rex pane) it uses the server
`herdr status server --json` finds running (its first pane), and with none
running it checks the CLI help only and says so (the expected state on a
Rex-only machine; it never starts a server). `python3 scripts/test_check_herdr_runtime.py`
covers the three cases with a fake herdr and socket.
`herdr config check` checks the installed parser. Real OS notification permission, audibility and a restart/
restore cycle require human validation; no live restart is part of setup.

References (checked 2026-10-24): [configuration](https://herdr.dev/docs/configuration/),
[reference](https://herdr.dev/docs/config-reference/),
[integrations](https://herdr.dev/docs/integrations/),
[agent guide](https://herdr.dev/agent-guide.md).

# Herdr preferences and agent integration

Herdr 0.9.5 owns persistent terminals. One **workspace per project**, tabs for
views within it, panes for splits. A shell `cd` never changes its workspace.
Native layout remains unchanged; the selected theme is Dracula. Configuration is
not a tmux profile.

## Managed preferences

`dotfiles/herdr/.config/herdr/config.toml` syncs to `~/.config/herdr/config.toml` as a real
file. Conflicting files are backed up. The **whole config file** is managed;
future local edits are overwritten on sync, so put durable preferences in the
source after review. Remote machine profiles, sessions, logs and integration
hooks remain local. `HERDR_CONFIG_PATH` is an upstream runtime override; this
component intentionally manages the conventional path only.

The baseline is this repository's default set of Herdr preferences (change them in
`dotfiles/herdr/`):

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
python3 installer/sync.py install --yes --packages herdr --dependencies none
python3 installer/sync.py install --yes --packages herdr --skip-dependency-install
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

Herdr has no tiling engine, so `tools/mux/bin/herdr-layout` (installed to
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
`tools/mux/lib/mux_lane`, installed in `~/.local/lib/mux`). The Herdr library the
engine, `herdr-service` and `herdr-job` import (`herdr_shared`, `herdr_events`) is
the mux component's too (`tools/mux/lib`, installed in `~/.local/lib/mux`). The former
copies the herdr component installed (`~/.local/lib/herdr/herdr_shared.py` and
`herdr_events.py`) and the former guard shim in
`~/.local/lib/herdr` are removed by hand ([cleanup.md](cleanup.md)).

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
with the last output and leaves the service up for you to inspect; until a start
over a recorded service succeeds, `restart` and `stop` go back to the previous
spec. Without
`--ready` it waits up to 30 s for the typed command to begin, as on Rex, and
exits 1 with the pane's last lines if it does not. `herdr-service --help` (and
`<action> --help`) names every option. `stop` marks
the service as stopping, sends Ctrl-C, waits up to 15 s for the shell to be back
in the foreground, then closes the pane and checks it is gone. A service that
ignores Ctrl-C is reported and left alone. A successful stop keeps the launch
spec in `~/.local/state/herdr-service/` but no pane binding; repeating stop is
harmless. Only verified service panes are signalled or closed. `herdr-service`
never splits panes or kills by name. Its whole lifecycle and its runner are the
mux component's service core (`mux_service.core` and `mux_service.runner`, in
`~/.local/lib/mux`), the same as `mux-service` on Rex, over the Herdr provider.

A service that exits on its own is reported at once. `start` opens the tab
with the Herdr provider, whose shell execs the runner (`herdr-service run
<name> --token T -- <command>`): its PID is then the pane's shell's, the pane's
identity. The runner runs the command (as a program, not a shell function or
alias), records each exit and shows a Herdr notification with the code, the
last output line (the last one that is not a debug line such as `ssh -v`'s
`debug1:`, so the real reason shows) and `herdr-service restart <name>`; after
a `stop` it stays quiet. When the command is over for good the pane's shell is
your login shell. A pane that goes away without `stop` (closed by hand, its
shell ended) is recorded by the runner's own SIGHUP, else reported by the
laneguard plugin, with the same restart command.

A pane started by an older herdr-service runs the line it typed into the
pane's zsh, `{ herdr-service run <name> --token T -- <command> } always
{ herdr-service exited <name> $? --token T --proto 2 }` (in a `while` loop with
`--respawn`): its `run`, `exited` and `shell` calls keep working after the
upgrade (`mux_service.runner`'s hooks of an older pane, recognised by the shell
identity its record keeps), and so do `stop`, `list`, `restart` and the
laneguard hook on it, until it is restarted.

A service started from a delegated lane runs its command with that lane's
markers: the record keeps the lane (`lane`: its name, or `(unnamed)` for a lane
whose name is gone) and the runner gives the command `LOOMATIC_LANE` (never empty)
and `LOOMATIC_LANE_SERVICE`. When the command is over, the pane's shell is the
lane's too: a login shell with the same markers, as on Rex. `--machine` (or any abbreviation of it)
forwards the lane's name to the other machine's `herdr-service`, which does the
same (an older one, which does not know the forwarded option, refuses the start).

Ctrl-C typed by hand in the pane stops the service for good: the
runner sees it even when the command catches it and exits otherwise (ssh exits
255), so it records "interrupted by hand", never respawns it, and tells once if
the service was up. `list` shows `exited (..., interrupted by hand
(Ctrl-C))`. Ctrl-C during a respawn delay ends the loop the same way.

`--respawn SECONDS` runs the command again after each exit, and never gives up:
after a run that lasted `MUX_SERVICE_FAST_S` (60 s) it waits SECONDS, after
quicker exits the wait doubles from SECONDS up to `MUX_SERVICE_BACKOFF_MAX_S`
(300 s), and `list` shows `down, respawn in N s`. Notifications come on
transitions only: one when the service goes down (the first exit after it was
up, or after a run of 60 s or more), one when it is back up (its `--ready` line
matched on a new run, after the run's marker line; without `--ready`, once a run
lasted 60 s). `stop` still ends it: the runner sees the stopping mark.

Before each run the runner prints a header (start time, run number and cwd, the
command, the restart policy, the stop command), then, with `--ready`, the run's
marker line; after each exit one line: the exit code (the signal's name for
128 + N) and whether the command runs again. These lines carry the run's token,
as on Rex, and only the service's own lines after the marker count for
`--ready`, so neither the typed line nor the header can match.

The pane is followed by its `svc-<name>` label and shell PID (the runner's; an
older pane's record keeps its shell's PID and start time). A herdr-layout move
changes the pane ID but not the shell; an unrelated pane or a restored shell
using the old ID is not the service, and a pane Herdr cannot name the shell of
is never acted on. If the record changes during `stop` (a newer start), it
refuses and asks you to list before retrying. Herdr cannot atomically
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
component installs the desktop app on macOS, apart from the `herdr` component (the TUI, pinned in
`installer/mise.toml`, the backend component of a machine that chooses Herdr), which it leaves unchanged:

| Platform | What `herdr-app` installs | Updates |
|---|---|---|
| macOS | the Herdr desktop app: the `herdr-app` cask of `installer/Brewfile.optional`, through `brew bundle --no-upgrade` (which installs casks with `--adopt`: an `/Applications/Herdr.app` installed by hand is adopted, not reinstalled), only while Homebrew has no `herdr-app` cask; the app installs herdr-core itself (`~/.local/share/herdr-core`, `~/.local/bin/herdr-core` and `hc`) when it is missing | the app updates itself and the core (the cask is `auto_updates`); the bootstrap never upgrades either and never touches herdr-core there |
| Linux | nothing: herdr-core is a manual step ([Bootstrap order](bootstrap.md#full-profile-arch-family-linux), F3): Herdr's documented herdr-core install, checked against the sha256 `https://releases.herdr.dev/core/latest.json` lists | `hc update` |

Neither platform starts a core server; the first `hc` command does.

```sh
python3 installer/sync.py install --yes --components herdr-app --dependencies none
```

An explicit install writes `~/.local/state/loomatic/herdr-app.installed` (nothing with
`--skip-dependency-install`), so the post-merge configuration-only sync keeps the component where it is installed.
Rex.app comes from its `rex-app` cask with `--adopt` too, but with the `rex` component (a machine's backend)
([rex.md](rex.md#install), [same result, different mechanism](mux.md#same-result-different-mechanism)).
Hermetic tests: `installer/tests/test_package_lists.py`.

## Verification

Run them with `uv run --locked pytest <files>`. `installer/tests/test_herdr_bootstrap.py`
covers preferences, key bindings, backup, dry-run and runtime preservation without
a live server or sound; `tools/mux/tests/tools/test_mux_herdr_provider.py` checks the templates against
a fake server that enforces Herdr's move rules (the commands over both providers: the provider contract suite's
layout cases); `tools/mux/tests/lane/test_lane_core.py` and
`tools/mux/tests/lane/test_lane_*.py` cover `lane`; `installer/tests/test_orchestration.py`
the orchestration skill and the Codex lane hooks; `tools/mux/tests/tools/test_herdr_autoname.py`
and `tools/mux/tests/tools/test_mux_herdr_provider.py` the two plugins (laneguard's hook end to end, its handler in
`tools/mux/tests/lane/test_lane_guard.py`) and `herdr-service` on the panes an older one started (the generic service
in `tools/mux/tests/tools/test_mux_service_generic.py`); `tools/mux/tests/tools/test_mux_job_generic.py` `herdr-job`'s
core and `tools/mux/tests/tools/test_mux_provider_contract.py` the Herdr provider's primitives; `installer/tests/test_herdr_agent_setup.py` the agent-integration step; and
`tools/mux/tests/lane/test_lane_heavy.py` the heavy-command slots, waits and the Spotlight
check. After a Herdr bump, `python3 installer/checks/check_provider_smoke.py --provider herdr` (the Herdr
provider's live smoke, which replaced `check_herdr_runtime.py`, #211) checks the
installed CLI still has every command, flag, value and JSON field the helpers use
(lanes, services, jobs, layouts, the plugins, agy lanes, the machine, status and
config commands), plus herdr-layout's read-only socket methods, and that
`herdr config check` passes on the managed config and the installed mux and herdr
helper modules match the repository (a drift is a warning); it mutates nothing.
Inside Herdr it uses its own pane; outside Herdr (a Rex pane) it uses the server
`herdr status server --json` finds running (its first pane), and with none
running it checks the CLI help only and says so (the expected state on a
Rex-only machine; it never starts a server), with the Herdr provider's read-only primitives there.
`installer/tests/test_check_provider_smoke.py` covers the three cases with a fake herdr and socket; the provider
contract suite (`tools/mux/tests/tools/test_mux_provider_contract.py`) what each primitive does.
`herdr config check` checks the installed parser. Real OS notification permission, audibility and a restart/
restore cycle require human validation; no live restart is part of setup.

References (checked 2026-10-24): [configuration](https://herdr.dev/docs/configuration/),
[reference](https://herdr.dev/docs/config-reference/),
[integrations](https://herdr.dev/docs/integrations/),
[agent guide](https://herdr.dev/agent-guide.md).

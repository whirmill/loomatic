# Rex terminal and multiplexer

[Rex](https://www.superlogical.com/rex) (superlogical) is a native terminal app
with a persistent multiplexer server, built-in Tailscale and an iOS app. Rex
and Herdr are peers in code; each machine installs and runs the one it chooses, the other being an opt-in component
([one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine), [backend choice](loomux.md#backend-choice)). The `rex` component manages Rex's config and puts the CLI on PATH.
Root-session orchestration runs through Rex or Herdr
([policy](orchestration.md)) with the backend-neutral `lane`, `lane-heavy`,
`loomux-service`, `loomux-job` and `loomux` commands ([loomux](loomux.md)). They run on the
multiplexer of the pane they start in and, elsewhere, on the machine's choice
(`loomux backend set rex|herdr`); the `herdr-*` names stay their Herdr aliases.

## Install

The `rex` component is the backend component of a machine that chooses Rex (`install --mux-backend rex` or `loomux
backend set rex`; [one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine)), as `herdr` is for
Herdr; neither is a default component, and one a machine has stays. On
Linux it syncs no file: an explicit install installs the pinned `rex` server binary from `installer/mise.toml`
([Linux runbook](linux-bootstrap-runbook.md#rex-server-linux-only)) and runs `rex skill setup` (below). On
macOS an explicit install brings Rex.app from the official Homebrew cask,
`installer/Brewfile`'s `cask "rex-app"` (`brew bundle install --no-upgrade`,
which installs casks with `--adopt`), left out while Homebrew has
`rex-app@snapshot` (the two casks conflict). An
`/Applications/Rex.app` installed by hand is adopted, not reinstalled. The cask
needs macOS 15 or later and also links `$HOMEBREW_PREFIX/bin/rex` to the app's
server binary; the managed shell puts `~/.local/bin` ahead of Homebrew, so the
`rex` shim (below) still picks the CLI that matches the running server. Rex.app updates
itself (Sparkle): the bootstrap pins no version, never upgrades the cask, and
never starts or stops the app or its server. Homebrew is a prerequisite of the
macOS install (it stops naming <https://brew.sh> without it); without it, install
Rex.app by hand from the [download page](https://www.superlogical.com/rex/download).
`--skip-dependency-install` skips the app. To install the app with the component:
`installer/sync install --yes --components rex` (the former
`--dependencies rex-app` selects the same component, with a deprecation line).

On macOS the component syncs:

| Source | Target |
|---|---|
| `dotfiles/rex/.config/rex/init.lua` | `~/.config/rex/init.lua` (real file, backed up) |
| `tools/helpers/bin/rex` | `~/.local/bin/rex` (CLI shim) |
| `dotfiles/rex/.config/rex/app-settings.toml` | `~/.config/rex/app-settings.toml` (app-only settings, backed up) |
| `tools/helpers/cmd/rex-app-settings` | `~/.local/bin/rex-app-settings` (a Go command built with the pinned Go; applies them, only when you run it) |

After the sync it runs `rex skill setup` ([below](#agent-skill-and-hooks)).
Bootstrap does not reload the server after a sync. Reload it yourself:

```sh
rex config check
rex config reload
```

`rex config check` honors `REX_CONFIG`, so you can check a candidate file
before you sync it:
`REX_CONFIG=$PWD/rex/.config/rex/init.lua rex config check`.

## CLI on PATH

Rex ships its CLI inside the app
(`Rex.app/Contents/Helpers/Rex Server.rex/Contents/MacOS/rex`). It puts the CLI
on PATH only inside its own terminals, through `REX_BIN_DIR`. Two pieces make
`rex` work everywhere:

- `~/.local/bin/rex` is a shim. It runs `$REX_BIN_DIR/rex` when that is set.
  Otherwise it tries, in order: the CLI in `$REX_APP`; the server copy that
  Rex.app installs and updates
  (`~/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current`,
  the copy the running server and `$REX_BIN_DIR` use); then the CLI bundled in
  `~/Applications/Rex.app` or `/Applications/Rex.app`. It exits 127 with a message when none
  exists, and it never runs itself again. This covers Herdr panes, other
  terminals, SSH and agent shells, and the Claude Code and Codex hooks that
  `rex skill setup` installs, which call `rex` by name.
- The managed `~/.zshrc` ends by putting `$REX_BIN_DIR` back at the front of
  `PATH`, as the
  [Rex docs](https://www.superlogical.com/rex/docs/llms-full.txt) require.
  Outside Rex it does nothing. This is why, inside a Rex terminal, the CLI that
  matches the running server always wins, even when several Rex versions are
  installed.

## init.lua

The managed `init.lua` keeps Rex's **native shortcuts**. The `ctrl+b` prefix key map
that Rex migrated from other terminals on first launch is removed.
One binding remains: `shift+enter` sends `ctrl+j`, so Claude Code and similar
prompts insert a newline instead of submitting. Panes are arranged in the Rex app.

The main native shortcuts on the Mac (full list: `rex -C CLIENT actions`):

| What | Shortcut |
|---|---|
| New / change session | `cmd+n` / `cmd+k` |
| New tab, close tab, next/previous, go to N | `cmd+t`, `alt+cmd+w`, `shift+cmd+]` / `shift+cmd+[`, `cmd+1`…`cmd+9` |
| Split (right, down, automatic, any side) | `cmd+d`, `shift+cmd+d`, `cmd+enter`, `shift+cmd+arrow` |
| Focus a pane | `alt+cmd+arrow`, `cmd+]` / `cmd+[` |
| Move a pane | `alt+shift+cmd+arrow` |
| Zoom, float | `shift+cmd+enter`, `alt+cmd+enter` |
| Go to a pane by name, command palette | `cmd+p`, `shift+cmd+p` |
| Activity, sidebar | `cmd+.`, `cmd+/` |
| Copy mode (vi keys) | `shift+cmd+c` |
| Previous/next prompt | `cmd+up` / `cmd+down` |

The whole file is managed, so local edits are overwritten on sync. Put durable
changes in the source.

## Settings that live in Rex.app

Rex keeps theme, font and notification settings in the app (Settings), not in `init.lua`. Each one
is also a client action, `client.setting.<key>` (`rex -C CLIENT actions` lists them). The managed
`dotfiles/rex/.config/rex/app-settings.toml` (synced to `~/.config/rex/app-settings.toml`) holds the ones
this repository sets. Its `[mac]` table applies to macOS apps, `[ios]` to iOS apps:

- `terminal.typography.font` = CaskaydiaCove Nerd Font Mono and `terminal.typography.size` = 15
  (a test checks both). Install the font on the Mac yourself; the bootstrap does not.

Apply them by hand. Bootstrap never does:

```sh
rex-app-settings apply --dry-run   # what would be set, per connected app
rex-app-settings apply             # set them; --client ID-SUFFIX for one app
```

The app must be open with **Settings > General > Remote Control** on. Rex refuses client actions
while it is off, and `rex-app-settings` stops for that app with Rex's message. Turning it on is your
choice. It also enables `rex -C CLIENT do ...` and `rex open`.

Theme: `themes.dark.palette` is **Merino Dark**, Rex's built-in default (background `#0d1117`, text
`#e6edf3`, a GitHub-style ANSI palette), set by its name: an id such as `merino-dark` is no value, and Rex
falls back to its default. The terminal programs follow it (owner decision, 2026-12-21, #379):

| Program | Theme |
| --- | --- |
| Neovim | `merino-dark` (`colors/merino-dark.lua`): catppuccin.nvim's groups in Merino Dark's palette, one hue per role (purple keywords, green strings, blue functions, yellow types, orange numbers) |
| Pi | `merino-dark` ([pi-harness.md](pi-harness.md)) |
| Claude Code | `dark`, its own theme (owner decision 2026-12-22, [claude-code.md](claude-code.md)) |
| Posting | `merino-dark`, a user theme ([posting.md](posting.md)) |
| Codex, Herdr | the terminal's own palette (`ansi`, `terminal`) |
| Harlequin | `textual-dark`, the closest built-in: it takes no ANSI or user theme |
| the zsh prompt (Powerlevel10k) | Merino Dark's colours as fixed hex in `~/.p10k.zsh`: another terminal theme needs them regenerated ([shell-and-editor.md](shell-and-editor.md#prompt)) |
| lazygit, lazydocker | the terminal's palette, no setting |

Set these by hand for now:

- **Notifications > Program Activity**: tab indicators, system notifications, Dock badge and sounds
  for `working`, `blocked`, `error` and `done`. This replaces Herdr's in-app toasts and status
  symbols. Rex does not push program status to its iOS app yet: its docs list push notifications to
  the mobile apps as planned. Verified on 2026-12-04 with a scratch OSC 7501 report (blocked,
  then done): the iOS app shows in-app notifications only while it is open, and no system
  banner, like Herdr's in-app toasts. The Mac app sends system notifications.
- **Integrations > Coding Agents**: the same as `rex skill setup`, which bootstrap now runs
  ([below](#agent-skill-and-hooks)).

## Agent skill and hooks

`rex skill setup` installs a small `rex` skill stub and a SessionStart hook. The stub tells the
agent to run `rex __internal skill`, so the guide always matches the installed CLI. The hook prints
the Rex context only inside a Rex terminal, and nothing elsewhere.

After its sync the `rex` component runs, on every machine where it finds Rex:

```sh
rex skill setup --agent claude --agent codex --agent pi --session-naming=false --json --autostart=false
```

| Agent | Skill | Hook |
|---|---|---|
| Claude Code | `~/.claude/skills/rex` | SessionStart in `~/.claude/settings.json` |
| Codex | `~/.agents/skills/rex` | SessionStart in `~/.codex/hooks.json` |
| Pi | `~/.agents/skills/rex` | none (Pi has no command hooks) |
| Antigravity | `~/.gemini/config/skills/rex` (the `antigravity` component copies Rex's stub) | none (Rex does not support Antigravity) |

- The CLI is the home's `~/.local/bin/rex` shim, else `$REX_BIN_DIR/rex`. It runs with `HOME`
  set to the bootstrap home (`--home`) and without `CLAUDE_CONFIG_DIR` or `CODEX_HOME`, so it
  writes where the `claude` and `codex` components do. `--autostart=false`: setup needs no
  server, and bootstrap never starts one.
- The install logs one line, such as `Rex agent setup: skill claude unchanged, skill codex+pi
  unchanged, hook claude unchanged, hook codex unchanged, hook pi skipped (Pi has no command
  hooks)`. No Rex CLI (or the shim's exit 127, Rex.app missing) is a skip with the reason. A Rex
  error or a timeout (`LOOMATIC_PROBE_TIMEOUT`) is a warning with the command to run by hand. Neither
  fails the install.
- A symlink on the way to what Rex writes (`~/.claude`, `~/.codex`, `~/.agents` and the files
  below them) is refused before Rex runs, with a warning, as the managed installers do. A legacy
  repo-backed `~/.codex` link would otherwise take Rex's writes into the checkout. The `codex`
  component turns that link into a real directory later in the same install, so the next install
  runs the step.
- `LOOMATIC_REX_AGENT_SETUP=0` (any value other than unset or `1`) skips the step. The Go test kit
  (`tests/gokit`, its source settings) sets it for the source checks, and so do the tests that install the default components, so no
  check runs the real Rex CLI.
- `installer/sync install --dry-run` runs `rex skill setup --dry-run`, which writes nothing.
  `installer/sync preview` names the step in the component description.
- These are Rex's own writes; the install's backups do not hold them.
  `rex skill status --json` reports their state, and `rex skill remove` removes them.
- Session naming stays off (`--session-naming=false`).
- The other hook merges (`claude`, `engram-memory`, `worktrunk`, `orchestration`) keep
  Rex's SessionStart group in either order. `tools/installer/internal/app/rex_agents_test.go` covers this.
- Codex asks once to review the new hook ("Hooks need review"). That approval belongs to the user.
  Bootstrap never approves it and uses no bypass.
- The `antigravity` component copies the stub from `~/.agents/skills/rex/SKILL.md` only while
  Rex wrote it there (it carries Rex's `Installed by "rex skill setup"` line). Without Rex it
  writes nothing. A copy made earlier stays after `rex skill remove`. Delete it by hand.

## Runtime check

`installer/sync check check_rex_runtime.py` checks the installed Rex without starting a
server (every call passes `--autostart=false`) and changes nothing: the `rex`
command resolves and `rex version` reports a version, the Linux pin's (another
one fails on Linux and warns on macOS, where Rex.app updates itself: move the
pin); `rex <command> --help` still lists every flag the loomux helpers pass (for
example `--env` and `--keep-open` on `new` and `window new`); the managed
`~/.config/rex/init.lua` passes `rex config check`; `~/.local/bin/loomux` (the mux
component's one binary, its Rex backends and Rex CLI client included) is an executable file and the mux component's
command names (`lane`, `lane-heavy`, `loomux-job`, `loomux-service`) link to it,
where the install record lists the mux component; and `rex skill status` reports
Rex's skill and hook for Claude Code, Codex and Pi (a warning only: approving
Codex's hook is the user's). A drifted `init.lua`, or on macOS a drifted shim,
is a warning. `installer/sync verify --changed` runs it for changes under `dotfiles/rex/`, `tools/loomux/`'s binary and packages,
`tools/helpers/bin/rex`, `tools/helpers/cmd/rex-app-settings/` and its package, the installer's `rexagents` and the
check itself (`checks/rex.go`), and reports it as skipped without `rex`
on PATH. Tests: `tools/installer/internal/checks/rex_test.go` (a
fake rex).

## Agent status

Rex does not read agent state from the screen, and `rex skill setup`'s SessionStart hook plays no
part in the sidebar tooltip (that hook only prints `REX_BLOCK` / `REX_SERVER` context text). The
tab tooltip comes from terminal escape sequences emitted directly by each agent:

- **OSC 7501 (Program Status Protocol):** root record (`state`, `app`, `kind`, `title`, `msg`) for
  the tab's activity line and spinner/indicator, and child records (`id`, `state`, `title`, `msg`)
  for background tasks shown under the tab (`ProgramStatusTree`). Rex exposes them as the
  `program_status` block method and `program_status_changed` events (`rex events -s SESSION --json`).
- **OSC 0/2 (terminal title)** and **OSC 7 / process cwd** (`title` and `pwd` block methods). When a
  window has an explicit label (such as a lane tab named by `rex window new`), Rex shows that label
  as the tab header; otherwise it shows the terminal title.

Verified across the four pinned harnesses (2026-12-05, rex 1.0.1; Pi ProgramStatusReporter verified unchanged on 1.9.0 on 2026-12-10, on 1.9.1 on 2026-12-11, on 1.10.0 on 2026-12-21, on 1.11.0 on 2026-12-22 and on 1.12.0 on 2026-12-26):

| Agent | Native OSC 7501 & title | Notes |
|---|---|---|
| Claude Code (2.1.332) | Root `state` (`blocked` with `kind` + `msg`, `working` with live tool `msg`, `done`, `idle`), child records (`id` + `title`) for background tasks, auto-generated OSC 0/2 session title | Full tooltip details natively |
| Pi (1.12.0) | Built-in `ProgramStatusReporter` emits root-only `state` (`working`, `blocked` with dialog title, `done`, `error` with first line, `idle`, and `"Compacting context"`), `msg` only when `/name` is set, no child records; static OSC 0 title (`π - <cwd>` or `π - <name> - <cwd>`) | Pi's native reporter owns the root record (no live tool `msg`). The local `loomatic-core` package's `rex-status.ts` (`pi-packages/pi-loomatic-core/`) writes no root record; it adds only background `lane_wait` and `job_wait` waits as child records (`id=lane-...`, `id=lane-job-<name>`, `title`) via the `mux:lane-wait` events of the same package's `index.ts`. |
| Codex (0.175.0) | Emits `state`, `app=codex`, `kind`, and `id` only — no `msg` or `title` encoder in `codex-tui` (`terminal_program_status.rs`); updates OSC 0/2 title (`thread_title`). Its folder-trust dialog, which 0.174.0 shows even under the lane's bypass flags in a checkout it does not trust, is reported `blocked` with record id `startup/trust` ([orchestration](orchestration.md#workspace-trust)). | Upstream Codex limitation; cannot safely emit `msg` from hooks without racing Codex's TUI and root refreshes. |
| Antigravity (`agy` 1.5.28) | Native OSC 7501 since 1.4.0 (`AGY_CLI_OSC7501`, `AGY_CLI_OSC7501_MESSAGES`; `state`, `kind`, `msg`, `progress`, background-task tracking) and OSC 2 titles (`/title`, `/rename`) | Supported natively; `rex skill setup` does not support Antigravity hooks (context injection only). |

A live run on 2026-12-05 (lane on Rex, scratch session) confirmed each reports `idle` once ready
(`app` `claude-code`, `codex`, `pi`); Claude Code reports its workspace-trust dialog as `blocked`
(`permission`, "trust this folder"); Codex started with the lane's bypass flags in a checkout it trusts
showed neither startup dialog (in one it does not trust, 0.174.0 still shows its folder-trust dialog, seen
2026-12-07). A later check (2026-12-06) confirmed Codex 0.174.0 writes root records natively (idle,
working, done). The Rex lane backend ([lane on Rex](orchestration.md#lane-on-rex)) waits on root-record events
(child records and child-only removals are ignored, a report older than the last look is dropped) and
reads the screen only while nothing reports (Claude's trust dialog, a Codex startup dialog).

Pi's root state in Rex's tab tooltip is Pi's own report; its running waits are child records from
`loomatic-core`'s `rex-status.ts` (which writes no root reports), which the Rex lane backend ignores. On Herdr,
`herdr-status.ts` reports the waits and the running tool as pane metadata
([parity](loomux.md#parity-between-rex-and-herdr)).

## Terminology

| Herdr | Rex |
|---|---|
| workspace | session (`rex new`, `rex ls`) |
| tab | window (`rex window new NAME`) |
| pane | block (`$REX_BLOCK`, `rex split`, `rex capture`) |
| machine (`herdr --machine`) | host (`rex hosts`, `rex -S HOST`, `rex server install ssh://HOST`) |

`rex hosts --json` lists the saved hosts (label and `endpoints`, in the order to
try them). `forge-task finish` reads
them before the Herdr machines and drive a host over its `ssh://` endpoint
(`rex hosts add LABEL ssh://user@host`). See
[the saved machine list](loomux.md#forge-task-and-the-saved-machines).

Closing Rex.app leaves the server and its sessions running.

# Antigravity CLI harness

The Antigravity CLI (`agy`, Google) is the fourth root harness, beside Pi, Claude
Code and Codex. Like them it is a **default** component (`antigravity`) on every
platform, so a plain `installer/sync install` installs and syncs it; signing in with
a Google account stays the user's step. The tested CLI is **1.6.1**.

## Account and models

The user signs in with a Google account; `agy models` lists the models that
account offers, which depend on its plan and quota. The shipped default in
`dotfiles/antigravity/.gemini/antigravity-cli/settings.json` is the author's choice (the
[README's default models](../README.md#default-models)); set your own there, since
a sync resets that key (`agy --model` chooses for one session).

The other options are deliberately not configured, and the contract forbids
switching to them without an explicit user decision:

- a Google Cloud project with billing (Pay As You Go, `aiplatform.googleapis.com`,
  per-token API pricing, no included quota);
- AI credits (`useG1Credits`) and
  Gemini API keys (`modelProvider: "gemini"`).

Reference: <https://antigravity.google/docs/>.

Pi can also drive agy through its ACP server, `agy acp`, as the provider `agy-acp` (#648; its pilot passed): a
private `--gemini-dir` with its own guards and `useG1Credits: false`, on the same login ([pi-agy-acp](pi-agy-acp.md)).
`--kind agy` lanes and everything below stay supported beside it (owner, 2027-01-01).

## Install / sync

```sh
# Part of the default install; this installs and syncs only it and what it uses.
installer/sync install --yes --packages antigravity,engram-memory,orchestration
# Configuration only; no installation, login or model call.
installer/sync install --yes --packages antigravity --skip-dependency-install
installer/sync doctor --components antigravity
```

The CLI comes from the package lists ([package sources](package-sources.md), F4):
`installer/mise.toml` names the `http:antigravity-cli` key at 1.6.1 with each
platform's official archive URL and SHA-256 (macOS and Linux glibc, x64/ARM64;
recorded from the release manifest's SHA-512-verified download, kept by hand at
each pin bump), and an explicit install runs `mise install --locked`, which checks
the archive against them and `installer/mise.lock`, renames its `antigravity`
executable to `agy` and installs it under mise's installs
(`~/.local/share/mise/installs/http-antigravity-cli/1.6.1/agy`), linked from
`~/.local/bin/agy`. It skips the upstream `agy install` shell setup: `~/.local/bin`
is already on `PATH` through the managed zsh. The pin is exact and identical on
every machine. A different `~/.local/bin/agy` (the upstream installer's plain copy,
the former archive install's link into `~/.local/share/antigravity/<version>`)
moves to the run's backup. `check_antigravity_runtime.py` accepts only an `agy`
that links into mise's install and reports 1.6.1: mise does not reinstall a
version it has, so a copy a self-update rewrote in place (self-update is off, see
below) shows there as a version mismatch. The configuration-only sync installs
nothing.

As a default component it has no installed marker, like `pi`, `claude` and
`codex`: the post-merge configuration-only sync keeps it current on every machine.

agy's background self-updater is off: its documented opt-out is the
`AGY_CLI_DISABLE_AUTO_UPDATE=true` environment variable in the shell profile
([troubleshooting](https://www.antigravity.google/docs/cli/troubleshooting); the
binary logs "Auto-update disabled via environment variable"), and agy has no
`settings.json` key for it. The zsh component's `~/.config/zsh/env.zsh` exports
it, so agy started from a managed zsh (Rex and Herdr panes included) stays on the pin;
`agy update` remains an explicit manual action. Without the zsh component, export
the variable yourself.

### Sign-in: user-owned

```sh
agy            # first run opens the browser for Google sign-in; /logout to switch
agy models     # what the signed-in account can use
```

Credentials live in the system keyring; bootstrap never reads or writes them.
On Linux without a reachable keyring, agy uses a file store instead (next section).

### Linux: sign in for headless use

On a Linux desktop with a Secret Service keyring (GNOME with gnome-keyring, for
example), signing in from `agy` in the desktop session stores the token in that
keyring. A process started over SSH without that session (`ssh <host> 'zsh -lc
"agy models"'`, `agy usage`, and the login check of `lane start --kind agy
--machine <label>`) reaches no Secret Service: agy falls back to its file store,
`~/.config/antigravity/plugin-secrets.json` (its log says `auth_store.go: Using
file-based secret storage at ...`), which holds no token, and reports "You are
not logged into Antigravity". agy lanes on that machine then cannot start;
Claude Code, Codex and Pi lanes are not affected.

Sign in once from an SSH session with the Secret Service hidden, so agy writes
its file store, which every non-interactive process reads:

```sh
ssh -t <host>
env -u DBUS_SESSION_BUS_ADDRESS zsh -lc agy   # sign in, then exit
```

Check it from the coordinator's machine:

```sh
ssh <host> 'zsh -lc "agy usage"'              # shows the account's quotas
lane start <name> --kind agy --machine <label> --cwd <worktree>   # passes its login check
```

The desktop session keeps using its keyring. The sign-in, the keyring and the
file store stay the user's: Loomatic never reads, copies or writes them, and no
credential moves between machines.

## Managed surface

| Target | Contents |
|---|---|
| `~/.gemini/GEMINI.md` | root contract rendered from `contracts/antigravity.md` (global rule, always on) |
| `~/.gemini/config/skills/` | the shared method skills of `skills/selection.toml` (same set as Claude Code) and `engram-memory`; Rex's `rex` stub when Rex has set itself up in this home ([Rex](rex.md#agent-skill-and-hooks)). `orchestration` comes from `~/.agents/skills` (orchestration component), which agy reads natively; a copy an earlier sync wrote here is removed by hand ([cleanup.md](cleanup.md)) |
| `~/.gemini/antigravity-cli/settings.json` | only the baseline's top-level leaves: `model`, `useG1Credits: false`, `showTips: false`, `showFeedbackSurvey: false`, `queuedMessages: "send-immediately"` ([steering](#steering-and-background-jobs)), `altScreenMode: "always"` (agy opens full screen instead of its adaptive default, which often renders inline at partial height; `"never"` forces inline); every other key stays. A key removed from the baseline stays in installed homes until removed by hand ([cleanup.md](cleanup.md); the former `enableTelemetry: false` is one: agy 1.5.28 has no settings.json key for telemetry and rejects it as `unknown setting "enableTelemetry"`; telemetry is an account setting kept on Google's server, `Enable Telemetry` in `/config`, which stays the user's choice) |
| `~/.gemini/config/hooks.json` | the named groups `loomatic-engram`, `loomatic-root-only`, `loomatic-root-notify` ([root notifier](notify.md)), `loomatic-lane-guard` (PreToolUse on `run_command`: inside a lane, the [lane guard](loomux.md#the-lane-guard), `loomux --as=bg-guard agy`, denies a backgrounding `&` or a destructive git form the lane's brief does not grant, and fails closed; otherwise and outside a lane `ask`), `loomatic-stop-guard` (Stop: the [turn-end guard](#turn-end-guard)) and `loomatic-lane-session` (PreInvocation: inside a lane, the lane session hook (`loomux --as=lane-session`, `tools/loomux/internal/lanesession`) writes the lane's own conversation, `conversationId`, to `<state dir>/<lane>/.meta/session` (0600), and answers `{}`; outside a lane it does nothing); the removed YOLO mode's `dotfiles-yolo` group and the groups' former `dotfiles-*` names (a sync before the rename) are removed by hand ([cleanup.md](cleanup.md)); Herdr's `herdr` group and any other group stay |

Project rules come natively from each repository's `AGENTS.md` (and
`.agents/rules/`, `.agents/skills/`). agy 1.5.28 also loads every skill in the
global `~/.agents/skills`, and its `skills.json` excludes never filter skills
inherited from the user's environment (its bundled `json_configs.md`), so
Loomatic cannot keep one out for agy as it does for Pi and Codex: Railway's
`use-railway`, which the Railway CLI syncs there
([Pi project resources](../skills/project-resources/README.md#railway-use-railway)),
loads in every agy session while it is there. Permission mode (`toolPermission`,
`agentMode`) stays at the CLI default for interactive sessions (Auto where the
account has it, else Default, which asks before edits and commands); lanes set
their own for the session only ([lanes](#lanes)).

### Root-only

Antigravity has native subagents (`invoke_subagent`, `define_subagent`,
`manage_subagents`, `send_message`) and a native swarm (`/swarm`, whose
coordinator works through the `swarm`, `post_message`, `read_board` and
`swarm_wait` tools; `run_workflow` runs a Python script that fans out agents),
and no setting to turn them off. The `loomatic-root-only` group is a
`PreToolUse` hook matching those tools (names read from agy 1.5.28's bundled
binary and skills, all still present in 1.6.1's; the matcher grouped and anchored, `^(...)$`, so it matches
the whole names however agy applies it) that always answers
`{"decision":"deny", ...}`, pointing to delegation through Rex or Herdr instead.
Whether agy runs `PreToolUse` hooks for the swarm and workflow tools as for its
built-in steps is not verified without a model run; `/swarm` and custom agents
stay excluded by the contract too.

### Lane authority

The lane authority guard is retired (#167): its `loomatic-lane-authority` group (and the former
`dotfiles-lane-authority`) is removed from `hooks.json` by hand ([cleanup.md](cleanup.md);
[lane authority](orchestration.md#1-the-model)).

Every managed agy hook exits 0 with an explicit `decision`. agy 1.5.18 denied
an answer without one (`{}` failed with `tool call denied by pre-tool hook: `,
seen live), but since agy 1.5.25 a user or workspace `PreToolUse` hook that
exits non-zero, is missing, times out, prints invalid JSON or no valid
`decision` fails open (its bundled hooks docs and changelog): only
organization-required hooks fail closed, and those come from an organization's
policy (agy's admin controls), not from any file a user can write. The one
local admin file agy 1.5.28 reads, `admin_settings.json` under
`/Library/Application Support/Antigravity` or `/etc/antigravity`, needs admin
rights and documents no hooks, so Loomatic installs none there. A hook
agy kills at its timeout therefore lets the call run. `ask` hands the call to the
normal permission flow: no prompt where none was due, auto-approved under
`--dangerously-skip-permissions` (seen live on file reads and writes).
`allow` would skip interactive prompts, so it
is never the neutral answer. The live payload is
`{"toolCall": {"id", "name", "args": {"CommandLine", …}}, "cwd", "workspacePaths", …}`;
the guard reads the command from any `CommandLine`/`command` key.

### Turn-end guard

The `loomatic-stop-guard` group runs `lane stop-guard --agy` (hidden, #557) when a root's or a coordinator lane's turn
ends inside Rex or Herdr. If the pane owns an open lane that nothing armed covers, it holds the stop once and tells the
session to wait with `lane watch --mine --foreground`: the listener that `lane start` ensures does not run, or does not
serve that lane's machine. The rules are Claude Code's ([orchestration](orchestration.md#the-turn-end-guard)). What is agy's own, from
the hooks docs bundled with agy 1.6.1:

- **Answer:** `{"decision":"continue","reason":…}` keeps the turn going, the reason as a system message. Any other
  decision ends it, so the hook answers `{"decision":"allow"}` in a worker or advisor lane, outside Rex and Herdr, without
  the `loomux` binary, and when the guard has nothing to say or fails.
- **When it speaks:** only when `terminationReason` is `NO_TOOL_CALL`, a turn the model ended itself. The owner's interrupt
  (`USER_CANCELED`), an error or a limit is never held, nor is a stop while `continuationActive` is true (a hook already
  kept this turn going).
- **Failure:** every `Stop` hook fails open, the managed one included: one that crashes, runs past its 10 s or prints no
  valid JSON lets the turn end.
- **Your own `Stop` hooks** stay, in groups of any other name.
- **Known limits:** `fullyIdle` says that some background task runs, not which, so only the listener's or wait's own marker
  counts as cover. The guard goes by the pane its environment names, so an agy attached to a shared `agy server` (off by
  default) would be judged by the pane that started the server (not checked). The guard has not run in a live session yet.

### Engram

The `loomatic-engram` group runs
`~/.local/bin/loomem hook antigravity` at `SessionStart`, the Go hook the
`engram-memory` component builds (#306, `loomem` since #334); where it is not built the command prints one
line naming `installer/sync install --yes --components engram-memory` on stderr and
returns it as an injected system message, exit 0 (agy expects a JSON object on every
exit and memory never blocks a session). Antigravity sends no event
name or cwd, so the hook takes the first `workspacePaths` entry, returns the
recall as an injected system message (`injectSteps`) and prints `{}` when memory
is off or anything fails. Checkpoints are manual, as in Codex:
`loomem checkpoint`.

## Root sessions without permission prompts

agy has no setting like Claude Code's `defaultMode: bypassPermissions`: `/config`'s Agent Mode offers `default`,
`accept-edits`, `auto` (still prompts on irreversible actions) and `plan`, and only the
`--dangerously-skip-permissions` flag skips every tool prompt (it still blocks agy's system command denylist).
So the managed `~/.zshrc` defines an `agy` function in interactive shells that runs the real `agy` with that flag
first, the same access lanes get (`tools/loomux/internal/lane/config.go` `Access`): `agy`, `agy --model X` and
`agy models` are typed as before. It adds nothing when the flag is already given, inside a lane
(`LOOMATIC_LANE` set: the lane passes its own flags) or with `LOOMATIC_AGY_PROMPTS=1`; `command agy`
bypasses it; non-interactive shells and scripts are unaffected (issue #76).

## Steering and background jobs

`queuedMessages: "send-immediately"` (managed) makes **Enter** while agy works
join the current turn: the agent reads it after its current step, without
interrupting, as Enter steers Claude Code, Pi and Codex. **Alt+M** (Option+M on
macOS) sends the other way, queued for the end of the turn; **Esc then Enter**
stops the turn and redirects it now; Up recalls queued messages. The setting
is the documented `/config` Queued Messages option (agy 1.5.25 changelog);
without it agy holds Enter until the turn ends. The cross-harness rule is in
[orchestration](orchestration.md#steering-a-busy-harness).

Long one-shot jobs (builds, full test suites, CI waits) run in a job window (a
Herdr tab on Herdr) with `loomux-job run <name> -- <command>` ([loomux-job](loomux.md#loomux-job)); agy waits on
one with `run_command` `loomux-job wait <name> --foreground` and a short
`WaitMsBeforeAsync` (500 ms): agy moves the wait to the background and wakes
the agent with its output when the job ends. `run_command`'s own async mode
(and Ctrl+B on a running command) stays for short or unplanned waits.

## Lanes

A coordinator starts an Antigravity lane on Rex or Herdr (Herdr's integration,
installed by the `herdr` component, adds its session hook to
`~/.gemini/config/hooks.json`) with:

```sh
lane start <name> --kind agy --cwd <worktree> [--model <agy model id>]
```

An agy model ID may carry the effort (`gemini-4-hydrogen-medium`), so leave
`--effort` out when it does.

The login check is `agy models` (it needs a signed-in session and calls no
model). On a Linux machine signed in only from its desktop session, the check
over SSH fails with "You are not logged into Antigravity", and on a Linux
machine its refusal names that section: see
[Linux: sign in for headless use](#linux-sign-in-for-headless-use). As a
coordinator, Antigravity is told of its lanes by a listener that `lane start`
ensures, detached (`agy listener: started` or `alive`; [the agy
listener](orchestration.md#the-agy-listener)). Each event of its lanes comes as a
system message, which wakes an idle session, so it sends with `--no-wait`, starts
nothing itself and arms no wait. When a start says `agy listener: none`, agy waits
with `lane watch --mine --foreground` in an async `run_command` and re-arms it
after each event ([per harness](orchestration.md#4-sending-waiting-and-watching)).

**Full access.** The lane runs
`agy --dangerously-skip-permissions --settings '{"agentMode":""}'`: every tool
permission request approved, in the Default agent mode, the equivalent of
Claude Code's `--permission-mode bypassPermissions`. agy 1.5.25 has no mode
named bypass: `--mode` takes `accept-edits`, `auto` or `plan`, and Shift+Tab
cycles Default (no label in the status bar) → `accept-edits` → `auto` → `plan`.
Without the setting a lane would start in `auto`, the CLI default since 1.5.x,
which runs commands in its terminal sandbox and sends the ones that would leave
it to a reviewer agent; in Default with the flag a command outside the
workspace ran with no prompt (seen live). `--settings` is for the session
only, never saved, so the user's own sessions keep their mode. What the flag
still does not skip: the system command denylist (blocked) and, in `plan` mode,
the plan review (`Artifact Review` in `/config`); a lane never enters `plan`.

**Workspace trust.** agy asks "Do you trust the contents of this project?"
for any directory missing from `trustedWorkspaces` in
`~/.gemini/antigravity-cli/settings.json`, and saves a "Yes" there. `start`
applies the rule Claude's trust dialog has
([orchestration](orchestration.md#workspace-trust)): when this machine's Claude
trusts a checkout whose normalized origin is the lane repository's, the lane's
directory joins the same session-only `--settings` (`trustedWorkspaces`), so no
dialog comes and nothing is saved; if the dialog comes anyway, it is answered
"Yes, I trust this folder" under the same rule. Otherwise it stays: exit 3.
What agy saves on that answer stays: `close` never edits agy's settings
(#159). The session's `trustedWorkspaces` lists the lane path as given and as
resolved (agy stores `/tmp` as `/private/tmp`), on a peer as the peer resolves
it.

**Startup sign-in on Rex.** agy 1.5.25 reports its state with the program
status protocol (OSC 7501), and at every start, about 0.2 s in, it reports
blocked (`kind=auth`, "Sign in required") before it signs in with the saved
login, its screen ending with its "Signing in..." spinner; the next report
supersedes it (idle once signed in, or its next dialog). A Rex lane's `start`
waits that report out while the spinner is on screen (within its readiness
wait), so the first `send --brief` finds agy ready, not "waiting on a dialog".
The same report with the spinner gone means agy stayed signed out: `start`
exits 3 as a login blocker for the user, who signs in in that pane, and the
lane stays. `start` checks the login with `agy models` first, so this is
rare.

## Commit signing

`agent-aware-ssh-sign` maps an `agy` (or `antigravity`) ancestor process to
`~/.ssh/id_ed25519_antigravity_github`. Creating that key, adding it to
`~/.config/git/allowed_signers` and registering it on GitHub as a signing key
are user steps ([github-keys.md](github-keys.md)); until then a commit made
inside `agy` fails closed with "signing key not found".

## Agent tool shell

On macOS `agy` runs tool commands in zsh with bash-like word splitting and no
`nomatch` errors; on Linux it runs bash, as Pi does on both platforms. How and
where this applies, and how to opt out:
[agent tool shell](shell-and-editor.md#agent-tool-shell).

## Checks

```sh
installer/sync check check_antigravity_runtime.py
go test ./tools/installer/internal/app -run 'Antigravity|Engram'  # the installer's (Go env: AGENTS.md)
go test ./tools/loomux/internal/lane  # the lane engine (Go env: AGENTS.md)
go test ./tools/helpers/internal/scripts -run Sign  # the signer (Go env: AGENTS.md)
installer/sync render-contracts
```

`check_antigravity_runtime.py` is the installed-runtime check that
`installer/sync verify --changed` runs for `dotfiles/antigravity/`, `skills/`, the Pi package's
`engram-memory` skill, `tools/installer/internal/antigravitycfg`, `tools/installer/internal/skills` and itself (or a manifest diff naming antigravity). It is offline and read-only: no
model call, login or write. It fails unless `agy` on `PATH` is the managed copy
reporting the pin, `~/.gemini/config/hooks.json` holds the six managed groups as
rendered for this `$HOME` (their order has no runtime effect and is only noted;
a group of another name, a retired one included, is only reported:
[cleanup.md](cleanup.md) removes the retired ones), and every
selected skill file is installed unchanged; other hook groups and unmanaged skills
are only reported. Drift means the sync is pending: run the configuration-only
install above. Without `agy` the gate reports it skipped. Loomatic sets no
Worktrunk turn markers for agy.

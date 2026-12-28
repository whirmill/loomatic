# Codex harness

Codex is a default component alongside Pi, Claude Code and Antigravity. The repository keeps a
portable baseline in `dotfiles/codex/.codex/`; everything Codex writes at runtime stays
machine-local in `~/.codex/`. The tested CLI is **0.180.0**. The repo does not
vendor the Codex runtime, install hook or transcript-renderer overlays, or register
third-party Codex plugins: inspect runtime behavior through the installed CLI (or a
separate runtime checkout).

## Install and sync

```sh
# Install the CLI and Worktrunk, then sync the Codex baseline only.
installer/sync install --yes --packages codex,orchestration --dependencies none
# Configuration only; no installation, login, model call or Rex/Herdr changes.
installer/sync install --yes --packages codex,orchestration --skip-dependency-install
installer/sync doctor --components codex
codex login status   # user-owned login; bootstrap never logs in
```

Like Claude Code, the CLI comes from the package lists ([package sources](package-sources.md)),
pinned exactly and identically on every machine: `installer/mise.toml` names
`aqua:openai/codex` 0.180.0, and an explicit install runs `mise install --locked`,
which installs the official 0.180.0 `codex-package` archive (the CLI with its
bundled `rg` and helpers) for macOS (arm64/x64) or Linux musl (x86_64/ARM64)
whole under mise's installs (`~/.local/share/mise/installs/aqua-openai-codex/0.180.0`),
checked against the sha256 `installer/mise.lock` records (the release's
`codex-package_SHA256SUMS` values), and links its executables (`codex`,
`codex-exec-server`, `codex-code-mode-host`) from `~/.local/bin`. A different
`~/.local/bin/codex` (the standalone `install.sh` link into
`~/.codex/packages/standalone`, the former archive install's link into
`~/.local/share/codex/<version>`) moves to the run's backup. The standalone
package, a Homebrew cask and a former `~/.local/share/codex` are never removed.
The configuration-only sync installs nothing. Moving the pin: the version in
`installer/mise.toml`, then `mise lock` with the oldest mise in use
([mise rules](package-sources.md#mise-rules)).

Updates are off on two paths, each through its own documented setting:

- `check_for_update_on_startup = false` in the managed `config.toml` stops the CLI
  checking for and offering updates (`codex-rs/config/src/config_toml.rs`).
- The app-server daemon runs a detached updater that reinstalls the latest
  standalone package hourly (`codex-rs/app-server-daemon/README.md`). Bootstrap
  sets only `updater.autoUpdateEnabled = false` in
  `~/.codex/app-server-daemon/settings.json`, keeping its other keys; a running
  daemon applies it at its next restart. Left on, this updater moves the
  standalone package to a new release behind the pin.

The app-server daemon serves its own copy of a Codex package
(`~/.codex/packages/app-server-daemon/current`, or a legacy daemon's
`~/.codex/packages/standalone/current`), not `~/.local/bin/codex`, so it is pinned
too. When a daemon exists and its selected package is not 0.180.0, or still
follows the installer's latest channel (`auto-update-version`), an install that
installs dependencies, in the account's real home and not in dry-run:

1. copies `~/.codex/packages/app-server-daemon` into the run's backup directory under
   `~/.local/state/loomatic/backups/`
   (upstream prunes older releases after a new selection);
2. runs `<pinned package>/bin/codex app-server daemon update --from-cli --yes`
   from the 0.180.0 package `~/.local/bin/codex` (else `codex` on `PATH`) resolves to, mise's install.
   This is the official "copy and pin this CLI package" command
   (`codex-rs/cli/src/main.rs`, `app-server-daemon/src/prepare_install.rs`): it
   copies the package into `packages/app-server-daemon/releases/local-<digest>-<target>`,
   removes the latest-channel marker so no updater follows `latest`, stops the
   updater, keeps the saved remote-control setting, and restarts app-server only
   if it was running (queued daemon work may be interrupted);
3. checks that the selection reports 0.180.0 without the latest-channel marker.

No daemon (no selected package and no daemon pid/log files): nothing happens and
none is started. Already pinned: nothing happens. A failure is logged as a
WARNING with the backup path and the restore steps. Files-only syncs
(`--skip-dependency-install`) and temporary `--home` runs only report it.
`installer/sync doctor --components codex` shows the daemon package ("Codex
app-server daemon package: <version>[, latest channel] at <release>").

Bootstrap syncs only repo-managed files into `~/.codex` as real files:

- `AGENTS.md`, rendered from `contracts/` (the former
  `agent-policies/agent-routing.md` is folded in);
- runtime skills into `~/.codex/skills/`;
- `config.toml`, rendered (see below), plus `config.local.example.toml`;
- `rules/default.rules`, seeded only when missing.

The former inactive `experimental.config.toml` profile and the
`mcp-census.md` / `mcp-census.json` files (rendered from the retired
`mcp-selection.toml`) are no longer installed; a copy an earlier sync left is removed by hand
([cleanup.md](cleanup.md)).

Auth, sessions, logs, caches, SQLite state, history, approvals, project trust,
`config.local.toml` and `skills/.system` are never touched. Old repo-backed
symlinks are materialized as real files first; conflicting files are backed up to
the run's directory under `~/.local/state/loomatic/backups/`.

## Configuration render

`installer/sync render-codex-config` (the installer's Go command, tools/installer/internal/codexcfg) renders
`~/.codex/config.toml` from
`dotfiles/codex/.codex/config.toml`, keeps the managed file's `[projects]` trust table and
runtime-owned hook trust/TUI state, then applies `~/.codex/config.local.toml` last.
A live `config.toml` without the managed marker is preserved untouched. To adopt
the baseline, back up `config.toml` and `config.local.toml`, merge the keys that
belong to this machine into `config.local.toml` (a different model or effort too,
since it applies last; never the baseline's feature and concurrency keys), then run
`installer/sync render-codex-config` once (`--dry-run` prints the render, `--home` names another home); omitting
`--preserve-unmanaged` is deliberate only for this adoption.
Shadowed bundled plugin servers are removed from the render and the overlay;
unrelated local settings survive.

Baseline highlights (`dotfiles/codex/.codex/config.toml` is authoritative):

- The model, effort, Plan mode effort and `/review` model are the author's
  choice ([README's default models](../README.md#default-models)); which models
  are offered depends on the signed-in account, and `model` and the effort keys in
  `~/.codex/config.local.toml` override them. Explicit manual model choices are
  preserved.
- `approval_policy = "never"`, `sandbox_mode = "danger-full-access"`,
  `approvals_reviewer = "user"` on every machine, as Claude Code's
  `bypassPermissions`. No prompt grants authority: scope
  still comes from the contract and the user.
- `forced_login_method = "chatgpt"`: subscription only, as Claude Code's
  `forceLoginMethod`; Codex refuses an API-key login (pay per use). A machine
  that deliberately bills an API key overrides it in `config.local.toml`.
- Native multi-agent is off: `[agents] enabled = false` and `[features] multi_agent_v2 = false` (Codex 0.180.0:
  `agents.enabled = false` disables every subagent tool, the V1 fallback and a model's selected version included,
  unless `multi_agent_v2` is on). `features.multi_agent` is not set: deprecated since 0.180.0, it only controls the
  V1 fallback, and Codex warns at every start while it is set, even to false (#626). The render refuses an overlay
  that turns any of them on (`CodexRootOnly` in `tools/installer/internal/billing`: `agents.enabled` and
  `multi_agent_v2` are written false, `multi_agent` and its legacy alias `collab` dropped) and the install log
  reports it. The other `[agents]` values are inert metadata, not routing.
- Native memories are off, and so is `features.external_agent_memory_import` (on by default
  since 0.179.0: the app-server would import Claude's memories without checking `memories`);
  Engram is the shared memory
  ([shared Engram memory](pi-engram-memory.md)).
- 0.180.0 (read from its release notes and source, 2026-12-26) changes no key or hook the baseline uses. Its
  automatic approval review for `workspace-write` sessions does not apply: `approvals_reviewer` is explicit
  and the sandbox is `danger-full-access`. Each TUI launch now writes diagnostics to `~/.codex/log/tui/` (at
  most two 1 MiB files per run, removed after 72 hours without activity); the baseline leaves that on.
- `features.statsig_gates = false` (owner decision, 2026-12-26): no remotely evaluated feature gates. Codex
  0.180.0 turns them on by default in release builds: at launch it fetches gate values (Statsig feature flags)
  from OpenAI's servers, sending an installation ID, the app version, locale and OS details. Off, because
  a remote gate could change a pinned CLI's behaviour without a change here.
- Lean developer prompt: `personality = "none"` (no built-in personality
  section), `features.plugins` and `features.apps` off (no plugin, connector or
  recommended-plugin instructions and no app tool namespaces), and the bundled
  `.system` skills `imagegen`, `openai-docs`, `skill-creator` and
  `skill-installer` off through `[[skills.config]]` name selectors (Codex
  0.174.0 takes a `path` or a `name`). Measured with `codex debug prompt-input`
  on 0.174.0 (2026-12-10): developer message text 33,030 B to 22,869 B
  (-10,161 B, -31%); the additional tools 25,835 B to 18,423 B (the computer-use
  plugin's `cua_repl` namespace goes). The renderer keys `[[skills.config]]` by
  selector: the baseline's names win over live toggles, `config.local.toml`
  wins over both.
- Plugins: GitHub (curated) and code review enabled, Template Creator disabled;
  these choices apply only on a machine whose `config.local.toml` sets
  `[features] plugins = true` (and `apps = true` for connectors), for example
  for Codex Desktop documents, browser or computer use, which share this
  `config.toml`. Other plugin choices stay machine-local. No global MCP server.
- `shell_environment_policy` is deliberately unset: narrowing it without a verified
  allowlist can break inherited `PATH`, auth and tool environments. Experiment in
  `config.local.toml` or with `codex -c` first.

## Root-only orchestration

Codex executes coherent work directly. Every delegated lane, same or different
harness, is a separate root CLI session through Rex or Herdr under the common
`orchestration` skill; see [root-only orchestration](orchestration.md).
There is no native agent catalog, typed profile or identity/fork policy.
`docs/work/<slug>.md` handoffs are
created only for requested resumability; native Goals need an explicit request.

Worktrees follow the shared [Worktrunk policy](orchestration.md#worktrunk):
`wt` only, `<type>/<slug>` branches, template paths; Codex Desktop worktrees are
not used for repository work. The `worktrunk` component adds activity-marker
hooks to `~/.codex/hooks.json`; Codex asks once to trust them. The
`orchestration` component keeps every other hook there (the retired lane authority guard's PreToolUse group is
removed by hand: [cleanup.md](cleanup.md); [lane authority](orchestration.md#1-the-model)). It adds a
SessionStart hook running the lane session hook (`loomux --as=lane-session`, `tools/loomux/internal/lanesession`):
inside a lane it writes the lane's own Codex session (`session_id`, the one
Herdr's integration reads too) to `<state dir>/<lane>/.meta/session` (0600), the
lane's session, which Codex writes to no Rex resume record; outside
a lane it returns at once without starting Python, and it never refuses
anything. Lanes run it at once (`--dangerously-bypass-hook-trust`); a root
Codex asks once to trust it. The same component adds the lane guard as a PreToolUse hook with no matcher
(`loomux --as=bg-guard codex`, #478, [lane guard](loomux.md#the-lane-guard)): inside a lane it refuses a
backgrounding `&` and a destructive git form the lane's brief does not grant; outside a lane it returns at once.

Retired hook scripts (the foreground advice, #159) stay in `~/.codex/hooks.json`
since stage 8c (#171) until removed by hand ([cleanup.md](cleanup.md)). For the
managed hooks a sync replaces every form an earlier sync wrote, and one you edited
stays and is reported (`harness_config.drop_hook_matching`).

A Codex lane in a checkout Codex does not trust yet would stop on Codex's
folder-trust dialog, which 0.174.0 shows even under the lane's bypass flags.
`lane start` trusts the lane's directory for that session only
(`-c 'projects={"<cwd>"={trust_level="trusted"}}'`, never saved) when this
machine's Claude trusts a checkout of the same repository,
answers the dialog under that rule if it comes anyway, otherwise exits 3; what
Codex saves on that answer stays (`close` never edits its config;
[details](orchestration.md#workspace-trust)). The managed
`[projects]` table is otherwise left to Codex and the render above.

Herdr's agent-state hook (`~/.codex/herdr-agent-state.sh`, native session
restore on Herdr) is installed by the `herdr` component when it is missing or
outdated (`herdr integration install codex`; `LOOMATIC_HERDR_AGENT_SETUP=0`
skips it); check it with `herdr integration status`. Rex's `rex` skill and
SessionStart hook come from `rex skill setup`, run by the `rex` component
([Rex: agent skill and hooks](rex.md#agent-skill-and-hooks)). A Codex sync keeps
both.

As a coordinator on the shared app-server, Codex is told of its lanes by a
listener that `lane start` ensures: each event of a lane (a result, a question,
a dialog) is queued in the thread with `codex queue`, busy or idle, until that
Codex exits or its last lane closes. Codex sends with `--no-wait` and arms no
wait ([the Codex listener](orchestration.md#the-codex-listener)). An embedded
Codex has no listener and keeps the one-shot wait, as does one whose `lane
start` says `codex listener: none`: it arms one wait per event
([per harness](orchestration.md#4-sending-waiting-and-watching)).

The app-server gives every thread's commands the `REX_BLOCK` or `HERDR_PANE_ID`
of the pane that started it, which may be closed or another Codex's. `lane`
finds the pane this Codex runs in instead, and refuses with the fix when it
cannot: on Rex, two Codex sessions on the shared app-server at once cannot be
told apart, so run all but one with `codex --no-daemon`. With one, `lane` takes
every thread of the app-server for that Codex's: Rex cannot prove it, so a
desktop or IDE client of the same app-server may have its lanes recorded for the
terminal Codex, or take its wakes (the thread that loses them is told)
([which pane](orchestration.md#which-pane-a-shared-codex-is-in)).

That one-shot wait runs across turns with
`lane send|wait <lane> … --timeout-min <n>` (mux component), which detaches and
wakes the thread with `codex queue` when the lane settles; a plain `nohup … &`
dies when the command ends ([waking the coordinator](orchestration.md)).
`codex queue` reaches only threads on the shared app-server (an embedded Codex
gets the wait's notification only), so a coordinator
must not be started in embedded mode (`--no-daemon`, `-c`, `--profile`,
`--dangerously-bypass-hook-trust`, ...); delegated lanes may be.

## Skills

Codex loads only the shared `skills/` tree that Pi, Claude Code and Antigravity also install:
the method skills (implementation, exploration, review, security-audit,
incident-triage, frontend-design, database-workflow,
git-publish-workflow, forge-pr-workflow, modern-python), the user-invoked
`$finish-pr` (implicit invocation off in its `agents/openai.yaml`) and the
optional skills of opt-in components: discord (`discord`, [runbook](discord.md)),
browser-debug (`browser-debug`), semgrep (`semgrep`) and api-probes (`posting`).
`skills/selection.toml`, shared by every harness, names them (an optional skill
only where its component is installed); bootstrap copies each one's directory,
with any files the selection assembles from `tools/` (none since forge-task became the git component's Go command,
#307), into `~/.codex/skills/` and records it in its `.loomatic-managed.json` receipt.
A skill a later selection drops is removed; an optional skill its component no
longer enables is retired like in the other harnesses: an exact copy into the
bootstrap backup, an edited copy kept (and still listed, so each sync reports it).

The former dormant catalog (vendored and install-time fetched third-party skills,
bundles, promotion and the clean-room and project-skill helpers) is removed.
An installed `~/.codex/skill-catalog/` is removed by hand since stage 8c (#171): the entries its receipt
(`.dotfiles-managed.json`) lists, then the receipt, and the directory once empty ([cleanup.md](cleanup.md)). Third-party skills that are still wanted come from
their upstream project, a plugin or a native connector.

The rendered `config.toml` disables ambient copies of the project-scoped service
skills `use-railway` (in `~/.agents/skills` and `~/.codex/skills`) and
`azure-devops-pipeline-triage` (in `~/.codex/skills`); their sources stay untouched.

```sh
installer/sync codex-source-inventory                 # runtime skills: the shared selection
installer/sync codex-source-inventory --home ~         # the ones a home's sync installs (its optional components)
```

## MCP

The baseline defines no global MCP server (`check_codex_plugins.py` fails on any
`[mcp_servers]` entry or plugin `mcp_servers` override). The formerly agent-scoped servers
(ClickUp, Context7, Figma, Medusa, Notion, 1Password, Railway, Sentry, shadcn)
retired with the agent catalog. Use an
authorized native connector or a user-approved project-scoped configuration, or
report the capability gap; never copy credentials into root configuration. A
deliberate machine-wide override belongs in `config.local.toml` with an explicit
`tool_timeout_sec`. Slow starts: [MCP startup latency](codex-mcp-startup-latency.md).

## Rules and maintenance

`~/.codex/rules/default.rules` is machine-local after the first seed, so approvals
added by Codex survive syncs; keep the repo seed conservative and read-mostly.
Promote a live approval to the repo seed only when it is read-mostly,
host-agnostic and useful on a fresh machine; keep one tied to a single project,
port, path or incident local.

```sh
GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOWORK=off CGO_ENABLED=0 go run ./tools/helpers/cmd/audit-codex-processes
```

It is read-only: it reports a sanitized process census and never terminates
anything. Cleanup is an explicit operator action after review and backup.

## Agent tool shell

Codex runs tool commands in zsh with bash-like word splitting and no `nomatch`
errors, and its `setopt` snapshot keeps them for tool calls. How and where this
applies, and how to opt out: [agent tool shell](shell-and-editor.md#agent-tool-shell).

## Verification

```sh
go test -count=1 -run TestTheRepositoryCodexSourcesHold ./tests/repo  # the repository's sources, through the Go probes
go test ./tools/installer/internal/checks/ -run 'Codex|Skill|Plugin'  # the diagnostics' logic, on fixtures
go test ./tools/installer/internal/codexcfg/ ./tools/installer/internal/app/ -run 'Codex'  # the render, the integrity
installer/sync check check_codex_agents.py
installer/sync check check_codex_skills.py
installer/sync check check_codex_plugins.py
```

The three diagnostics are Go probes of the installer (`tools/installer/internal/checks/codex.go`, #311: formerly
`tests/repo`'s Python CLIs). `tests/repo/codex_sources_test.go` runs their source halves on the repository in pr-gate;
the installed runtime is theirs alone: `installer/sync verify --live` runs them (the agents one with
`--runtime-models`) where the install record selects the codex component and `codex` is on `PATH`, never under CI
([Validation](bootstrap.md#validation)). Each repeats the source checks first, and
`--source-only` stops `check_codex_skills` and `check_codex_plugins` there. Run
without it, those two inspect the installed runtime (`--strict-prompt-discovery`
makes missing plugin skills fail; with `features.plugins` off, `check_codex_plugins`
requires that no plugin is loaded, and `check_codex_skills` that no skill the
installed config turns off by name is advertised); `check_codex_agents.py
--runtime-models` checks the configured models
against the installed CLI. None performs model inference.

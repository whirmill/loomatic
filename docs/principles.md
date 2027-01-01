# Principles

Why Loomatic is built the way it is. This page is for two readers: **people who clone the repository** and
want to know what they are installing and why, and **agents working on it**, who should keep these
principles intact (the rules for them are in this repository's [AGENTS.md](../AGENTS.md#principles)).

Each principle says what it is, why, what was considered and rejected, and where it is enforced: the contract
text in `contracts/`, a check script or a test. Where a principle is only written down and not yet enforced
by code, or where the code still disagrees with it, the text says so and marks it as a **goal**, with the
issue that tracks it when there is one. Older documents number thirteen principles; the table under
[Changing a principle](#changing-a-principle) maps them to these eight.

## A few words first

- **Loomatic:** an installer, a suite of products and configuration. The installer (`installer/sync`, which builds and
  runs the Go installer `tools/installer`) syncs the configuration (the trees in `dotfiles/`) into your home and builds the products,
  the Go units under `tools/`: `loomux` (the multiplexer layer: `lane`, `loomux-job`, `loomux-service`),
  `loomem`, `forge-task`, `loomcord`, the GPU kits and the helpers ([repository map](repository-map.md)).
- **Harness:** an AI coding command-line program. Loomatic configures four of them: Claude Code, Codex, Pi and
  Antigravity CLI (`agy`).
- **Root contract:** the instruction file a harness always loads at start. Loomatic renders four of them from
  the sources in [`contracts/`](../contracts/) and installs them as `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`,
  `~/.pi/agent/AGENTS.md` and `~/.gemini/GEMINI.md` (the committed copies sit under `dotfiles/claude/`,
  `dotfiles/codex/`, `dotfiles/pi/` and `dotfiles/antigravity/`). The `AGENTS.md` at the top of this repository is not one of them: it is this
  repository's own hand-written guidelines.
- **Multiplexer:** the terminal program that holds many sessions in panes and tabs. Loomatic works with two,
  [Rex](rex.md) and [Herdr](herdr.md).
- **Coordinator and lane:** a coordinator is a harness session you talk to; when it hands a task to another
  session, that session is a *lane*. A lane is a full, separate harness session in its own pane, with a written
  brief and a result file ([orchestration](orchestration.md)).
- **Bootstrap:** `installer/sync` (`installer/bootstrap` on a new machine), which copies the versioned files into your home directory
  ([bootstrap](bootstrap.md)).

## 1. One contract, every harness

**What.** The rules an agent follows are written once, in [`contracts/`](../contracts/): shared fragments in
`contracts/common/` and one short template per harness for what only that harness has (its question tool, its
way to switch off subagents, its billing traps). `installer/sync render-contracts --write` renders them into
the four files the harnesses load. A rule such as "never background a command with `&`" therefore reads the
same in Claude Code, Codex, Pi and Antigravity.

**Why.** Whichever harness you start, it behaves under the same limits, and a rule changes in one place. The
contracts are also always loaded, so they are kept small: every rendered contract must stay under 6,500 bytes.
The same care for always-on context shows elsewhere: the claude.ai connectors and Codex's plugins and apps are
off ([principle 2](#2-lean-tools-shell-first-nothing-extra-plain-clis)), and Claude Code denies a few built-in tools no one
uses here ([lean tools](claude-code.md#lean-tools)).

**Rejected.** Editing a rendered file by hand: the next render would overwrite it, and the tests refuse a
committed copy that differs from the render. Imports (`@file` lines) that pull in more text at start: refused
by the tests, because they add always-on context.

**Enforced.**
- `tests/repo/root_contracts_test.go`: the committed copies are exactly the render; every template includes every
  shared fragment; each render stays under the byte budget, has no `@` import and contains a list of invariant
  sentences (`contractInvariants`, plus per-harness ones in `contractHarnessMarkers`), so dropping a rule from a
  fragment fails the suite.
- `AGENTS.md` (this repository): edit `contracts/`, then run `installer/sync render-contracts --write`;
  never edit the rendered copies.

## 2. Lean tools: shell first, nothing extra, plain CLIs

**What.** Three rules keep the agents' tools few, plain and visible.

*Shell first, with bounded output.* Agents use plain shell tools before anything else, and ask them for small
answers: list matching files (`rg -l`), count (`rg -c`), stop after a few matches (`-m N`), cut with `| head`,
use quiet or porcelain flags. The contract names the tools: `rg` and `fd` to search, `fzf --filter Q` for fuzzy
names (abbreviations and typos that fd cannot match), `jq` and `yq` for JSON, YAML and TOML, `ast-grep` for
structural search and rewrites, `uv` honoring the lockfile, and ShellCheck, `shfmt -d` and actionlint on changed
shell scripts and workflows. Any static analyzer runs only with local rules, never a remote rule registry or
`--config auto`: the rule is tool-neutral, so it holds wherever an analyzer comes from. Example: to find where a
setting is read, `rg -l 'routing.toml' tools/loomux/` prints a few file names instead of hundreds of matching lines.

No TUIs (#264): a full-screen or interactive program (fzf without `--filter`, k9s, sofka, kdash, lazydocker, harlequin, posting,
a pager, `watch`, bare `dive`) waits for a keypress no one sends or never exits, so an agent uses the tool's batch
flags (`--filter`, `--no-follow`, `--stop-after`, `-j`) or tells the user to run it.

A tool that is not part of the toolbelt below carries its instructions with it: an opt-in component binds a
whole shared skill (`[optional.<skill>]` in `skills/selection.toml`), installed in every harness only where
the component is (Semgrep: the `semgrep` component and skill; Playwright CLI: `browser-debug`; Posting:
`api-probes`). No contract or always-installed skill mentions such a skill-bound tool or says "if installed".
An opt-in CLI without a bound skill (hadolint, act, dive, pandoc, stern, gitleaks, glances; #264, the owner's
decision) gets a short non-interactive recipe, "where installed", in the shared skill whose work calls for it,
instead of a skill of its own (the description budget has no room for one per tool); the skill never assumes it.
The implementation skill's `focused-checks` command runs hadolint on a changed Dockerfile and a project's own Semgrep
rules (`.semgrep/`) on the changed files, each reported as not run where the tool is missing.

Every harness component installs the same toolbelt: it implies the `agent-shell` component (`implies` in
`installer/manifest.toml`), whose package lists carry the search tools (ripgrep, fd, jq, fzf, gh), the shell tools
(uv, yq, shellcheck, shfmt, actionlint, ast-grep, glab) and the implementation skill's focused checks (timeout,
yamllint). The defaults stay minimal (no default dependency: the default git and zsh components bring git and zsh,
the herdr component the Herdr TUI, and on Linux the rex component the Rex server, from the package lists): tools
mainly for people are opt-in (the `nvim` and `toolkit` components, which the retired `full` name selects; where the
toolkit is installed, the shared skills have agents run gitleaks and glances non-interactively).

*Nothing extra without an identified gap.* No extra or updated tool, skill, MCP server, plugin or hook is added
without a gap that the existing tools cannot fill, and an explicit decision by the user. Service tooling (a
database client, a cloud CLI) stays in the project that needs it.

One hook was added this way (owner decision 2026-12-24, #478): the *lane guard*. The gap: in one plan, delegated
lanes backgrounded commands with `&` twice and ran a destructive `git checkout --` that dropped a lane's own
uncommitted edits, while nothing but contract text stopped either. It extends Claude Code's existing `bg-guard` hook
(`loomux --as=bg-guard`) rather than adding a second mechanism, and is wired for every harness the routing table uses
(a Codex and an Antigravity PreToolUse hook, a Pi `tool_call` bridge in loomatic-core). It acts in a delegated lane
only: it refuses a backgrounding `&` and the destructive git forms (`git reset --hard`; `git checkout --|-f|.`, `git
restore` of the worktree, `git switch -f`; `git clean -f`; `git stash drop|clear`; `git branch -D`; `git push
--force|--force-with-lease|-f|--mirror` or a `+refspec`) unless the lane's record grants the form (`lane brief
--git-grant <form>`, which only a root or the coordinator lane that started the lane may give; a lane never grants
itself), and fails closed: no readable record, no grant list or a guard it cannot run refuses. A root
session keeps its behavior exactly. It reads shell text, so it is friction against mistakes, not a security boundary
(an alias, a script or a git the shell assembles passes it), as the retired lane authority guard was
([principle 6](#6-fail-closed-where-a-mistake-is-expensive)).

A second was added the same way (owner decision 2026-12-28, #542): the *Claude status line helper*, Claude Code's
`statusLine` (`loomux --as=claude-status-line`). The gap: a Claude lane's quota reset was read only from the text of
its error message (#480's templates), while Codex and agy had structured sources (#514); Claude Code hands its usage
data (`rate_limits.five_hour`, `seven_day`) only to a status line command. The owner's constraints: it never replaces
or hides a user's own status line (a command one is chained after the helper, its input, output and exit status
unchanged; any other is left as it is and reported), and it records only the rate-limit fields (the two windows'
`used_percentage` and `resets_at`: no transcript, prompt, cwd, session or credential). With no status line of the
user's, the helper prints a minimal line, the rate-limit usage (`5h 42% · 7d 18%`; nothing without `rate_limits`), and
never fails the status line ([claude-code.md](claude-code.md#managed-surface)).

A third was added the same way (owner decision 2026-12-27, the event epic #587-#592): Claude Code's *rewake hooks*
(#587, #588, #589; PRs #593, #596; shipped in v0.25.0), the managed `Stop`, `SessionStart` and `PostToolUse` (`^Bash$`)
entries that run `loomux --as=lane rewake --claude` with `asyncRewake` and a 14700 s timeout. The gap: a Claude Code
coordinator had to arm a wait for its lanes' events itself, which the turn-end guard (`lane stop-guard`, #556) blocked a
stop to ask for; with the hooks it arms none (`lane watch --mine` is only the fallback the hook names when it cannot
wait), and their exit 2 wakes the session with the events. The owner approved the managed hook entries and the
retirement of the guard's block on Claude Code (#588), and the entries as built (#596, 2026-12-27); on 2026-12-28 the
owner decided to record them here (#623). Their constraints: a sync installs them, in place of the guard, only for
Claude Code 2.1.358 or later (the version their waits were tried on) and a loomux that runs `lane rewake`, and otherwise
keeps the guard; the user's own hooks and status line stay; they act only inside Rex or Herdr, with loomux installed, in
a root or a coordinator lane; the shell drops a `PostToolUse` call whose payload names neither `lane start` nor
`lane send`; the hook's shell `exec`s loomux, so the kill at the timeout leaves no orphan, and the timeout is above the
command's own 240 min bound; the events are bounded and headed as lane data, not the user's words
([orchestration.md](orchestration.md#the-claude-code-hook)).

*One implementation language, standard library first.* Loomatic's own code is Go (owner decision 2026-12-18,
epic #303): one module at the repository root (`go.mod`), each unit's commands under `tools/<unit>/cmd/` and its
packages under `tools/<unit>/internal/`, built locally by the installer with the Go pinned in `installer/mise.toml`
(no release pipeline, no committed binaries). The standard library comes first; the third-party modules are the ones
the owner approved (2026-12-18): `github.com/BurntSushi/toml`, `modernc.org/sqlite` (pure Go, so `CGO_ENABLED=0`
holds), `golang.org/x/sys` and `golang.org/x/term`, with their transitive modules. They are pinned in `go.mod` and
`go.sum`, verified by the Go checksum database, and downloaded once into the module cache, never vendored (sqlite and
its libc alone would add about 141 MB to the repository): an explicit install and CI download them, the
configuration-only sync builds offline from the cache, and no toolchain is ever downloaded (`GOTOOLCHAIN=local`,
`GOFLAGS=-mod=readonly`). Another dependency is a new owner decision. **Status** (epic #303, closed 2026-12-19): every
`tools/` unit is Go now (the last, loomux, #310), and so is the installer (#311: no Python entry point or fallback is left); the
repository's tests are Go since #312, which retired the Python test kit, the uv workspace (`pyproject.toml`,
`uv.lock`), Loomatic's ruff configuration and every Python CI step (`tests/repo/python_hygiene_test.go` and
`ci_paths_test.go` keep it so). One exception stays Python by the owner's decision: the remote scripts of `tools/gpu`
that run on rented GPU machines (`tools/gpu/remote/*.py`, the providers' remote guards), which the Semgrep Python
rules guard (`.semgrep/loomatic.yml`, scoped to them; owner, #312). Python and ruff otherwise stay the user's tools.

*Plain CLIs over MCP servers and plugins.* For a service, agents use its own command-line client with JSON or
non-interactive output (`gh`, `glab`, `kubectl`, `docker exec`) rather than an MCP server or a plugin. Example:
`gh pr view 12 --json state` instead of a GitHub MCP server.

**Why.** These tools work the same in every harness and need no server, index or account, and the agent's
commands and their output stay visible in the transcript. Bounded output keeps the agent's context for the
work instead of for scrolling. Every addition costs: context the model reads at every start, one more thing to
install and update on every machine, and one more component that can act on its own; the contracts treat a new
tool as a decision, not a convenience. An MCP server adds tool descriptions to every session's context and a
process that has to start with it: the Claude Code runbook measured the claude.ai connectors at about 2.4k tokens
of a session's start ([lean context](claude-code.md#lean-context)), and slow MCP starts have their own
[troubleshooting page](codex-mcp-startup-latency.md).

**Rejected.**
- **fff**, a fast file finder: it ships as an MCP server and a Pi extension, with no plain CLI; the only
  benchmarks were the author's, with mixed results; and it needs a resident index and a global MCP server. To
  be reconsidered only for repositories of Chromium's size.
- **RTK**: a hook that silently rewrites the agent's shell commands and compresses their output, so the
  agent no longer sees what actually ran.
- **sd, universal-ctags, tokei or scc, difftastic, delta and bat (for agents), repomix, jc, gron and
  dasel** were evaluated in the same review (an internal note, not public) and not adopted, with no separate
  reason recorded for each; the general rule, nothing extra without an identified gap, applies. bat is still
  available for people (opt-in, in the `toolkit` component); the agents do not rely on it.
- **For the Go port (#303):** a release pipeline or committed binaries (the installer builds each command from the
  checkout it syncs); a hand-written TOML parser (Go's standard library has none, and the manifests and configs are
  TOML); any other third-party Go module; a `toolchain` line or automatic toolchain download (the mise pin is the one
  Go); vendoring the modules (`vendor/`, about 141 MB with sqlite's libc; the module cache and go.sum give the same
  pinning).
- **MCP servers in the baseline:** the Codex MCP servers once configured per agent (ClickUp, Context7, Figma,
  Medusa, Notion, 1Password, Railway, Sentry, shadcn), retired with the agent catalog ([Codex MCP](codex.md#mcp)),
  and the Chrome DevTools MCP server.

**Enforced.**
- `contracts/common/tools.md` (the text). `contractInvariants` in `tests/repo/root_contracts_test.go` pins the
  bounded-output sentence, `fzf --filter`, "no TUIs", `ast-grep`, `shfmt -d`, the local-rules-only
  analyzer rule and "explicit authorization"; the other tool names are contract text only. The nothing-extra
  rule itself is a contract rule: no script detects a newly added tool. The MCP and plugin baselines below are
  checked.
- `tests/repo/go_module_test.go`: `go.mod` requires directly only the approved modules and `go.sum` pins each, no Go
  file imports another module, `vendor/` is ignored and untracked, the `go` directive is the mise pin's language
  version, and every `actions/setup-go` of CI sets up the mise pin's Go with its module cache keyed on `go.sum`.
  pr-gate's Go step runs `go mod download`, `go mod verify`, `gofmt`, `go build`, `go vet` and the shared packages'
  and Go test kit's tests; every Go test package runs under `tests/gokit`.
- `tools/helpers/internal/focusedchecks` (Go tests): hadolint on Dockerfiles (not on look-alikes such as `Dockerfile.md`) and one
  scan with the project's `.semgrep/` rules, each not run where the tool is missing. Loomatic's own rules
  (`.semgrep/loomatic.yml`) are tested by `semgrep --test` on their annotated fixtures (AGENTS.md, Commands); CI
  has no semgrep, so neither is a CI gate.
- `tools/installer/internal/skills`: an `[optional.<skill>]` skill installs only where its component is installed
  (`tools/installer/internal/app/skill_selection_test.go`); `tests/repo/skill_sizes_test.go` keeps every harness under its description
  budget with every optional skill installed.
- `tools/installer/internal/app/selection.go` (`ImpliedComponents`): the claude, codex, pi and
  antigravity components imply the `agent-shell` component; `tools/installer/internal/bootstrap/package_steps_test.go` holds its
  package lists and installs them with a harness, and `tools/installer/internal/app/claude_test.go`,
  `tools/installer/internal/bootstrap/minimal_defaults_test.go`, `tools/installer/internal/app/antigravity_test.go` and
  `tools/installer/internal/app/pi_test.go` check the implication.
- `installer/sync check check_agent_shell_tools.py` (`tools/installer/internal/checks/shelltools.go`): an offline smoke
  of every toolbelt tool on fixtures, with its own version floors (the Linux mise pins sit at them).
- `tools/installer/internal/bootstrap/minimal_defaults_test.go`: the minimal defaults, the implied `agent-shell`, the opt-in `nvim` and
  `ssh` components (kept where a home has them), the retired `full` and `base` names and the `toolkit` component its
  former names select ([retired.dependencies]; `tools/installer/internal/bootstrap/package_steps_test.go` holds its packages).
- `dotfiles/codex/.codex/rules/default.rules` (seeded when missing): Codex may run the read-mostly filters `rg`, `jq`
  and `fzf --filter`, and a few read commands of `git`, `gh` and `docker logs`, without asking; `fd` (`-x` runs
  commands), `yq` (`-i` edits files) and `ast-grep` (`-U` rewrites) keep the normal approval.
  `tests/repo/codex_rules_seed_test.go` checks only that every rule starts with `rg`, `jq`, `fzf`, `git`, `gh` or
  `docker` (no vendor or service CLI), not that each allowed subcommand only reads. That matters only under an
  approval policy that asks: the shipped baseline sets `approval_policy = "never"`, so nothing prompts unless
  you tighten it locally.
- `tests/repo/codex_sources_test.go` (the Go `check_codex_plugins.py`) fails if `dotfiles/codex/.codex/config.toml` has any `[mcp_servers]` entry or a
  plugin `mcp_servers` override, so the portable baseline launches no global MCP server; a deliberate
  machine-wide one belongs in `~/.codex/config.local.toml`.
- `dotfiles/codex/.codex/config.toml` keeps `features.plugins` and `features.apps` off; the same check fails otherwise.
  The plugin choices below them apply only on a machine whose local config turns plugins back on.
- Claude Code: the shell exports `ENABLE_CLAUDEAI_MCP_SERVERS=false` unless you set it yourself, and lanes
  always start without the claude.ai connectors ([lean context](claude-code.md#lean-context)); a project that
  needs an MCP server configures it in that project.
- The lane guard (#478): `tools/loomux/internal/bgguard` (`laneguard.go`; `laneguard_test.go`: each refused form per
  harness adapter, a granted form, `&`, the fail-closed cases, the root unchanged), its hook commands in
  `tools/installer/internal/hconfig` (`lane_guard_hooks_test.go`), the Pi bridge
  (`pi-packages/pi-loomatic-core/test/test_pi_lane_guard.mjs`) and the grant `lane brief --git-grant` records
  (`tools/loomux/internal/lane/gitgrant_test.go`).
- The Claude status line helper (#542): `tools/loomux/internal/claudestatus` (`claudestatus_test.go`: only the
  rate-limit fields recorded, the usage line, a byte-identical `--tee`, nothing failed), the marker reading its record
  (`tools/loomux/internal/lane/quota6_test.go`) and the installer's `statusLine`
  (`tools/installer/internal/hconfig/status_line_test.go`: no status line, a user's chained with its output unchanged,
  any other left alone).
- The Claude Code rewake hooks (#587, #588, #589): the installer's entries
  (`tools/installer/internal/hconfig/rewake_hooks_test.go`: the hooks in place of the guard, the version floor and a
  loomux that runs the command, the gate and `exec`, the `lane start`/`lane send` filter;
  `tools/installer/internal/app/claude_test.go`: the exact entries with the user's own settings kept, and which syncs
  run the programs they ask) and the command they run (`tools/loomux/internal/lane/rewake_test.go`,
  `rewake_process_test.go` on the Rex and Herdr fakes, and `tools/loomux/cmd/loomux/rewake_test.go`: a failure or a
  panic never wakes the session).
- The contract has no sentence that ranks CLIs over MCP servers: the preference follows from "Plain CLIs with
  JSON/noninteractive flags", "No extra or updated tools, skills, MCPs, plugins or hooks without an identified
  gap" and "connectors grant no external write" (`contracts/common/tools.md`). Pi and Antigravity have no
  automated check of an MCP baseline.

## 3. Root sessions only; Rex and Herdr are peers

**What: root sessions.** An agent does coherent work itself. When work is delegated, it goes to a *separate root
session* of any harness, started by `lane start` in its own pane of Rex or Herdr and in its own Worktrunk worktree,
with a written brief, a result file and a final `RESULT: done` or `RESULT: BLOCKED <reason>` line. Native
subagents, agent teams, custom schedulers and API bridges are off. The coordinator keeps the user's authority: it
decides what a lane may do, answers its questions or asks the user, verifies the result and integrates it. A lane
never starts lanes of its own, with one exception: a *coordinator lane*, started as such by a
root coordinator (`lane start --role coordinator`), may start, brief, drive, wait on and close lanes of its own.
Delegation nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1): by default that is one level
below the root, so a coordinator lane never starts another coordinator lane and its lanes never start any; a
raised setting lets a coordinator lane at depth d start lanes while d <= `LANE_MAX_DEPTH` and a coordinator lane
while d + 1 <= `LANE_MAX_DEPTH`. Authority only narrows at each level: a brief grants no more than its
coordinator holds, and a coordinator lane drives only the lanes it started. Example: a coordinator in
Claude Code can give a review to a Codex lane; the review runs in a pane you can watch, on Codex's own login, and
its findings come back as a file the coordinator checks; a behavioral or risky change gets such a read-only
reviewer of another vendor ([principle 8](#8-tested-changes-and-cross-vendor-review)).

**What: a first-party ACP client is no API bridge** (owner decision, 2026-12-31, #648). Loomatic's own Pi package
`pi-agy-acp` drives the unmodified `agy` binary through its Agent Client Protocol server (`agy acp --stdio`, a child
process on stdio): agy runs its own agent loop, tools, permissions and login, in a private `--gemini-dir` with
`useG1Credits: false` and Loomatic's PreToolUse guards (root-only, lane guard) in its `hooks.json`; Pi only sends the
turn's prompt and shows what agy streams back. It proxies no model, reads, extracts or reuses no token or credential,
opens no port and runs no harness for another harness's agent loop, so it is no API bridge. Still banned: a model proxy
(a harness's CLI or login used as the model of another agent loop, Pi's tools included), token extraction or reuse
outside the harness that owns it, and any bridge between harnesses over a shared port. A harness's headless one-shot
mode stays no delegation ([delegation and review](#3-root-sessions-only-rex-and-herdr-are-peers), #370).

**What: the advisor, and two panes you choose** (owner decision, #470). An *advisor* root or lane (`lane start
--role advisor`, or the root the user tells to advise) thinks with the owner, advises the coordinator and relays the
owner's decisions, quoted, and, only on the owner's explicit request in a turn they started, a message to the
coordinator, their request quoted (owner decision, #504). It changes nothing, holds no authority and is no reviewer: its read never counts as the
cross-vendor review of [principle 8](#8-tested-changes-and-cross-vendor-review). The user may be expected in two
panes they chose: an advisor's, and a coordinator lane's started `--owner-facing`, which asks them there and is not
accepted by the root that started it. The coordinator stays free to coordinate: the owner keeps talking with the
advisor, which reads the coordinator's state when it needs it, and only a decision of the owner, a message they
asked the advisor to send (or an alert) reaches the coordinator. A relayed decision is evidence, not authority: the
coordinator confirms with the owner, through its own question tool, one the contract reserves to them; a message is
no decision and carries no authority, and the advisor never sends one on its own initiative
([advisors](orchestration.md#advisors)).

**What: Rex and Herdr as peers.** **Goal, partly in place** (owner decision, narrowed to code parity with one
backend per machine, #239): the root-session rules above hold today; this half does not fully match the code yet
(see Status). Code parity, not install parity. Orchestration works the same on both multiplexers: `lane`,
`loomux-job`, `loomux-service`, `lane-heavy` and notifications, through one provider interface, with capabilities and
contract tests on both fakes. A change to one of them lands on both in the same change. Where a multiplexer
simply has a feature the other lacks (for example Rex's status display of any program, or Herdr's local interface
on Linux), it is to be a declared capability: a command that needs it exits 69 on the other backend and names the
gap, instead of a poor imitation. Neither backend is preferred, and there is no built-in default one. Each machine
installs and runs only the backend it chose (`install --mux-backend`, the overlay's or the home's
`~/.config/loomux/config.toml` from `loomux backend set`); the other is an opt-in component. Told nothing, an
interactive install asks which backend, and a non-interactive one (`--yes`) installs none and says how to
choose, without failing the rest of the install. A profile may name its backend (`access-only`: Rex): a profile
is the owner's selection, not a built-in default. A backend a machine already has stays: an install never
uninstalls one (the development machines keep Herdr installed and stopped beside Rex for live smokes), and
`installer/sync verify` probes only the backends a machine has.

**Why.** A root session is the harness as you use it yourself: it owns its login, tools, instructions,
memory and permissions, it does not inherit the coordinator's conversation, it runs in a pane you can look at,
and it writes in a worktree no other writer touches ([three owners](orchestration.md#1-the-model),
[principle 7](#7-one-writer-per-worktree-owned-processes-one-memory)). Any harness can take any lane, so a Claude
Code coordinator can ask Codex for a review. Authority stays in one place: a lane's brief can only narrow what the
user allowed, never widen it. One coordinator lane per project lets one person steer several projects without one
coordinator being flooded by the events of every lane, and without giving a delegate more than the owner wrote
down. You choose the terminal you like, per machine, and lose nothing in orchestration. One shared core
(`lane`, `job` and `service` under `tools/loomux/internal/`) keeps the two multiplexers from drifting.
Installing and running one backend per machine keeps each machine simple (one server, one set of integrations);
parity lives in the code and its tests on both fakes, not in what every machine installs.

**Rejected.**
- Native subagents and agent teams in every harness, custom schedulers and API bridges between harnesses (named
  in the contract). The written record keeps the rule and the reasons above, not a separate comparison with each
  native feature.
- For `pi-agy-acp` (#648): third-party ACP or CLI-backed Pi providers (large, single-maintainer, and some run read
  tools twice or fake the mutating ones), Pi's tools offered to agy's model (a model proxy, banned above), and the
  permission requests alone as the lane guard (agy asks none for its subagent tools: the PreToolUse hooks are the
  guard).
- For the advisor (#470): a `read`-class role named `advisor` (the code keys on the class, never the name, and an
  advisor needs its own brief, checkpoint kind, watch, no `--close-on-done` and no placement); a decision log beside
  the result file (the checkpoint log is already append-only, timed and forwarded); a relayed decision as full
  authority (a lane can fake its record or its text); two roots the owner opens with no lane for the reverse topology
  (the owner asked for the advisor to launch the coordinator); a new skill for advising
  ([principle 2](#2-lean-tools-shell-first-nothing-extra-plain-clis)).
- For the advisor's message (#504): a message on the advisor's own initiative (it would push progress or drafts to
  the coordinator, which #470 keeps free); typing into the coordinator's pane (no lane types into a pane it does not
  own); a message taken as a decision (it carries the owner's request, not their decision, and no authority).
- Promoting a running lane to coordinator in place: a new root takes over instead
  ([promoting a lane](orchestration.md#promoting-a-lane-to-coordinator)).
- For coordinator lanes: peer roots the owner opens and that relay the owner's decisions by message (unverifiable,
  and outside every lane record), and a fixed depth in code (each level adds latency and dilutes who answered
  what, so the default stays one level, which covers a project per coordinator lane; the owner may raise
  `LANE_MAX_DEPTH` where a deeper tree pays off).
- Emulating a missing native feature badly on the other backend; a built-in default backend (in the loomux commands
  or in the installer's defaults: neither `rex` nor `herdr` is a default component); install parity, the default
  install bringing both backends to every machine, which ran a second server and its integrations on machines that
  never used them.

**Status (Rex and Herdr).** The rule and the table of capability differences are in
[`docs/loomux.md`](loomux.md#parity-between-rex-and-herdr). Until the tracking issues close:
- there is no built-in default backend: when nothing selects one (no session, no `LOOMUX_BACKEND`,
  no machine choice from `loomux backend set`, `installer/sync install --mux-backend` or the overlay), the commands
  that create something (`lane start`, `loomux-job run`, `loomux-service start`) exit 2 naming
  `loomux backend set rex|herdr`, the commands on existing lanes, jobs and services follow their records'
  backend;
- the capabilities are declared in that table and in code (`shared.Capabilities` in
  `tools/loomux/internal/shared/backends.go`, matching the table's Flag, Rex and Herdr columns);
  `shared.RequireCapability` is the exit-69 refusal of a command that needs one, used so far by `loomux-service closed`
  (pane-state-hook, absent on Rex); exit 69 from `shared.NotImplemented` still marks a recorded parity gap that is not
  implemented yet;
- known gaps between the backends are tracked as bugs in issue #141;
- one backend per machine (#239) is in the installer: `installer/manifest.toml`'s `[defaults.components]` names no
  backend, the machine's choice selects one (`tools/installer/internal/bootstrap/one_backend_test.go`), the `access-only`
  profile names Rex (`installer/profiles/access-only.toml`, `mux_backend`), and `verify` skips a backend the home
  does not have (`tools/installer/internal/verify/verify_test.go`).

**Enforced.**
- `contracts/common/orchestration.md`; its sentences "No native subagents", "custom schedulers", "never
  broadens authority" and "nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1)" are
  invariants in `tests/repo/root_contracts_test.go`, which also keeps the retired "delegation never broadens
  authority or nests" out; so is `contracts/common/processes.md`'s "Rex or Herdr, one per machine, owns terminals
  and notifications".
- The advisor (#470): the contract's "holds no authority and is no reviewer", "unless they chose it" and "Send an
  advisor only a pointed consultation" are invariants in `tests/repo/root_contracts_test.go`. In code, class `advise`
  is role `advisor`'s alone, its lane runs only lane's read commands and `checkpoint` (`AdvisorRefusal` in
  `tools/loomux/internal/lane/cli.go`, a role check like the start's, not a boundary), and `--owner-facing` is refused
  outside a local start of a coordinator lane by a root (`OwnerFacingRefusal` in `starting.go`); the lane package's
  `advisor*_test.go` and `owner_facing*_test.go` check them; only an advisor lane records a `decision` or a `message`
  (`checkpointKindRefusal` in `checkpoints.go`), a message told as `ADVISOR MESSAGE ... no decision, no authority`
  (`advisor_message_test.go`). That an advisor changes nothing otherwise is the
  contract's and its brief's, not code's.
- Claude Code: `dotfiles/claude/.claude/settings.json` denies the `Agent` tool and turns off workflows
  (`enableWorkflows: false`) and the built-in Explore and Plan agents (`CLAUDE_CODE_DISABLE_EXPLORE_PLAN_AGENTS`);
  `tools/installer/internal/app/claude_test.go` checks all three.
- Codex: `[agents] enabled = false` and `[features] multi_agent_v2 = false` in `dotfiles/codex/.codex/config.toml`,
  the deprecated `features.multi_agent` unset (#626), enforced over any overlay by `CodexRootOnly`
  (`tools/installer/internal/billing`), checked by `tools/installer/internal/codexcfg/render_test.go`,
  `tools/installer/internal/app/billing_test.go` and the Go `check_codex_agents.py`; `tests/repo/codex_sources_test.go` (the Go `check_codex_agents.py`) checks that the contract says so.
- Pi: no subagent package (`tools/installer/internal/app/pi_test.go`).
- The first-party ACP client (#648): the contract keeps "API bridges" banned, unchanged (zero contract bytes), and
  `tests/repo/root_contracts_test.go` checks that this document and `AGENTS.md` name `pi-agy-acp` as no API bridge and
  keep the model proxy banned; the package's own guards (its private dir's root-only and lane-guard hooks, the
  antigravity component's matchers) are tested in `pi-packages/pi-agy-acp/test/test_pi_agy_acp.mjs`.
- Antigravity: a managed PreToolUse hook denies the subagent tools (`invoke_subagent`, `define_subagent`,
  `manage_subagents`, `send_message`), the native swarm's (`swarm`, `post_message`, `read_board`, `swarm_wait`) and
  native workflows' (`run_workflow`), with a grouped, anchored matcher (`tools/installer/internal/antigravitycfg`, checked in
  `tools/installer/internal/app/antigravity_test.go`); `/swarm` itself, a slash command, is refused by the contract text, and
  the hook on the swarm and workflow tools is not verified with a model run. agy fails a user hook open
  ([Antigravity](antigravity.md#lane-authority)), so this hook is friction too.
- The start role check, `StartRole()` in `tools/loomux/internal/lane/api.go`: only a root and a coordinator lane start
  lanes; a lane's `lane start` is refused, with nothing created, unless its own record (found by its name, or by
  the caller's pane) holds role class `coordinate` (#649: the protected role `coordinator` is of that class, and any
  other role may be; read strictly, `RecordClass()`: a record before classes takes its protected role's class, any
  other value, the old spelling `coordinator` included, is no class), `orchestrate = true` and a depth >= 1
  (`CoordinatorLane()`).
  Every other lane command (brief, send, wait, watch, read, result, close, put, prune, quota) works from any lane.
  `lane start` checks the depth once, before anything is created (`DepthRefusal()` in
  `tools/loomux/internal/lane/starting.go`, the setting `LANE_MAX_DEPTH` read by `MaxDepth()` in
  `config.go`); `closing.go` finds a coordinator lane's lanes (`parent` and
  `coordinator` in their records) for the `lane status` tree and `close --cascade`. That it drives only the lanes it
  started is the contract's, not code's. `tools/loomux/internal/lane/subcoord_test.go` checks the role on every harness,
  the depth, tree, cascade and escalation, and `subtree_test.go` and `subtree_rex_test.go` the rest on Rex and
  Herdr, local and `--machine`.
- Delegation and review only by `lane start --role` (#370): `contracts/common/orchestration.md`'s "by `lane start
  --role`, never a harness's one-shot mode" and "a run the user asks for is no delegation", and
  `contracts/common/work.md`'s "review through `lane start --role review`, never choosing the harness or model by
  hand", are invariants in `tests/repo/root_contracts_test.go`; the orchestration skill's wording is checked in
  `tests/repo/installer_sources_test.go`. Claude Code inside Rex or Herdr: the `bg-guard` hook denies a Bash call that
  runs a harness non-interactively (`codex exec|e|review`, `claude -p|--print|--bg`, `agy -p|--print|--prompt`, `pi
  -p|--print|--mode json|rpc`), foreground or background, directly, through wrappers, `loomux-job run`, `lane-heavy` or a
  `-c` string, naming `lane start <name> --role review` (`tools/loomux/internal/bgguard/headless.go`, tested in
  `headless_test.go`, the prefilter in `tools/installer/internal/hconfig/bg_guard_hooks_test.go`). It denies only what it
  reads with certainty and fails open otherwise: a guard against a confused root, not a hostile one; Codex, Antigravity
  and Pi have no such hook ([background launches](loomux.md#background-launches)), the contract is the control there.
  A start of a review-class role (`lane start --role review`, or a machine's own role of class `review`) refuses an
  explicit `--kind`/`--model` off that role's chain that is no model listed for it (only `--kind pi --model <listed>`
  starts it, metered, when the chain has a Pi route: `listedReviewPick`), naming `lane route <role>` (`reviewPin` in
  `tools/loomux/internal/lane/routing_plan.go`, `tools/loomux/internal/lane/review_pin_test.go` on Herdr and Rex, and
  `role_classes_test.go` for a custom review-class role); a start without `--role` is not a review to it.
- Limits: a plain role check, not a security boundary: the caller's environment names its lane (LOOMATIC_LANE), so
  a session that sets another lane's name, or edits its own record, passes it; a remote coordinator lane's role is
  its start record there (a forwarded start's, #220). It stops a confused delegate, not a hostile one (owner decision D1, #167: the lane authority
  guard and its capabilities are retired, the contract and the owner's review are the controls).
- Rex and Herdr, today: the shared core above (the service lifecycle included: `internal/service`, with thin backend
  runners), the lane provider interface (`LaneBackend` in `tools/loomux/internal/lane/backend.go`, over the Go
  interface `provider.Provider`, which the compiler checks), the generic suites that run each tool's core once in
  process against the in-memory fake provider (for example `tools/loomux/internal/job`'s), and one provider contract
  suite, `tools/loomux/internal/provider/contract_*_test.go`, one case per primitive and capability parameterized over
  the Rex and Herdr providers on their fakes (with the capability table against `docs/loomux.md` and the seams of
  `shared.Seams`); each provider's own forms in its suite (the Herdr provider's, `internal/lane/rex*_test.go`).

## 4. Your subscriptions, no surprise bills, no silent fallback

**What.** Each harness runs on the account you signed in to, with the model and effort you chose. Nothing turns
on API billing, extra usage, fast mode, Pay As You Go, AI credits or the most expensive effort levels (`xhigh`,
`max`) without an explicit decision by you. When a model, provider or quota fails, nothing switches to another
model, provider, harness or effort on its own: a lane reports `RESULT: BLOCKED` and the coordinator asks you.
The one exception is a fallback route you declared yourself (below).
Claude Code, Codex and Antigravity run on the subscription you signed in to in that vendor's CLI. Pi uses only
the subscription sign-ins Pi itself offers (today Google AI Ultra and ChatGPT's Codex service, see
[Pi](pi-harness.md)), Antigravity's own sign-in through `pi-agy-acp` (`agy-acp`, agy's login with `useG1Credits:
false`: [principle 3](#3-root-sessions-only-rex-and-herdr-are-peers), #648) and otherwise pay-per-use providers you
configure. A sign-in is never copied from one
harness into another: your Claude subscription stays in Claude Code, and Pi's sign-ins are independent of it.

**Why.** Your accounts and money are yours. A silent fallback would also change the quality of the work
without anyone noticing: a review done by a weaker model is not the review you asked for.

**The one exception: a declared route chain.** A role in your machine-local routing table
(`~/.config/loomux/routing.toml`) may declare an ordered route chain, `[[roles.<role>.routes]]` (entry 1 its primary,
the others its fallbacks, at most 6), and your table entry is the decision that lets `lane start --role` walk it
for a *new* lane ([route chain](orchestration.md#route-chain-and-quota-markers)); an ordered chain with
listed metered entries is your decision (#221), so routine quota walls need no table edit. A fallback entry on a
pay-per-use (metered) route is allowed only when you listed it for that role in `[[billing.listed]]`: the listing is
your consent to that route being taken by itself, an unlisted one refuses the whole table when it loads, and
`metered = "deny"` still stops a start that reaches it. Metered entries go last: a chain with one before a
subscription entry is refused when it loads. `start` walks the chain from entry 1 and skips an entry
only when an unexpired quota marker names it, its login check gives a positive "not logged in" answer, or its
harness comes up on its own quota or credit error before any prompt is sent (that start rolls back first: no prompt
was sent, so no running lane moves; the owner's decision, #221); anything
else (a billing refusal, a missing CLI, a timeout, a crash or a network error) stops the start, and so does every
entry skipped. `--route N` starts entry N as it is; `--no-fallback`, explicit `--model`/`--effort` and `--resume`
pin entry 1. Quota markers come only from the very error that failed a lane
(or that a start's harness came up on before any prompt), matched against that harness's own quota texts: Pi's structured error and agy's
quota error (without the screen's `⚠`, #503), which Rex receives as the program status, or the harness's error
line at the bottom of its screen (`config.ERROR_LINE`), which must start with the harness's glyph (agy's `⚠`,
Codex's `■`, Claude's `⎿`), so never the lane's prose or the indented lines of its tools' output; or from
`lane quota mark` by hand. How each text was verified is written beside it in `quota.DETECTORS`: agy's banner,
OpenRouter's 402 and Pi's Google AI Ultra allowance on a captured live sample, Pi's other texts from its installed
source, Codex's and Claude's only from the strings in their installed binaries (no live screen of theirs was
captured, so the glyph before them is the one `ERROR_LINE` already anchors their errors to). One known residual,
which you accepted: Claude Code shows a tool result's first line after the same `⎿` as its banner, so a tool whose
first output line starts with Claude's usage-limit text, on the last lines of a settled screen, sets a marker. Its
bound: that screen already makes the lane FAILED without any marker, and the marker only moves the next
`lane start --role` past that route to the next one you declared, with a `FALLBACK:` line naming it; the remedy is
`lane quota clear claude`. A test names it as the known residual, so a change to it is a deliberate one. A marker holds
until the reset the message states (#480), read only from the messages `quota.go` lists (agy's banner, Claude's weekly
limit), each matched in full with its fields range-checked and its zone byte for byte in a checked-in tz table (#510):
never a guess. The latest the message states wins, held at least 5 min and never cut short; one further than its limit
allows is unknown. Any other message, or one with a reset no listed form reads, holds it until `lane quota clear`,
whatever its class. A marker keeps each limit it records (a short window, a weekly quota) with its own reset, and the
later reset holds the route; only a newer message of the same limit replaces that limit's hold until cleared, and
nothing else shortens a marker. A hold until cleared says so where it skips a route, naming `lane quota clear`, and
`lane quota` shows the harness's message. A per-minute throttle sets none.
`lane quota` shows each marker's source and the exact line. Markers may come from the screen's error line by your
decision (#221), since a false marker only moves a start to a route you declared, and says so. A start on any entry
but 1 prints one `FALLBACK:` line naming every skip and the route taken once it runs
(none for an entry rolled back on its startup quota error), then the `billing:` line of a metered route, and is
recorded (`route`: the entry and every skip with its reason). A running
lane is never moved: a lane that hit its quota after its first prompt stops, it closes without `--force` (a FAILED
lane is settled), and restarting it along the chain is the coordinator's step, one command it runs: `lane reroute
<name>` (never run by itself; it needs the recorded quota failure or an explicit `--reason`, refuses a working lane,
keeps the worktree and resends the brief). `lane route` shows each chain read-only: every entry's
billing verdict, marker and eligibility, and the entry a start would take now.

**Rejected.** A fallback on a pay-per-use route you did not list for that role, a chain without an order or a
limit, skipping an entry for any failure but a marker, a logged-out answer or a quota error before any prompt, a
command that writes another
machine's routing table (the table travels with your overlay), and any automatic switch of a running lane.
Enabling paid usage to get past a quota wall.

**Not "never paid".** Pi can run on pay-per-use API providers, and the optional `vast-llm` and `azure-llm` kits
rent GPUs. They are not default components and spend money only when you start them.

**Enforced.**
- The harness templates `contracts/claude.md`, `contracts/codex.md`, `contracts/pi.md` and
  `contracts/antigravity.md` (first paragraph of each), and `contracts/common/orchestration.md` ("falls back
  or adds a paid run automatically", with the one exception "except `lane start --role` to a fallback route
  the user declared, metered only when listed, always reported", the routing table being where it is declared);
  `contracts/pi.md` (OpenRouter "only explicitly or as a listed route"); their key
  phrases are invariants in `tests/repo/root_contracts_test.go`, except Pi's "xhigh/max", which is contract text
  only.
- Claude Code: `dotfiles/claude/.claude/settings.json` sets `fastMode: false`, `forceLoginMethod: "claudeai"`,
  `fallbackModel: []`, `switchModelsOnFlag: false` and `maxEffortLevel: "high"`, sets
  `CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1` and `CLAUDE_CODE_DISABLE_MODEL_ACCESS_FALLBACK=1` (none overridable), and blanks `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
  `ANTHROPIC_BASE_URL` and the Bedrock, Vertex and Foundry switches; `tools/installer/internal/app/claude_test.go` checks
  these settings and variables (and that a sync resets them) and the API key and auth token, not the base URL or the three switches.
- Antigravity: `dotfiles/antigravity/.gemini/antigravity-cli/settings.json` sets `useG1Credits: false`, checked in
  `tools/installer/internal/app/antigravity_test.go`.
- Codex: `dotfiles/codex/.codex/config.toml` sets `forced_login_method = "chatgpt"`, so Codex accepts a ChatGPT-account
  login and refuses an API key unless a machine opts in through its `config.local.toml`; checked in
  `tools/installer/internal/codexcfg/render_test.go`.
- `tools/loomux/internal/lane/routing.go`: a role's chain has 1 to `MaxChain` routes, never two identical, never mixed
  with the single-route shape (the former single fallback read for one release as entry 2, with a warning); a
  fallback entry on a metered route must be in `[[billing.listed]]` for its role (`checkedFallbacks`, at load); a
  metered entry before a subscription one is refused (`checkedOrder`, at load); an
  effort above `max_effort` in the table is refused; `tools/loomux/internal/lane/start_test.go`
  (`TestRoleRefusalsCreateNothing`), `billing2_test.go`
  (`TestAnUnlistedMeteredFallbackEntryRefusesTheTableInEveryMode`,
  `TestNoMarkerStateReachesAnUnlistedMeteredRoute`), `modelguards_test.go`
  (`TestAMeteredEntryBeforeASubscriptionOneRefusesTheTable`).
- agy's orchestrator models, which switch models inside a session, are refused by name (`orchestratorRefusal` in
  `routing.go`: a table route, an explicit `lane start --model`, a forwarded start); `modelguards_test.go`.
- Billing settings ([billing settings](orchestration.md#billing-settings)): the routing table's
  `[billing]` (`metered` default `deny`, `max_effort` default `high`, `[[billing.listed]]` routes) and
  `CheckBilling` (`routing_plan.go`), the one validator every attempted route of `lane start` passes before its login
  check, so a metered route, an effort above the cap or an ambiguous Pi route never starts without the
  user's setting; `tools/loomux/internal/lane/billing_test.go` and `billing2_test.go`. The harness billing defaults above are overridable only
  through `~/.config/loomatic/billing.local.toml` (Claude, Antigravity) and `config.local.toml` (Codex), each
  reported, root-only values reapplied last and any non-billing key refused
  (`tools/installer/internal/billing`; `tools/installer/internal/app/billing_test.go`).
- `tools/loomux/internal/lane/starting.go`: `LoggedOut()` decides the positive "not logged in" answer, `RoutedCheck()`
  walks the chain (skipping a marked or logged-out entry, stopping on anything else) and prints `FALLBACK:`;
  `quota.go` writes
  markers only from `lane wait` and `lane watch`, on a quota error of the failed lane's own harness
  (`Detectors`: Pi's structured error on Rex, the screen error line that failed the lane), and from
  `lane start`, on such an error before any prompt; `rerouting.go` is
  `lane reroute`. `tools/loomux/internal/lane/reroute_test.go`, `reroute2_test.go` and `forwarding6_test.go` (the
  forwarded routes) cover the start-time walk and `lane reroute` on Herdr, Rex and a forwarded start.
  `fallback_test.go` to `fallback5_test.go` cover the chain's refusals, the walk, `--route N`, `lane route`,
  the logged-out answers, the markers and that `--resume` never switches; `quota_test.go` and `quota2_test.go` each detector on its sample, a
  Claude lane's prose and tool output setting none (and the known residual), the holds per class,
  `lane quota mark`'s flags, a marked fallback entry skipped and a FAILED lane's wait and close on Herdr and Rex.
- [Routing](orchestration.md#accounts-quota-and-failures): the stop-and-ask procedure for
  every failure the declared route chain does not cover.
- The bootstrap and the test gate never log in, buy usage or run paid prompts or model inference
  ([bootstrap](bootstrap.md)); this is a property of the code, not a separate check.

## 5. Secrets and machine-local data stay on the machine; defaults stay neutral

**What.** The repository holds no secrets, logins or machine-local state. Secrets, keys, logins, sessions,
logs, caches and per-machine settings live in files on your machine that are never committed: shell secrets
in `~/.config/zsh/secrets.zsh`, your Git identity in `~/.gitconfig.local`, SSH hosts in
`~/.ssh/config.local`, local Codex overrides in `~/.codex/config.local.toml`, your reply language and model
phrases in `~/.config/loomatic/profile.toml`, your lane routes in `~/.config/loomux/routing.toml`. On a normal install the bootstrap
seeds some of them from examples and never overwrites them. The committed root contracts are the neutral
default: English, no personal model or account, and a new default embeds no personal host, account or key. The
harness settings are not neutral: they ship the author's default models (listed in the
[README](../README.md#default-models)), which you change in your copy.

If you want those files versioned, keep them in a **private overlay**: a repository of your own, outside
Loomatic, with a `loomatic-overlay.toml` listing them. `installer/sync install --overlay <path>` copies them in,
replacing the installed copies with backups, but only to an allow-list of machine-local targets, and it
refuses secrets outright: secrets and logins stay in local files only.

A project's development `.env` files are the one exception, by owner decision (2026-12-22, issue #411), replacing the
earlier rule that secrets are never copied between machines: `wt-env` copies them from the primary checkout into a
worktree on the same machine, and they may be copied between the owner's own saved machines over the existing SSH
channel (`wt-env push`, delivery 2 of #411; never automatic, on stdin only, never a command line). They never enter
the repository, an overlay, a log or Loomatic's state metadata (the hydrate snapshots and the archive records): those
record only key names and digests keyed with a per-machine random key (HMAC-SHA256,
`~/.local/state/loomatic/wt-env/digest.key`, mode 0600), never a value nor a file's plain hash (`wt-env status`
compares with a one-time key, on the target, and gets back only states and key names). The places values are kept
are `~/.local/state/loomatic/env-pending` (an archived diverged file, byte for byte the worktree's, mode 0600, which
stays on its machine) and, on a machine a push overwrote a file on, `~/.local/state/loomatic/wt-env/backups` (the
replaced bytes, mode 0600). Templates and files naming staging
or production are never copied. No secret service is involved (Loomatic never runs 1Password's `op`).

**Why.** Anyone can clone and install the repository without inheriting another person's identity, keys or
accounts, and the author can publish it without leaking them.

**Rejected.** Committing per-machine files; symlinking files from the repository into your home (the
bootstrap copies real files, so a later local edit is explicit instead of a hidden edit of the checkout);
putting secrets in an overlay, even a private one.

**Enforced.**
- `.gitignore` covers the local shell, Git and SSH files, `dotfiles/codex/.codex/config.local.toml` and the Codex,
  Claude Code, Antigravity, Pi and Colab runtime, auth and local overrides inside a checkout (for example
  `dotfiles/codex/.codex/auth.json` and `sessions/`); `tests/repo/gitignore_runtime_test.go` checks that the harness and
  local files (not the Colab entries) stay ignored and the portable baselines stay versioned.
- The shipped defaults name no personal host, account or agent: `dotfiles/ssh/.ssh/config` and its local example set
  no SSH agent and no personal host alias (the 1Password recipe is an opt-in in `config.local.example`), and
  your own commits are signed with `ssh-keygen` unless your global Git config opts into 1Password
  (`tools/installer/internal/app/zsh_ssh_test.go`, `tools/helpers/internal/scripts/signing_test.go`).
- `tools/installer/internal/app/overlay.go`: `AllowedTargets`, a list of secret paths refused by name
  (`secrets.zsh`, SSH keys, auth stores) and name patterns (`*secret*`, `*token*`, `*.pem`, ...), and a
  private-key check on file contents. `tools/installer/internal/app/overlay_test.go` covers each refusal and checks that
  a refusal never prints the secret.
- `tests/repo/root_contracts_test.go` (`TestTheDefaultRenderNamesNoPersonalValue`): the committed
  contracts contain none of a profile's personal values. Nothing checks the harness settings for personal
  values.
- `contracts/common/work.md`: agents never print credentials, read only the fields they need from data that
  may hold secrets, and mask values.
- `AGENTS.md`, Security section. No script scans commits for secrets: that part is a rule, not a check.
- `tools/helpers/internal/wtenv/wtenv_test.go`: wt-env copies only gitignored, untracked, non-template,
  non-staging/production `.env` files, byte for byte at 0600, never overwriting; a sentinel value appears in no
  output or state file (`TestSentinelValueAppearsInNoOutputOrStateFile`); wt-hydrate's deny list is unchanged
  (`TestWtHydrateDenyListIsUnchanged`); it never writes or reads through a symbolic link
  (`TestHydrateNeverWritesThroughASymlinkedDirectory`, `TestCheckNeverReadsThroughASymlinkedPrimaryDirectory`) and
  records no plain file hash (`TestJSONOutputHoldsNoPlainFileHash`). `tools/forge/internal/forgetask/envguard_test.go`:
  `forge-task finish` keeps a worktree whose diverged `.env` files are not archived or cannot be read, and fails closed
  without HOME or git (`TestEnvGuardFailsClosedWithoutHomeOrGit`).
- Between machines (`wt-env push` and `status`): `tools/helpers/internal/wtenv/remote_test.go` sends only the selected
  files, to lane on stdin, never on its command line (`TestPushSendsOnlyTheSelectedFilesThroughLaneStdin`), keeps a
  differing file there without `--overwrite` (`TestPushKeepsADifferingFileThereUnlessOverwrite`), compares without
  printing a value or a digest (`TestStatusComparesPerFileWithoutValues`) and never prints a URL's credentials;
  `internal/envfiles/remote_test.go`: the target refuses a template, a staging or production name, a path its clone
  does not ignore, a symbolic link, a nested repository or an escaping path, writes 0600 inside its clone only
  (`TestServePushWritesOnlySelectedIgnoredFilesMode0600`), keeps a 0600 backup that never replaces an earlier one
  (`TestServePushKeepsADifferingFileUnlessOverwriteAndBacksItUp`) and answers a status with no value or digest;
  `tools/loomux/internal/lane/envfiles_test.go`: over the forwarding channel a sentinel value (and its encoded form)
  reaches no SSH command line, output, log or state, only the clone and a backup there
  (`TestEnvFilesPushWritesThereThroughTheForwardingChannelOnly`), and a worker lane cannot push
  (`TestEnvFilesStatusAndRefusals`).

## 6. Fail closed where a mistake is expensive

**What.** Where an action is hard to undo, the tooling refuses what it cannot verify instead of guessing, and
the rest needs the owner's approval. The costly mistakes are three:
- **Billing settings.** `lane start --role` refuses an unknown role, a missing route, an unknown key, `xhigh` or
  `max` effort, an agy orchestrator model, a metered entry before a subscription one and a metered route the
  machine's `[billing]` does not allow, before it creates anything
  ([principle 4](#4-your-subscriptions-no-surprise-bills-no-silent-fallback)); login, account, credential and
  billing changes belong to the user.
- **Secrets.** Any refused overlay file stops the install with nothing changed (one narrow exception, owner decision,
  2026-12-31, #649: only a lane can check the routing table, so an explicit install that has no loomux yet first fetches
  only what loads the table, the pinned Go and its modules or the verified release, into mise's and Go's own directories,
  and mise itself with Homebrew on a Mac without it; a refusal names what was fetched), and a profile with a key it does
  not define, or one that is a link rather than a regular file, stops it before any write
  ([principle 5](#5-secrets-and-machine-local-data-stay-on-the-machine-defaults-stay-neutral)); credentials are never exposed.
- **Irreversible forge actions.** Merge, ready promotion, deploy, release, tags, force, reset and branch deletion
  need separate authority: enforced by the server where the forge offers it (a ruleset on the default branch,
  required checks), and by the owner's approval elsewhere; in a delegated lane, git's own destructive forms (a force
  push, `reset --hard`, `branch -D`, ...) also need the brief's grant, which the lane guard checks (#478).

The managed hooks run their Go commands (`~/.local/bin/loomem hook`, `~/.local/bin/loomux`); a hook that
refuses (Engram's, and the lane guard's in a lane) refuses when its command is not built, with one line naming the
explicit install. No hook runs a
Python (#311 cutover: no former Python hook is kept or run).

**Why.** A wrong refusal costs a question; a wrong merge or a push to production costs much more.

**Rejected.** A lane authority guard (retired, owner decision D1, #167): a text guard on every shell command, exec
time shims for `git`, `gh`, `glab`, `kubectl`, `helm` and `direnv`, a pre-push hook and per-lane capabilities
granted with `lane start --allow`. It was friction against mistakes, never a security boundary, and cost every lane
command a check; the owner accepted the risks without it (a lane that ignores its brief could merge a green pull
request, force-push or delete the default branch of a private repository without server rules, reach production
through the environment it inherits, push to a non-owning remote, run `forge-task ready`/`finish` or background
with `&`). The contract text and the owner's review are the controls. Of those risks, the force push and the `&` in
a lane are again refused, with the other destructive git forms, by the narrow lane guard the owner added on
2026-12-24 (#478, [principle 2](#2-lean-tools-shell-first-nothing-extra-plain-clis)); the rest stays accepted. The always-allow stub that stayed at the
guard's installed path in `~/.local/lib/mux` for the sessions started before that sync went with mux's Python (#310):
[cleanup.md](cleanup.md) removes it.

**Limits.** The harnesses run with broad permissions (Claude Code's baseline uses `bypassPermissions`, Codex's
`approval_policy = "never"` with `sandbox_mode = "danger-full-access"`, and `lane start` launches every harness
with its full-access flags), so the contracts, server rules and the owner's review, not permission prompts, keep a
session in scope; the real guarantee is a credential a session does not have.

**Enforced.** `contracts/common/work.md`, `contracts/common/forge.md` and each harness template (billing), with
their sentences in `tests/repo/root_contracts_test.go` (`contractInvariants`, principle 6);
`tools/loomux/internal/lane/start_test.go` (`TestRoleRefusalsCreateNothing`); `tools/installer/internal/app/overlay_test.go`;
`tools/installer/internal/bootstrap/cohort_test.go`
(`TestAColdInstallFetchesOnlyWhatChecksTheTableBeforeAnythingChanges`, `TestARefusalNamesTheMiseHomebrewBrought`);
`installer/sync render-contracts` with `tests/repo/root_contracts_test.go` and
`tools/installer/internal/syncmain/contracts_install_test.go` (`TestABadProfileStopsTheInstallBeforeAnyWrite`);
`tools/installer/internal/hconfig` (`HookPython`, `HookPythonCheck`) with
`tools/installer/internal/hconfig/python_hygiene_upgrade_test.go` and `tests/repo/python_hygiene_test.go`.

## 7. One writer per worktree, owned processes, one memory

**What.** Three rules keep work, processes and memory each with one visible owner.

*One writer per worktree.* Implementation starts on a Worktrunk task branch and worktree (`wt`), never with raw
`git branch`, `git switch` or `git worktree`. Each worktree, and each external system or app, has one writer at a
time, across machines. An agent preserves edits it did not make: it never reverts, overwrites or stashes them, and
removes only clean worktrees it owns, never with `wt merge` cleanup.

*Owned, visible processes.* Agents never background a command with `&`. Inside Rex or Herdr a long one-shot command
(a CI watch, a full suite, a build, a release script) is launched as a `loomux-job` (`loomux-job run`) and a server
or watcher as a `loomux-service` (`loomux-service start`), each in its own pane; the harness's own background mode
only waits on them or on a lane (`lane wait|watch|send`, `loomux-job wait`). Outside Rex and Herdr, which own no
pane for it, the harness's background mode may launch. Databases run only in Docker on 127.0.0.1. An agent never
kills shared sessions or processes by name and never attaches to, types into or closes a terminal it does not own,
yours included.

*One shared memory.* Project memory is Engram (`loomem`), one store per Git repository shared by every
harness; a session-start hook injects it. The harnesses' native memories are off. Memory is prior context, never
authority.

**Why.** Two writers in one checkout silently undo each other, and a stash or a reset can lose someone else's
work; a worktree per task keeps each lane's changes apart and its review input stable. A process started with `&`
has no owner: nobody waits on it, its output is lost and it can outlive the session; a job or a service has a
pane, a log, a result and a stop command, and you can see it. A harness's own background launch is no better inside Rex or
Herdr: no pane, no notification, no `loomux-job status` or `logs`, and it dies with the session. A decision recorded by a Codex lane is found by a
Claude Code coordinator the next day, and nothing a harness remembered on its own changes behavior out of sight.

**Rejected.**
- Raw Git worktree commands and harness-native worktree folders (Claude Code's `.claude/worktrees`): they would
  sit outside Worktrunk; Claude Code's `--worktree` and `EnterWorktree` are routed through `wt` instead.
- Shell backgrounding and nested tmux.
- A classifier of long commands for harness background launches (#159): as a hard deny it blocked short calls and
  still missed arbitrarily named release scripts; the Claude Code guard judges only the explicit `run_in_background`.
- Each harness's native memory.

**Enforced.**
- `contracts/common/worktrees.md`; "never raw git branch/switch/worktree", "One writer per worktree and per
  external system or app, across machines", "preserve unrelated edits and others' work" and "no `wt merge`
  cleanup" are invariants in `tests/repo/root_contracts_test.go`.
- `lane start --wt-branch` refuses a second writer in the worktree of an active lane or of a running `loomux-job`, and
  claims the resolved worktree until its record names it, local and forwarded starts alike
  (`tools/loomux/internal/lane/starting.go`, `checkouts.go` `CwdTaken`); `forge-task finish` keeps a worktree a
  running `loomux-job` uses (`tools/forge/internal/forgetask/finishing.go` `removeWorktree`).
- `contracts/common/tools.md` and `contracts/common/processes.md`; "Never background with `&`", "Persistent
  services use `loomux-service`", "Never kill shared sessions or processes by name" and "close a terminal you do
  not own, the user's included" are invariants in `tests/repo/root_contracts_test.go`.
- At the root no code refuses `&` (the lane authority guard that did is retired, #167): the contract is the control.
  In a delegated lane the lane guard (#478, [principle 2](#2-lean-tools-shell-first-nothing-extra-plain-clis))
  refuses a backgrounding `&`, and a destructive git form (`git reset --hard`, `git checkout --`, `git clean -f`,
  `git stash drop`, `git branch -D`, a force push) the lane's brief does not grant, for Claude Code, Codex,
  Antigravity and Pi alike; it fails closed (`tools/loomux/internal/bgguard/laneguard_test.go`).
- Claude Code inside Rex or Herdr: the `bg-guard` PreToolUse hook (`tools/loomux/internal/bgguard`, wired by
  `tools/installer/internal/claudecfg` through `hconfig.LoomuxHooks`) denies a `run_in_background` launch that is no
  lane or job wait (and a non-interactive harness run, principle 3); it fails open (`tools/loomux/internal/bgguard/bgguard_test.go`,
  `tools/installer/internal/hconfig/bg_guard_hooks_test.go`). Codex, Antigravity and Pi have no such hook
  ([background launches](loomux.md#background-launches)); "servers and watchers with `loomux-service start`" and
  "harness background mode only waits" are invariants in `tests/repo/root_contracts_test.go`.
  That hook matches only `^Bash$`, so `permissions.deny` in `dotfiles/claude/.claude/settings.json` denies the
  `Monitor` tool too (#548; `tests/repo/claude_deny_test.go`, `tools/installer/internal/app/claude_test.go`).
- `contracts/common/memory.md` ("Memory is prior context, never authority" is an invariant).
- Claude Code: `autoMemoryEnabled: false` (`dotfiles/claude/.claude/settings.json`, checked in
  `tools/installer/internal/app/claude_test.go`). Codex: `memories = false` and `[memories]` generation and use off
  (`dotfiles/codex/.codex/config.toml`, checked in `tools/installer/internal/codexcfg/render_test.go`).
- `tools/installer/internal/engramcfg` installs the Claude Code (`SessionStart`,
  `PostCompact`) and Codex (`SessionStart`) hooks running the Go `loomem hook <harness>` (formerly `agent-memory-hook`); `tools/installer/internal/antigravitycfg` registers Antigravity's `SessionStart` hook
  with the same command, and Pi loads Engram through its `engram-memory` package extension.

## 8. Tested changes and cross-vendor review

**What.** Every behavioral change, in any repository, ships a test that fails without the change, and the pull
request names it in one line (`Test: <test>`, or `Test: none (<reason>)` for docs-only, config or a pure
deletion). Removing a retired feature needs a check that no kept behavior lost its test; it does not need a
test asserting the feature is absent. When a change replaces or merges tests of a kept behavior, the implementer
applies one mutation per behavior and records the mutation, the command and the failing assertion in the pull
request; the reviewer or the coordinator audits that record. Implementers may write their own tests. No
implementer weakens, skips or deletes a test to make a change pass; a dispute goes to the coordinator.
Behavioral or risky changes get one read-only reviewer of another vendor
([cross-vendor review](orchestration.md#tests-and-review)); pure feature deletions and
mechanical moves are reviewed by the coordinator. A metered or paid route is never used for a review without the
user's decision ([principle 4](#4-your-subscriptions-no-surprise-bills-no-silent-fallback)).

*Derogation for the Go port (owner, 2026-12-18; epic #303; ended 2026-12-19, when the epic closed: it covered only the
port's one-to-one rewrite of each unit's Python tests, and every later change follows the general rule above; AGENTS.md
no longer states it, #598).* Each unit's Python tests were
rewritten one-to-one as Go tests, with an old -> new test mapping in its pull request. Those replaced tests need a
recorded mutation only on a sample instead of one per behavior: at least one per ported test file, plus one per
security, billing, fail-closed or irreversible-action guard (the Discord `--yes`, the forge merge, lease, worktree and
expected-jobs guards, the GPU billing, deadline and stop guards, the lane billing caps and metered denial, the
installer's backups and refusals). Everything else above stands: a test for each behavioral change, the cross-vendor
review, and no test weakened, skipped or deleted to make a change pass.

*Derogation for the lane test layering (owner, 2026-12-23; issue #458; ended 2026-12-24, owner, when the plan closed with #469: it covered only the plan's PRs #464-#486, and every later change to these tests follows the general rule above; AGENTS.md no longer states it, #598).* It
covered only the lane tests (`tools/loomux/internal/lane`) that this plan moves, to virtual time or from a process
fixture to the in-process engine, with an old -> new test mapping in each pull request. Those moved tests need a
recorded mutation only on a sample instead of one per behavior: at least one per converted test file, plus one per
security, billing, fail-closed or irreversible-action guard. A lane test put on virtual time counts as converted. Each
converted test file needs one recorded mutation that its converted tests kill on virtual time, plus one per timing
pattern its tests prove (hold or guard window, send ordering, timeout expiry, latency bound, backstop). One mutation may
serve several files when each has a converted test that kills it. For every recorded mutation, no converted test that
fails in real time may pass on virtual time. Everything else above stands.

*Same-vendor review fallback (owner, 2026-12-22; #415).* A narrow exception to "of another vendor": a review-class
chain entry the owner marks `same_vendor_fallback = true` in the machine's routing table (meant for a higher-tier
model of the authors' own vendor, e.g. a Fable model reviewing work an Opus model wrote; the code ranks no tiers) may
review that vendor's work only as a fallback of the automatic walk (`lane start --role`, `lane reroute`): when every
cross-vendor subscription entry of the chain is unavailable (a quota marker, a failed login, a startup quota error, or
of the authors' vendor itself), and before any metered entry, wherever it sits in the chain. It never replaces an
available cross-vendor review, a pinned path never takes it, the start says so (`same-vendor fallback: no
cross-vendor subscription route available` on its `FALLBACK:` line and in its record), and it never counts toward the
coverage check. The reason for the rule stands (errors correlated within a model family, and a model's preference for
its own family's output); the exception trades it, only when no cross-vendor subscription route is left, for neither
blocking the review nor paying per use for it.

*Explicit panel seat (owner, 2026-12-30; #645).* When the owner asks for a complete panel, one reviewer per vendor, the
authors' vendor has a seat too: `lane start --role review --panel-vendor <vendor>` takes that vendor's subscription
routes of the role's own chain and no other. It adds an opinion and satisfies nothing by itself. A completed seat of a
vendor outside all the author vendors is an independent review: a substantive `RESULT: done` that names the verified
commit, read on a clean checkout, from the assigned, current generation of the lane, and verified by the coordinator. A
same-vendor seat, an absent, wrong-commit or stale result, and a same-vendor fallback's result never count as that
independent review (the exception above lets the fallback stand in for it; it does not make it one). The coordinator reports every vendor the owner asked for, an unavailable or blocked seat as such.
This stays a disclosure: no code claims a panel is complete, and the coverage check and the same-vendor fallback are
unchanged.

**Why.** A test that fails without the change proves the change does something and keeps it from silently
regressing. A reviewer of another vendor reads the change and its test without the implementer's blind spots,
so a test that encodes a wrong reading of the issue is caught there. A mutation shows that a replaced or merged
test can still fail where the change itself does not show it.

**Rejected.**
- Independent test authoring (issue #28), retired by owner decision. A test-author lane of another vendor wrote
  kill-checked tests first, in the implementer's worktree, one writer at a time, and the pull request carried a
  `## Test authoring` record that forge-task checked. Its cost (two lanes in turn per change, black-box briefs, a
  vendor-aware routing role, the record and its check) and the tooling it needed outweighed its gain over a
  failing-first test plus a cross-vendor review.
- A test asserting that a removed feature is absent: it guards nothing a kept behavior relies on.
- A mutation record for every change: a new test that fails without its change already shows it can fail; the
  record is needed only where tests of a kept behavior are replaced or merged.
- A review of every change by another vendor: a pure deletion or a mechanical move has no new behavior to
  read, and the coordinator checks it against the plan.
- A same-vendor review whenever its model is of a higher tier, or the code ranking tiers (#415): it would replace
  an available cross-vendor review and let a table's tier guess decide; the owner marks the entries, and they are only
  a fallback before metered routes.
- A mutation per behavior for the Go port's one-to-one test rewrite (the derogation above): about 83k lines of
  Python tests move; a sampled mutation per ported file and one per guard, with the mapping, check that the rewrite can
  still fail.

**Enforced.**
- `contracts/common/work.md` ("a test that fails without them", "cross-vendor read-only review" and "Never
  weaken, skip or delete tests to pass" are invariants in `tests/repo/root_contracts_test.go`).
- The implementation, review, forge-pr-workflow and orchestration skills: the `Test:` line, the mutation
  record and the reviewer's audit. The reviewer and the coordinator check them; no code does.
- The reviewer's vendor, in code (#415): a start of a review-class role (`review`, or a machine's own such as
  `audit`; roles are routing-table data with a class, [Roles and classes](orchestration.md#roles-and-classes)) needs
  the work's authors (`--for <lane>` or `--author <vendor>`), skips every route of their vendor on the walk and
  refuses one on a pinned path (`skipAuthors` in `tools/loomux/internal/lane/routing_plan.go`, the vendor told by
  `ModelVendor` in `tools/loomux/internal/lane/authors.go`), keeps them across `lane reroute`, and refuses a routing
  table where a review-class chain has an entry of no known vendor or no subscription route of another vendor than one
  its write-class or coordinator routes can produce (`tools/loomux/internal/lane/authors_test.go`, on Herdr and Rex;
  `role_classes_test.go` for a custom review role). The same-vendor fallback (owner, 2026-12-22): an entry marked
  `same_vendor_fallback = true` (review-class subscription entries only, else the table is refused) of the authors'
  vendor is deferred, not skipped, after every other subscription entry and before the metered ones; pinned paths and
  the coverage check ignore the flag, and a forwarded start accepts such a route only when the coordinator's walk took
  it as the fallback (`tools/loomux/internal/lane/samevendor_test.go`, on Herdr and Rex). A panel seat takes only its
  vendor's subscription entries, says when it is a same-vendor one (start, status, brief and result) and stays a
  seat of its vendor when forwarded, placed or rerouted (`tools/loomux/internal/lane/panel_test.go` and
  `panel_remote_test.go`, on Herdr and Rex).
- forge-task checks no test record: a `[tests]` table left in a repository's `.agents/forge.toml` is ignored
  with a warning (`tools/forge/internal/forgetask/issues_test.go`), and `lane start` refuses a routing table that still routes a
  retired role (`tools/loomux/internal/lane/start_test.go`).

## Changing a principle

These principles can change; they change on purpose. A change that weakens one (a new MCP server, a
default backend, an automatic fallback, a committed machine-local value) says so explicitly in its issue and
pull request, and the owner decides. Update this page, the contract source and the enforcing test (where one
exists) in the same change. When an issue named here as a goal (#141) closes, or a goal's advisory
part becomes enforced, update the matching **Goal** or **Status** text in the same change.

Earlier documents, commits and code comments use the former thirteen numbers (`principle 7`, `§7`); read them
with this table:

| Former | Former title | Now |
| --- | --- | --- |
| 1 | One contract, every harness | 1 |
| 2 | Shell first, with bounded output | 2 |
| 3 | Nothing extra without an identified gap | 2 |
| 4 | Plain CLIs over MCP servers and plugins | 2 |
| 5 | Root-only orchestration; the coordinator owns authority and acceptance | 3 |
| 6 | Fail closed where a mistake is expensive | 6 |
| 7 | Your subscriptions, no surprise bills, no silent fallback | 4 |
| 8 | Rex and Herdr are peers | 3 |
| 9 | Machine-local and secret data stays on the machine | 5 |
| 10 | One writer per worktree | 7 |
| 11 | Owned, visible processes | 7 |
| 12 | One shared memory | 7 |
| 13 | Tested changes and cross-vendor review | 8 |

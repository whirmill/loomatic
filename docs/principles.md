# Principles

Why Loomatic is built the way it is. This page is for two readers: **people who clone the repository** and
want to know what they are installing and why, and **agents working on it**, who should keep these
principles intact (the rules for them are in this repository's [AGENTS.md](../AGENTS.md#principles)).

Each principle says what it is, why, what was considered and rejected, and where it is enforced: the contract
text in `contracts/`, a check script or a test. Where a principle is only written down and not yet enforced
by code, or where the code still disagrees with it, the text says so and marks it as a **goal**, with the
issue that tracks it when there is one.

## A few words first

- **Harness:** an AI coding command-line program. Loomatic configures four of them: Claude Code, Codex, Pi and
  Antigravity CLI (`agy`).
- **Root contract:** the instruction file a harness always loads at start. Loomatic renders four of them from
  the sources in [`contracts/`](../contracts/) and installs them as `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`,
  `~/.pi/agent/AGENTS.md` and `~/.gemini/GEMINI.md` (the committed copies sit under `claude/`, `codex/`, `pi/`
  and `antigravity/`). The `AGENTS.md` at the top of this repository is not one of them: it is this
  repository's own hand-written guidelines.
- **Multiplexer:** the terminal program that holds many sessions in panes and tabs. Loomatic works with two,
  [Rex](rex.md) and [Herdr](herdr.md).
- **Coordinator and lane:** a coordinator is a harness session you talk to; when it hands a task to another
  session, that session is a *lane*. A lane is a full, separate harness session in its own pane, with a written
  brief and a result file ([orchestration](orchestration.md)).
- **Bootstrap:** `scripts/bootstrap.py`, which copies the versioned files into your home directory
  ([bootstrap](bootstrap.md)).

## 1. One contract, every harness

**What.** The rules an agent follows are written once, in [`contracts/`](../contracts/): shared fragments in
`contracts/common/` and one short template per harness for what only that harness has (its question tool, its
way to switch off subagents, its billing traps). `python3 scripts/render_contracts.py --write` renders them into
the four files the harnesses load. A rule such as "never background a command with `&`" therefore reads the
same in Claude Code, Codex, Pi and Antigravity.

**Why.** Whichever harness you start, it behaves under the same limits, and a rule changes in one place. The
contracts are also always loaded, so they are kept small: every rendered contract must stay under 6,400 bytes.
The same care for always-on context shows elsewhere: the claude.ai connectors and Codex's plugins and apps are
off ([principle 4](#4-plain-clis-over-mcp-servers-and-plugins)), and Claude Code denies a few built-in tools no one
uses here ([lean tools](claude-code.md#lean-tools)).

**Rejected.** Editing a rendered file by hand: the next render would overwrite it, and the tests refuse a
committed copy that differs from the render. Imports (`@file` lines) that pull in more text at start: refused
by the tests, because they add always-on context.

**Enforced.**
- `scripts/test_root_contracts.py`: the committed copies are exactly the render; every template includes every
  shared fragment; each render stays under the byte budget, has no `@` import and contains a list of
  invariant sentences (`INVARIANTS`, plus per-harness ones in `HARNESS`), so dropping a rule from a fragment
  fails the suite.
- `AGENTS.md` (this repository): edit `contracts/`, then run `python3 scripts/render_contracts.py --write`;
  never edit the rendered copies.

## 2. Shell first, with bounded output

**What.** Agents use plain shell tools before anything else, and ask them for small answers: list matching
files (`rg -l`), count (`rg -c`), stop after a few matches (`-m N`), cut with `| head`, use quiet or
porcelain flags. The contract names the tools: `rg` and `fd` to search, `fd | fzf --filter Q` when the exact
name is unknown (never interactive `fzf`, which would wait for a keypress no one sends), `jq` and `yq` for
JSON, YAML and TOML, `ast-grep` for structural search and rewrites, `uv` honoring the lockfile, and
ShellCheck, `shfmt -d` and actionlint on changed shell scripts and workflows. Any static analyzer runs only
with local rules, never a remote rule registry or `--config auto`: the rule is tool-neutral, so it holds
wherever an analyzer comes from. Example: to find where a setting is read, `rg -l 'routing.toml' mux/` prints
a few file names instead of hundreds of matching lines.

A tool that is not part of the toolbelt below carries its instructions with it: an opt-in component binds a
whole shared skill (`[optional.<skill>]` in `skills/selection.toml`), installed in every harness only where
the component is (Semgrep: the `semgrep` component and skill; Playwright CLI: `browser-debug`; Posting:
`api-probes`). No contract or always-installed skill mentions an optional tool or says "if installed".

Every harness component installs the same toolbelt, in three groups defined in `config/bootstrap.toml`:
`agent-search` (ripgrep, fd, jq, fzf, gh), `agent-shell` (uv, yq, shellcheck, shfmt, actionlint, ast-grep,
glab) and `agent-checks` (timeout, yamllint: the implementation skill's focused checks). The default
dependencies stay minimal (git, zsh, herdr; rex on Linux): tools for people alone are opt-in (the `nvim`
component, the `toolkit` and `full` aliases).

**Why.** These tools work the same in every harness and need no server, index or account, and the agent's
commands and their output stay visible in the transcript. Bounded output keeps the agent's context for the
work instead of for scrolling.

**Rejected** (evaluated on 2026-11-12, not adopted):
- **fff**, a fast file finder: it ships as an MCP server and a Pi extension, with no plain CLI; the only
  benchmarks were the author's, with mixed results; and it needs a resident index and a global MCP server. To
  be reconsidered only for repositories of Chromium's size.
- **RTK**: a hook that silently rewrites the agent's shell commands and compresses their output, so the
  agent no longer sees what actually ran.
- **sd, universal-ctags, tokei or scc, difftastic, delta and bat (for agents), repomix, jc, gron and
  dasel** were evaluated in the same review (an internal note, not public) and not adopted, with no separate
  reason recorded for each; the general rule of [principle 3](#3-nothing-extra-without-an-identified-gap)
  applies. bat is still available for people (opt-in, in the `toolkit` alias); the agents do not rely
  on it. delta was an optional component for people until it was retired (docs/bootstrap.md).

**Enforced.**
- `contracts/common/tools.md` (the text). `INVARIANTS` in `scripts/test_root_contracts.py` pins the
  bounded-output sentence, `fzf --filter` (never interactive), `ast-grep`, `shfmt -d` and the local-rules-only
  analyzer rule; the other tool names are contract text only.
- `scripts/skill_selection.py`: an `[optional.<skill>]` skill installs only where its component is installed
  (`scripts/test_skill_selection.py`); `scripts/test_skill_sizes.py` keeps every harness under its description
  budget with every optional skill installed.
- `scripts/bootstrap_app/selection.py` (`component_dependencies`): the claude, codex, pi and antigravity
  components pull the toolbelt groups; `scripts/test_claude_bootstrap.py`,
  `scripts/test_codex_cli_dependency.py`, `scripts/test_antigravity_bootstrap.py` and
  `scripts/test_pi_bootstrap.py` check it.
- `scripts/check_agent_shell_tools.py`: an offline smoke of every `agent-search` and `agent-shell` tool on
  fixtures, with version floors from the manifest.
- `scripts/test_minimal_defaults_bootstrap.py`: the minimal defaults, `agent-checks`, the opt-in `nvim` and
  `ssh` components (kept where a home has them) and the `toolkit` and `full` aliases.
- `codex/.codex/rules/default.rules` (seeded when missing): Codex may run the read-mostly filters `rg`, `jq`
  and `fzf --filter`, and a few read commands of `git`, `gh` and `docker logs`, without asking; `fd` (`-x` runs
  commands), `yq` (`-i` edits files) and `ast-grep` (`-U` rewrites) keep the normal approval.
  `scripts/test_codex_rules_seed.py` checks only that every rule starts with `rg`, `jq`, `fzf`, `git`, `gh` or
  `docker` (no vendor or service CLI), not that each allowed subcommand only reads. That matters only under an
  approval policy that asks: the shipped baseline sets `approval_policy = "never"`, so nothing prompts unless
  you tighten it locally.

## 3. Nothing extra without an identified gap

**What.** No extra or updated tool, skill, MCP server, plugin or hook is added without a gap that the existing
tools cannot fill, and an explicit decision by the user. Service tooling (a database client, a cloud CLI)
stays in the project that needs it.

**Why.** Every addition costs: context the model reads at every start, one more thing to install and update
on every machine, and one more component that can act on its own. The contracts treat a new tool as a
decision, not a convenience.

**Rejected.** The tools listed under [principle 2](#2-shell-first-with-bounded-output), and the MCP servers
retired under [principle 4](#4-plain-clis-over-mcp-servers-and-plugins).

**Enforced.** `contracts/common/tools.md` ("explicit authorization" is an invariant in
`scripts/test_root_contracts.py`). The rule itself is a contract rule: no script detects a newly added tool.
The concrete baselines below (principle 4) are checked.

## 4. Plain CLIs over MCP servers and plugins

**What.** For a service, agents use its own command-line client with JSON or non-interactive output (`gh`,
`glab`, `kubectl`, `docker exec`) rather than an MCP server or a plugin. Example: `gh pr view 12 --json
state` instead of a GitHub MCP server.

**Why.** A CLI call is visible in the transcript, runs the same in every harness, and for `git`, `gh`,
`glab`, `kubectl` and `helm` is checked by the lane authority guard
([principle 6](#6-fail-closed-where-a-mistake-is-expensive)). An MCP server adds tool descriptions to every
session's context and a process that has to start with it: the Claude Code runbook measured the claude.ai
connectors at about 2.4k tokens of a session's start ([lean context](claude-code.md#lean-context)), and slow
MCP starts have their own [troubleshooting page](codex-mcp-startup-latency.md).

**Rejected.** The Codex MCP servers once configured per agent (ClickUp, Context7, Figma, Medusa, Notion,
1Password, Railway, Sentry, shadcn) retired with the agent catalog ([Codex MCP](codex.md#mcp)); the Chrome
DevTools MCP server had been retired earlier, and the census that listed them was removed with
`check_codex_mcp.py`.

**Enforced.**
- `scripts/check_codex_plugins.py` fails if `codex/.codex/config.toml` has any `[mcp_servers]` entry or a
  plugin `mcp_servers` override, so the portable baseline launches no global MCP server; a deliberate
  machine-wide one belongs in `~/.codex/config.local.toml`.
- `codex/.codex/config.toml` keeps `features.plugins` and `features.apps` off; the same check fails otherwise.
  The plugin choices below them apply only on a machine whose local config turns plugins back on.
- Claude Code: the shell exports `ENABLE_CLAUDEAI_MCP_SERVERS=false` unless you set it yourself, and lanes
  always start without the claude.ai connectors ([lean context](claude-code.md#lean-context)); a project that
  needs an MCP server configures it in that project.
- The contract has no sentence that ranks CLIs over MCP servers: the preference follows from "Plain CLIs with
  JSON/noninteractive flags", "No extra or updated tools, skills, MCPs, plugins or hooks without an identified
  gap" and "connectors grant no external write" (`contracts/common/tools.md`). Pi and Antigravity have no
  automated check of an MCP baseline.

## 5. Root-only orchestration; the coordinator owns authority and acceptance

**What.** An agent does coherent work itself. When work is delegated, it goes to a *separate root session* of
any harness, started by `lane start` in its own pane of Rex or Herdr and in its own Worktrunk worktree, with a
written brief, a result file and a final `RESULT: done` or `RESULT: BLOCKED <reason>` line. Native subagents,
agent teams, custom schedulers and API bridges are off. The coordinator keeps the user's authority: it decides
what a lane may do, answers its questions or asks the user, verifies the result and integrates it. A lane
never starts lanes of its own, with one exception: a *coordinator lane* (a sub-coordinator), started as such by a
root coordinator (`lane start --role coordinator`), may start, brief, drive, wait on and close lanes of its own.
That is one level: delegation nests at most one coordinator level, so a coordinator lane never starts another
coordinator lane and its lanes never start any. Authority only narrows at each level: a coordinator lane's lanes
get no capability it does not hold itself, and it drives only the lanes it started. What the owner lets a coordinator
lane hold or decide is a *delegated grant* (`lane grant add`): a record that only the depth-0 root owning that lane
writes, right after the owner's explicit answer to its question tool (quoted verbatim), naming the capabilities and
answer classes, the repository (one path or `*`) and a mandatory expiry (14 days by default, at most 90); it is
revocable, ends when the lane closes, and is checked where each command runs. A fixed set is never grantable:
`push-force`, `kube-production`, and the owner's credentials, logins, billing, paid usage, unmerged deletions,
production data, funds, settings or access and principle changes; a repository narrows it further
(`[authority] never_delegate`, `owner_only_classes`, read from its owning default branch). Example: a coordinator in
Claude Code can give a review to a Codex lane; the review runs in a pane you can watch, on Codex's own login, and
its findings come back as a file the coordinator checks. One deliberate exception to doing coherent work
yourself: the tests of a behavioral code change come from a separate test-author lane, even for a coordinator's
own direct fix ([principle 13](#13-independent-test-authoring)).

**Why.** A root session is the harness as you use it yourself: it owns its login, tools, instructions,
memory and permissions, it does not inherit the coordinator's conversation, it runs in a pane you can look at,
and it writes in a worktree no other writer touches ([three owners](orchestration.md#three-distinct-owners),
[principle 10](#10-one-writer-per-worktree)). Any harness can take any lane, so a Claude Code coordinator can
ask Codex for a review. Authority stays in one place: a lane's brief can only narrow what the user allowed,
never widen it. One coordinator lane per project lets one person steer several projects without one coordinator
being flooded by the events of every lane, and without giving a delegate more than the owner wrote down; a
coordinator lane is still a lane, so the lane authority guard checks its own merges and pushes like any other.

**Rejected.** Native subagents and agent teams in every harness, custom schedulers and API bridges between
harnesses (named in the contract). The written record keeps the rule and the reasons above, not a separate
comparison with each native feature. Promoting a running lane to coordinator in place is refused too: a new
root takes over instead ([promoting a lane](orchestration.md#promoting-a-lane-to-coordinator)). For
sub-coordinators: peer roots the owner opens and that relay the owner's decisions by message (unverifiable, and
they run unguarded, outside every lane record), and more than two levels (each level adds latency and dilutes who
answered what; one level covers a project per sub-coordinator). For delegated grants: authority carried by a relayed
message or a memory (nobody can verify who answered), an unbounded or self-renewing grant, a grant a lane writes for
itself or for another lane, and a lane's environment variables as proof of who calls (`lane grant` reads the
caller's process tree, as the exec-time guard does).

**Enforced.**
- `contracts/common/orchestration.md`; its sentences "No native subagents", "custom schedulers", "never
  broadens authority" and "nests at most one coordinator level" are invariants in
  `scripts/test_root_contracts.py`, which also keeps the retired "delegation never broadens authority or nests"
  out.
- Claude Code: `claude/.claude/settings.json` denies the `Agent` tool and turns off workflows
  (`enableWorkflows: false`) and the built-in Explore and Plan agents (`CLAUDE_CODE_DISABLE_EXPLORE_PLAN_AGENTS`);
  `scripts/test_claude_bootstrap.py` checks all three.
- Codex: `multi_agent` and `multi_agent_v2` are off in `codex/.codex/config.toml`, checked by
  `scripts/test_codex_config_render.py`; `scripts/check_codex_agents.py` checks that the contract says so.
- Pi: no subagent package (`scripts/test_pi_bootstrap.py`).
- Antigravity: a managed PreToolUse hook denies the subagent tools (`invoke_subagent`, `define_subagent`,
  `manage_subagents`, `send_message`), the native swarm's (`swarm`, `post_message`, `read_board`, `swarm_wait`) and
  native workflows' (`run_workflow`), with a grouped, anchored matcher (`scripts/antigravity_config.py`, checked in
  `scripts/test_antigravity_bootstrap.py`); `/swarm` itself, a slash command, is refused by the contract text, and
  the hook on the swarm and workflow tools is not verified with a model run. agy fails a user hook open (see
  principle 6, "Still open"), so this hook is friction too.
- `refuse_in_lane()` in `mux/lib/mux_lane/api.py`: `lane start`, `send`, `wait`, `close` and the other
  coordinator commands refuse to run inside a lane, except a coordinator lane whose own record (found by its name
  and its pane, its generation matching) holds `role = "coordinator"`, `orchestrate = true` and `depth = 1`
  (`coordinator_grant()`); anything missing, unreadable or different refuses (fail closed). `suspend`, `resume`,
  a real `prune` and `quota clear` stay a root's. `mux/lib/mux_lane/scope.py` limits a coordinator lane to the
  lanes it started (`parent` and `coordinator` in their records, `--take-over` included), refuses its `start
  --role coordinator` (`MAX_DEPTH = 2` in `mux/lib/mux_lane/config.py`) and any `--allow` or `lane allow`
  beyond its own capabilities; `scripts/test_lane_sub_coordinator.py` checks each, on Rex and Herdr, local and
  `--machine`.
- Delegated grants: `mux/lib/mux_lane/grants.py` (`lane grant`: the root's pane and process tree, the
  never-grantable set and `[authority]`, the expiry bound, revocation and the subset chain on delegation) and
  `mux/lib/lane_auth/grants.py` with `mux/lib/lane_auth/scope.py` (the guards hold a record's granted capabilities
  only while its grant and expiry stand, and only in a repository the grant and that repository allow), mirrored
  by forge-task's `forge/lanes.py`; `scripts/test_lane_delegated_grants.py` checks them on Rex and Herdr, local
  and `--machine`, and `scripts/test_lane_suspend.py` across suspend and resume.
- Limits: records are files of the same user, so a session that edits its own record by hand defeats the grant,
  as it does `allow` (principle 6, "Limits"); a remote coordinator lane's grant is its mirror there, trusted like
  `allow`. They stop a confused delegate, not a hostile one.

## 6. Fail closed where a mistake is expensive

**What.** Where an action is hard to undo, the tooling refuses what it cannot verify instead of guessing.
Examples:
- **Lane authority guard.** Inside a lane, merging a pull request or pushing to the default branch,
  `forge-task ready|finish`, pushing to a mirror, force-pushing or deleting a remote branch, and `kubectl` or
  `helm` on a context or cluster whose name contains `prod` need a capability the coordinator granted
  (`lane start --allow ...`). It checks the shell text before it runs and again at execution time (shims for
  `git`, `gh`, `glab`, `kubectl`, `helm`, `direnv` and a pre-push hook); inside a lane, shell text the guard
  cannot parse is refused. `delete-merged` covers only `git push --delete` of a branch the pre-push hook finds
  merged on the owning remote's real tip; a ref deletion or rewrite through a forge API, which it cannot judge
  so, needs `push-force` under every capability set.
- **Delegated grants.** A record naming a grant holds nothing once that grant is revoked, expired, missing or
  unreadable, or its own expiry is past (never the environment's list instead), and its granted capabilities
  hold only in a repository the guard resolves, the grant's own, whose `[authority] never_delegate` (read only
  from the owning remote's default branch as fetched: none fetched, nothing holds) does not name them.
- **Routing.** `lane start --role` refuses an unknown role, a missing route, an unknown key and `xhigh` or
  `max` effort before it creates anything.
- **Overlay.** Any refused file stops the install with nothing changed ([principle 9](#9-machine-local-and-secret-data-stays-on-the-machine)).
- **Profile.** A profile with a key it does not define, or a profile that is a link rather than a regular
  file, stops the install before any write.
- **Lane guard hooks.** They run on the Python the bootstrap recorded (`~/.local/lib/loomatic/python3`), never on the first
  `python3` on PATH. Inside a lane, a command the prefilter sends to the guard is refused, with one line naming
  the cause and the fix, when the payload cannot be read, that Python is missing, the guard
  (`lane_authority.py`) is missing, or the guard cannot start, crashes, exits non-zero, exits without confirming
  it decided (the shell hooks run it `--framed` and pass on only an answer ending with its token; a deny only once
  the recorded Python parsed it and printed it again), answers anything but exactly its decision (Pi: exactly
  `{block, reason}`), cannot read the payload or find a command in it, or does not finish within its own 12 s
  deadline (below the hooks' 15 s timeout); a prefilter `grep` or `sed` that fails sends the command to the guard
  instead of skipping it, and a Pi `bash` call without a string command is refused. A root session's hook lets
  the command through in each case, so a coordinator is never locked out
  ([lane authority](orchestration-authority.md)).
- **Lane start.** A lane whose exec-time guard cannot be set up never starts its harness: on Herdr, `lane-env`
  failing, printing nothing or any line but its own exports (checked before the `eval`), or the lane's shims
  missing after it, or a remote whose preflight reported no guard or one without `lane_env_checked` (an older
  `lane-env` that skips the per-shim check; refused before anything starts, never a `python3` on its PATH); on Rex,
  the lane runner failing to load or set it up, or started without the lane's marker, or a Rex host whose preflight
  lacks `guard_checked` (an older runner; refused before anything starts).

**Why.** A wrong refusal costs a question; a wrong merge or a push to production costs much more.

**Limits, stated by the code itself.** The guard is friction against mistakes, not a security boundary: a
process can escape it, and the real guarantee is a credential the lane does not have
([lane authority](orchestration-authority.md)). Outside a lane only backgrounding with `&` is refused
([principle 11](#11-owned-visible-processes)), and not even that when the hook's Python is missing; text the
guard cannot read is allowed. Database clients are deliberately not guarded. The harnesses themselves run
with broad permissions (Claude Code's baseline uses `bypassPermissions`, Codex's `approval_policy = "never"`
with `sandbox_mode = "danger-full-access"`, and `lane start` launches every harness with its full-access
flags), so the contracts and the guard, not permission prompts, are what keep a session in scope.

**Still open.** A hook its harness kills at its own 15 s timeout before the guard's deadline answers (an
interpreter that hangs before the guard runs) is a non-blocking error for Claude Code, so the command runs; Codex
blocks it (`onFailure: "block"`). Antigravity fails open: since agy 1.5.25 its bundled hooks docs and changelog
say a user or workspace `PreToolUse` hook that exits non-zero, is missing, times out, prints invalid JSON or no
valid `decision` lets the call run; only organization-required hooks fail closed, and those come from an
organization's policy (agy's admin controls), not a file Loomatic can install without admin rights.
So Loomatic's agy hooks always exit 0 with an explicit decision, but a hook agy kills at its timeout, or one that
breaks before it prints, lets the command (or the native subagent tool) run. A framed guard answer is trusted to
be its decision once it ends with the token and, for a deny, parses as exactly that decision: a guard whose own
serializer is broken yet still prints the token is not caught. On Herdr, a failed guard setup exits the lane
pane's shell, which the start reports as the pane gone (`pane_not_found`, with the cause named); this path is
tested with a stub, not against a live Herdr.

**Enforced.** `mux/lib/lane_authority.py` and the `lane_auth` package; tests
`scripts/test_lane_authority.py` (for example `test_unresolved_directories_fail_closed`) and
`scripts/test_lane_exec_guard.py` (`test_text_guard_gaps_are_refused_at_exec_time`);
`scripts/test_lane_start.py` (`test_role_refusals_create_nothing`); `scripts/test_bootstrap_overlay.py`;
`scripts/harness_config.py` (`HOOK_PYTHON`, `lane_guard_command`) with `scripts/test_python_hygiene.py` and
`scripts/test_lane_guard_fail_closed.py` (each harness's hook, the guard's adapters, `lane-env`, the Rex runner
and the Herdr start line), and `scripts/test_pi_lane_authority.mjs` for Pi; `scripts/render_contracts.py`
with `scripts/test_root_contracts.py` (`test_a_bad_profile_stops_the_install_before_any_write`).

## 7. Your subscriptions, no surprise bills, no silent fallback

**What.** Each harness runs on the account you signed in to, with the model and effort you chose. Nothing turns
on API billing, extra usage, fast mode, Pay As You Go, AI credits or the most expensive effort levels (`xhigh`,
`max`) without an explicit decision by you. When a model, provider or quota fails, nothing switches to another
model, provider, harness or effort on its own: a lane reports `RESULT: BLOCKED` and the coordinator asks you.
The one exception is a fallback you declared yourself (below).
Claude Code, Codex and Antigravity run on the subscription you signed in to in that vendor's CLI. Pi uses only
the subscription sign-ins Pi itself offers (today Google AI Ultra and ChatGPT's Codex service, see
[Pi](pi-harness.md)) and otherwise pay-per-use providers you configure. A sign-in is never copied from one
harness into another: your Claude subscription stays in Claude Code, and Pi's sign-ins are independent of it.

**Why.** Your accounts and money are yours. A silent fallback would also change the quality of the work
without anyone noticing: a review done by a weaker model is not the review you asked for.

**The one exception: a declared fallback.** A role in your machine-local routing table
(`~/.config/mux/routing.toml`) may declare one fallback route, and your table entry is the decision that lets
`lane start --role` take it for a *new* lane
([declared fallback](orchestration-routing.md#declared-fallback-and-quota-markers)).
A Pi fallback must name a subscription provider (`google-ai-ultra` or `openai-codex`); any other Pi provider is
pay-per-use and refused. `start` takes the fallback only when the primary's login check gives a positive
"not logged in" answer (never a missing CLI, a timeout, a crash or a network error), when an unexpired quota
marker names the primary, or when you pass `--fallback`. Quota markers come only from a harness's structured
quota error (Pi's own error, which Rex receives as the program status) or from `lane quota mark` by hand,
never from pane text. Every switch prints a `FALLBACK:` line and is recorded with its reason. A running lane is
never moved: a lane that hit its quota stops, and restarting it on the fallback is the coordinator's step.

**Rejected.** A list of alternative routes per role, a fallback of a fallback, a fallback on a pay-per-use Pi
provider, and any automatic switch of a running lane. Enabling paid usage to get past a quota wall. The
`test-author` role's ordered candidates are no such list: `lane start` picks one by the implementer's vendor
before anything starts ([principle 13](#13-independent-test-authoring)), each candidate keeps at most one
declared fallback, and a candidate that fails is never replaced by the next one.

**Not "never paid".** Pi can run on pay-per-use API providers, and the optional `vast-llm` and `azure-llm` kits
rent GPUs. They are not default components and spend money only when you start them.

**Enforced.**
- The harness templates `contracts/claude.md`, `contracts/codex.md`, `contracts/pi.md` and
  `contracts/antigravity.md` (first paragraph of each), and `contracts/common/orchestration.md` ("falls back
  or adds a paid run automatically", with the one exception "except `lane start --role` to a subscription
  fallback the user declared, always reported", the routing table being where it is declared); their key
  phrases are invariants in `scripts/test_root_contracts.py`, except Pi's "xhigh/max", which is contract text
  only.
- Claude Code: `claude/.claude/settings.json` sets `fastMode: false`, `forceLoginMethod: "claudeai"`,
  `fallbackModel: []` and `maxEffortLevel: "high"`, and blanks `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
  `ANTHROPIC_BASE_URL` and the Bedrock, Vertex and Foundry switches; `scripts/test_claude_bootstrap.py` checks
  the four settings and the API key and auth token, not the base URL or the three switches.
- Antigravity: `antigravity/.gemini/antigravity-cli/settings.json` sets `useG1Credits: false`, checked in
  `scripts/test_antigravity_bootstrap.py`.
- Codex: `codex/.codex/config.toml` sets `forced_login_method = "chatgpt"`, so Codex accepts a ChatGPT-account
  login and refuses an API key unless a machine opts in through its `config.local.toml`; checked in
  `scripts/test_codex_config_render.py`.
- `mux/lib/mux_lane/routing.py`: a role has one route and at most one fallback, never a fallback of a fallback
  or the primary itself; a Pi fallback names a provider in `PI_SUBSCRIPTIONS`; `xhigh`/`max` in the table is
  refused; `scripts/test_lane_start.py` (`test_role_refusals_create_nothing`).
- `mux/lib/mux_lane/starting.py`: `logged_out()` decides the positive "not logged in" answer, `routed_check()`
  takes the fallback and prints `FALLBACK:`; `mux/lib/mux_lane/quota.py` writes markers only from `lane wait`
  and `lane watch` on a structured quota error. `scripts/test_lane_fallback.py` covers the table's
  refusals, the logged-out answers, the markers and that `--resume` never switches.
- [Routing](orchestration-routing.md#provider-or-model-failure-stop-and-ask): the stop-and-ask procedure for
  every failure the declared fallback does not cover.
- The bootstrap and the test gate never log in, buy usage or run paid prompts or model inference
  ([bootstrap](bootstrap.md)); this is a property of the code, not a separate check.

## 8. Rex and Herdr are peers

**Goal, partly in place.** This principle is an owner decision of 2026-12-11; the code does not fully match it
yet (see Status).

**What.** Orchestration works the same on both multiplexers: `lane`, `mux-job`, `mux-service`,
`mux-layout`, `lane-heavy`, the lane authority guard, notifications and `mux handoff`. A change to one of them
lands on both in the same change. Where a multiplexer simply has a feature the other lacks (for example Rex's
status display of any program, or Herdr's local interface on Linux), it is to be a declared capability: a
command that needs it exits 69 on the other backend and names the gap, instead of a poor imitation. Neither
backend is preferred.

**Why.** You choose the terminal you like, per machine, and lose nothing in orchestration. One shared core
(`mux_lane`, `mux_job.core`, `mux_service.core`, `mux_layout_plan` under `mux/lib/`) keeps the two from
drifting.

**Rejected.** Emulating a missing native feature badly on the other backend; a built-in default backend;
installing only one of the two: the default install brings both (Herdr as a default dependency everywhere; on
macOS the `rex` component installs Rex.app from its Homebrew cask, adopting an existing copy, with its
configuration and CLI shim; on Linux the Rex server
is a default dependency).

**Status.** The rule and the table of capability differences are in
[`docs/mux.md`](mux.md#parity-between-rex-and-herdr). Until the tracking issues close:
- there is no built-in default backend (issue #142): when nothing selects one (no session, no `MUX_BACKEND`,
  no machine choice from `mux backend set`, `bootstrap.py install --mux-backend` or the overlay), the commands
  that create something (`lane start`, `mux-job run`, `mux-service start`, `mux-layout`) exit 2 naming
  `mux backend set rex|herdr`, the commands on existing lanes, jobs and services follow their records'
  backend, and the machine report notes the missing choice;
- the capabilities are declared in that table and in code (`mux_shared.CAPABILITIES`, matching the table's Flag,
  Rex and Herdr columns); `mux_shared.require_capability` is the exit-69 refusal of a command that needs one, used
  so far by `mux-service closed` (pane-state-hook, absent on Rex); exit 69 from `not_implemented` in
  `mux/lib/mux_shared.py` still marks a recorded parity gap that is not implemented yet;
- known gaps between the backends are tracked as bugs in issue #141.

**Enforced today.** The shared core above (the service and layout lifecycles included: `mux_service.core`,
`mux_layout_plan`, with thin backend adapters), the lane backend Protocol (`LaneBackend` in
`mux/lib/mux_lane/backend.py`, checked by `scripts/check_lane_types.py`), and mirrored test suites that drive the
same commands end to end against a fake Rex and a fake Herdr (for example `scripts/test_mux_rex_job.py` and its
mirror `scripts/test_mux_herdr_job.py`). One parameterised conformance suite per tool over both fakes, on the
seams of `mux_shared.SEAMS`, is issue #1's last step.

## 9. Machine-local and secret data stays on the machine

**What.** The repository holds no secrets, logins or machine-local state. Secrets, keys, logins, sessions,
logs, caches and per-machine settings live in files on your machine that are never committed: shell secrets
in `~/.config/zsh/secrets.zsh`, your Git identity in `~/.gitconfig.local`, SSH hosts in
`~/.ssh/config.local`, local Codex overrides in `~/.codex/config.local.toml`, your reply language and model
phrases in `~/.config/loomatic/profile.toml`, your lane routes in `~/.config/mux/routing.toml`. On a normal install the bootstrap
seeds some of them from examples and never overwrites them. The committed root contracts are the neutral
default: English, no personal model or account. The harness settings are not neutral: they ship the author's
default models (listed in the [README](../README.md#default-models)), which you change in your copy.

If you want those files versioned, keep them in a **private overlay**: a repository of your own, outside
Loomatic, with a `loomatic-overlay.toml` listing them. `bootstrap.py install --overlay <path>` copies them in,
replacing the installed copies with backups, but only to an allow-list of machine-local targets, and it
refuses secrets outright: secrets and logins stay in local files only.

**Why.** Anyone can clone and install the repository without inheriting another person's identity, keys or
accounts, and the author can publish it without leaking them.

**Rejected.** Committing per-machine files; symlinking files from the repository into your home (the
bootstrap copies real files, so a later local edit is explicit instead of a hidden edit of the checkout);
putting secrets in an overlay, even a private one.

**Enforced.**
- `.gitignore` covers the local shell, Git and SSH files, `codex/.codex/config.local.toml` and the Codex,
  Claude Code, Antigravity, Pi and Colab runtime, auth and local overrides inside a checkout (for example
  `codex/.codex/auth.json` and `sessions/`); `scripts/test_gitignore_runtime.py` checks that the harness and
  local files (not the Colab entries) stay ignored and the portable baselines stay versioned.
- The shipped defaults name no personal host, account or agent: `ssh/.ssh/config` and its local example set
  no SSH agent and no personal host alias (the 1Password recipe is an opt-in in `config.local.example`), and
  your own commits are signed with `ssh-keygen` unless your global Git config opts into 1Password
  (`scripts/test_ssh_bootstrap.py`, `scripts/test_agent_signing.py`).
- `scripts/bootstrap_app/overlay.py`: `ALLOWED_TARGETS`, a list of secret paths refused by name
  (`secrets.zsh`, SSH keys, auth stores) and name patterns (`*secret*`, `*token*`, `*.pem`, ...), and a
  private-key check on file contents. `scripts/test_bootstrap_overlay.py` covers each refusal and checks that
  a refusal never prints the secret.
- `scripts/test_root_contracts.py` (`test_the_default_render_names_no_personal_value`): the committed
  contracts contain none of a profile's personal values. Nothing checks the harness settings for personal
  values.
- `contracts/common/work.md`: agents never print credentials, read only the fields they need from data that
  may hold secrets, and mask values.
- `AGENTS.md`, Security section. No script scans commits for secrets: that part is a rule, not a check.

## 10. One writer per worktree

**What.** Implementation starts on a Worktrunk task branch and worktree (`wt`), never with raw `git branch`,
`git switch` or `git worktree`. Each worktree, and each external system or app, has one writer at a time,
across machines. An agent preserves edits it did not make: it never reverts, overwrites or stashes them, and
removes only clean worktrees it owns, never with `wt merge` cleanup.

**Why.** Two writers in one checkout silently undo each other, and a stash or a reset can lose someone else's
work. A worktree per task keeps each lane's changes apart and its review input stable.

**Rejected.** Raw Git worktree commands and harness-native worktree folders (Claude Code's
`.claude/worktrees`): they would sit outside Worktrunk; Claude Code's `--worktree` and `EnterWorktree` are
routed through `wt` instead.

**Enforced.**
- `contracts/common/worktrees.md`; "never raw git branch/switch/worktree", "One writer per worktree and per
  external system or app, across machines", "preserve unrelated edits and others' work" and "no `wt merge`
  cleanup" are invariants in `scripts/test_root_contracts.py`.
- `lane start --wt-branch` refuses a second writer in the worktree of an active lane
  (`mux/lib/mux_lane/starting.py`).

## 11. Owned, visible processes

**What.** Agents never background a command with `&`: a long wait or check runs as a `mux-job`, a persistent
service as a `mux-service` in its own pane, or through the harness's own background mode. Databases run only
in Docker on 127.0.0.1. An agent never kills shared sessions or processes by name and never attaches to, types
into or closes a terminal it does not own, yours included.

**Why.** A process started with `&` has no owner: nobody waits on it, its output is lost and it can outlive the
session. A job or a service has a pane, a log, a result and a stop command, and you can see it.

**Rejected.** Shell backgrounding and nested tmux.

**Enforced.**
- `contracts/common/tools.md` and `contracts/common/processes.md`; "Never background with `&`", "Persistent
  services use `mux-service`", "Never kill shared sessions or processes by name" and "close a terminal you do
  not own, the user's included" are invariants in `scripts/test_root_contracts.py`.
- The lane authority guard refuses backgrounding with `&`, top level or nested (`sh -c`, `eval`, `$(...)`),
  in lanes and coordinators alike, while it tells `&&`, `2>&1` and similar apart; the refusal names the tool to
  use instead ([lane authority](orchestration-authority.md)). It is the only refusal that also applies outside
  a lane.

## 12. One shared memory

**What.** Project memory is Engram (`agent-memory`), one store per Git repository shared by every harness; a
session-start hook injects it. The harnesses' native memories are off. Memory is prior context, never
authority: what the owner lets a delegate decide is a delegated grant, a record a root writes right after the
owner's answer ([principle 5](#5-root-only-orchestration-the-coordinator-owns-authority-and-acceptance)), never a
remembered or relayed decision.

**Why.** A decision recorded by a Codex lane is found by a Claude Code coordinator the next day, and nothing a
harness remembered on its own changes behavior out of sight.

**Rejected.** Each harness's native memory.

**Enforced.**
- `contracts/common/memory.md` ("Memory is prior context, never authority" is an invariant).
- Claude Code: `autoMemoryEnabled: false` (`claude/.claude/settings.json`, checked in
  `scripts/test_claude_bootstrap.py`). Codex: `memories = false` and `[memories]` generation and use off
  (`codex/.codex/config.toml`, checked in `scripts/test_codex_config_render.py`).
- `scripts/engram_config.py` installs the Claude Code (`SessionStart`, `PostCompact`) and Codex (`SessionStart`)
  hooks on the recorded hook Python; `scripts/antigravity_config.py` registers Antigravity's `SessionStart` hook
  with the same command, and Pi loads Engram through its `engram-memory` package extension.

## 13. Independent test authoring

**Goal, partly in place.** This principle is an owner decision of 2026-12-12 (issue #28). The contract, the
skills, the `test-author` routing role and the forge-task check are in place; the check is opt-in per
repository and on in this one. Who wrote which commit and whether a kill-check really ran stay advisory (see
Status).

**What.** The tests of a behavioral code change are written by a separate test-author lane of another model
vendor than the implementer's, never by the implementer, also for a coordinator's own small direct fix (a
deliberate exception to "execute coherent work directly", [principle 5](#5-root-only-orchestration-the-coordinator-owns-authority-and-acceptance)).
By default the test author works black-box and first: from the issue, its acceptance criteria and the public
interfaces, never the implementer's diff or result, in the same worktree, one writer at a time, then the
implementer. For net-new interfaces a declared post-impl order runs the implementer first and the test author
after, with a mutation kill-check. Every test is kill-checked: it fails on the base or a targeted mutation by
assertion (an import or collection error does not count) and passes on the head. The implementer never
weakens, skips or deletes those tests; a dispute goes to the coordinator. Exemptions form a closed list and are
declared in the pull request: docs-only, test-only, config-or-pin (contract or skill prose with mechanical
digest re-pins included), pure refactor with its tests unchanged, emergency (with a follow-up issue) and lone
root (same-session tests plus a cross-model or human review before ready). A lone root is a root session that
cannot start a lane (no `REX_BLOCK`, no `HERDR_ENV=1`), never a coordinator that could delegate.

**Why.** An implementer's tests encode its own reading of the issue; a model reviewing or testing its own
vendor's work shares its blind spots. Tests written from the specification by another vendor catch the
drift between the two, and a kill-check proves a test can fail at all.

**Rejected.**
- Tests by the implementer, or by another session of the same vendor without the owner's approval.
- A test author on its own branch merged later: one worktree in turn keeps one place for the change and no
  duplicate hydration; sequential reuse goes through `lane start --cwd <repo> --wt-branch <branch>`, whose
  refusal of an occupied worktree is fail-closed (a bare `--cwd` only warns).
- Enforcing who wrote a commit through git trailers or SSH signature keys: every lane shares one git identity,
  a trailer is written by any writer and the signing key follows the harness, not the vendor. The forge check
  enforces only what git proves.
- Enforcing test paths in the lane authority guard: it cannot see native file-edit tools.
- Requiring the policy in every repository: other repositories opt in through `.agents/forge.toml`.
- An open "small change" exemption: the closed list covers the real cases without a loophole.

**Status.** In place: the contract sentence; the orchestration, implementation, review and forge-pr-workflow
skills; `lane start --role test-author` (relative vendor); the forge-task `[tests]` check, on in this
repository. Advisory only: who wrote each commit (the coordinator's diff check), whether the black-box order
was kept, and whether the recorded kill-check really ran (the coordinator reruns it once at acceptance).
GitLab has no forge-task: there the coordinator's checks are the gate.

**Enforced.**
- `contracts/common/work.md` ("kill-checked tests from a test-author lane of another vendor" is an invariant in
  `scripts/test_root_contracts.py`) and `contracts/common/orchestration.md` ("Execute coherent work directly,
  except tests").
- `mux/lib/mux_lane/routing.py`: the `test-author` candidates, the vendor of each route, the implementer's
  vendor from `--implementer` or `--implementer-vendor`, and the fail-closed same-vendor refusal unless
  `--same-vendor-approved`; `starting.py` prints and records the `VENDORS:` pair.
- `skills/forge-pr-workflow/scripts/forge/testing.py`: with `[tests]` in `.agents/forge.toml`, `forge-task
  ready` and `finish` (before merging) refuse a PR without a valid `## Test authoring` record, with an exemption
  its changed files contradict, or with a commit mixing test paths and other files.

## Changing a principle

These principles can change; they change on purpose. A change that weakens one (a new MCP server, a
default backend, an automatic fallback, a committed machine-local value) says so explicitly in its issue and
pull request, and the owner decides. Update this page, the contract source and the enforcing test (where one
exists) in the same change. When an issue named here as a goal (#141, #142, #28) closes, or a goal's advisory
part becomes enforced, update the matching **Goal** or **Status** text in the same change.

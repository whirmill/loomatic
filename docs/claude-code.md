# Claude Code harness

Claude Code is a default Loomatic component alongside Pi, Codex and Antigravity, not a provider
inside Pi. It uses the native CLI with the user's Claude subscription. The tested
CLI is **2.1.341**; actual model/account availability is verified after user login.

## Install / sync

```sh
# Install the CLI and Worktrunk, then sync the Claude baseline only.
python3 scripts/bootstrap.py install --yes --packages claude,orchestration --dependencies none
# Configuration only; no installation, login, model call or Rex/Herdr changes.
python3 scripts/bootstrap.py install --yes --packages claude,orchestration --skip-dependency-install
python3 scripts/bootstrap.py doctor --components claude --dependencies claude-code,worktrunk
```

Use `--dry-run` to preview or `--home <temporary-directory>` to rehearse.

The pin is exact and identical on every machine. macOS (arm64/x64) and Linux glibc
(x86_64/ARM64) download the same official 2.1.341 binary
(`downloads.claude.ai/claude-code-releases/2.1.341/<platform>/claude`), verify its
SHA-256 from that release's manifest, install it as
`~/.local/share/claude-code/2.1.341/claude` and link `~/.local/bin/claude` to it; no
Homebrew cask and no remote shell installer. Other Linux architectures/libcs are not
covered. Only that managed copy satisfies the pin: `~/.local/bin/claude` (first on
`PATH`) must link into `~/.local/share/claude-code/2.1.341` and report exactly
2.1.341. Any other `claude` is replaced, even at 2.1.341: an older, newer or
unmanaged one is reported, and a different `~/.local/bin/claude` (a
native-installer link into `~/.local/share/claude/versions`, an earlier plain
binary) moves to the bootstrap backup. A Homebrew `claude-code` cask and the
native installer's versions are never removed; they stay shadowed, and
`bootstrap.py doctor` lists them under "Pinned versions" (remove them yourself,
for example with `brew uninstall --cask claude-code`, if unwanted).
Claude Code's own doctor reports the bootstrap link as a custom launcher, which
upstream keeps in place through updates.

Self-update is off: the managed settings set `env.DISABLE_AUTOUPDATER = "1"`, the
documented switch ([setup: disable auto-updates](https://code.claude.com/docs/en/setup#disable-auto-updates));
`claude doctor` shows `Auto-updates: disabled (set by env: DISABLE_AUTOUPDATER)`.
`autoUpdates` is a `~/.claude.json` preference, not a `settings.json` key, and the
binary ignores it for native installs that set `autoUpdatesProtectedForNative`; that
is why a Linux machine whose Claude settings lacked `DISABLE_AUTOUPDATER` updated
itself from 2.1.329 to 2.1.332. An explicit `claude update` still works; moving
the pin is a repository change (URLs, SHA-256 and `pinned_version`), followed by a
bootstrap on every machine. A new CLI/model may require revalidating this baseline.

### Subscription login: user-owned

From a shell pane in the intended project:

```sh
claude auth login
claude auth status
claude
```

Choose the Claude account/subscription, not Console/API billing. Existing valid
login is preserved. The agent never performs login, buys usage, extracts tokens
or runs a paid smoke prompt. In Claude verify `/status`, `/model`, `/effort` and
`/memory`: the baseline's model and effort (the
[README's default models](../README.md#default-models), set in
`claude/.claude/settings.json`), the expected Claude account, and both
global/project instructions. If the model is unavailable on your plan, stop and
choose explicitly. Do not enable extra usage or fast mode automatically. Model
availability, including the 1M context window, depends on the signed-in plan.

Native user settings select `forceLoginMethod: claudeai`. The native `env` map
sets `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL` and the cloud
provider selectors to empty strings inside Claude Code. Current Claude treats
those values as unset, overriding shell exports; Pi and the shell keep their
own keys. A local `apiKeyHelper` blocks bootstrap until manually reconciled.
This is a user baseline, not an enforced admin/billing boundary: higher-priority
managed/project settings, flags, profiles, gateways or a custom config directory
can change behavior. Always inspect `/status`; never assume a subscription means
unlimited or zero additional charges. No credentials are copied into Loomatic.

## Managed surface

- `~/.claude/CLAUDE.md` (rendered from `contracts/`; it absorbed the former `ROUTING.md`): native workflow, publication limits,
  worktree ownership, tool safety and model routing.
- `~/.claude/settings.json`: merges only baseline leaves; preserves unrelated
  settings, hooks (including Herdr), plugins, local permission rules and model
  settings. `permissions.allow` includes `Bash(gh pr merge *)` to avoid Claude's
  classifier block for `gh pr merge`; this does not grant authority to merge.
  Every merge still requires explicit user authority under the global instructions.
  Inside a delegated lane the lane authority hook below refuses it unless the lane
  was granted `merge`; a hook deny beats an allow rule.
  Managed `allow`/`deny` rules are appended to local ones, so removing a rule
  or key from the baseline alone does not revoke it: also list it in
  `claude/retired-settings.toml` (a key path with every value the baseline gave
  it, or the rule). Sync then removes it from `~/.claude/settings.json` only
  while the installed value is exactly a formerly managed one (an object the
  removal empties goes too); a value you changed stays. A retired rule is a
  plain string, so it goes even if you had also added it yourself. Antigravity and Pi keep the same kind of list
  (`antigravity/retired-settings.toml`, `pi/retired-settings.toml`; shared code in
  `scripts/harness_config.py`).
  The machine report (`scripts/check_machines.py`) compares only this managed
  part on every machine with what origin/main's baseline and retired list would
  sync (`claude_config.managed_projection` and `settings_drift`): a changed
  managed leaf or missing rule, a missing or changed lane guard group (exactly
  the managed hooks, in their order) and a retired setting still present each
  warn, with `bootstrap.py install --yes --skip-dependency-install --components
  claude` as the remedy; local additions never warn, and a file a sync would
  refuse (an `apiKeyHelper`, invalid JSON) is a note. The probe compares on the
  machine and returns names and states only, never a value.
  Conflicting managed files are backed up; settings are private (0600).
- `attribution: false`: no `Co-Authored-By` trailer in commits and no "Generated
  with Claude Code" line in PRs; commits show only your identity and signature.
- `permissions.defaultMode: "bypassPermissions"`: interactive sessions start
  without permission prompts, like delegated roots
  ([orchestration](orchestration.md)), which also pass the mode as an
  explicit flag; `deny` rules and PreToolUse hooks still apply (verified live
  with 2.1.332). Shift+Tab still cycles modes within a
  session. Being a baseline leaf, a local value is reset on the next sync.
- `skipDangerousModePermissionPrompt: true` pre-accepts the warning Claude shows
  when a session starts in `bypassPermissions`.
- `tui: "fullscreen"`: the same renderer on every machine. Unset, Claude picks it per machine, so a new machine and an old one
  looked different. Being a baseline leaf, a local value is reset on the next
  sync.
- `hooks.PreToolUse`: one managed group on `Bash` runs the lane authority guard
  (`~/.local/lib/mux/lane_authority.py`, mux component). Inside a delegated lane
  (`LOOMATIC_LANE` set) it refuses `gh pr merge`, a push to the owning remote's
  default branch, `forge-task ready|finish`, a `git push` to a non-owning remote and `kubectl`/`helm` on production contexts
  unless the lane's grant (its record, else `LOOMATIC_LANE_ALLOW`) names the capability. In every session, a lane or a
  coordinator, it refuses a backgrounding `&` (`cmd &`, `sh -c 'cmd &'`) with guidance to
  use `mux-job`, `mux-service` and `run_in_background`; outside a lane that is the only rule,
  and a command without a backgrounding `&` candidate returns at once. Friction against mistakes, not a security boundary
  ([lane authority](orchestration.md#lane-authority)).
- Foreground advice group (`hooks.PreToolUse` on `Bash`, `~/.local/lib/mux/foreground_advice.py`, mux
  component; issue #66): warn-only, in every session. When a command not run in the background starts, at a
  command-word position, Docker (`docker`, `podman`), another machine (`ssh`, `scp`, `rsync`, `mosh`,
  `rex -S`), an install (brew, npm, pnpm, yarn, `uv sync`/`uv tool install`, pip, `bootstrap.py install`), a test
  suite (pytest beyond one test file or with `-n`, `check_all.py`) or a network fetch without a timeout (`curl`,
  `wget`, `git clone`), it adds context telling the session to run it as a `mux-job` or with `run_in_background`.
  Commands run by `mux-job`, `mux-service`, `herdr-service`, `lane` or `lane-heavy` are not advised, nor a
  heredoc's body (data; the command owning it and those after its terminator line are). Codex and Pi get the same
  classifier with their own mechanism ([Codex](codex.md), [Pi](pi-harness.md)). It never
  refuses: no decision is printed, and an error, an unreadable payload or a missing script print nothing. A
  shell `case` on those words skips `python3` for every other command.
- Root notifier groups (`hooks.PreToolUse` on `AskUserQuestion`, `hooks.Notification` on
  `permission_prompt`): after `mux notify on` a root session's question or permission prompt
  goes to the machine-local ntfy server; in a lane or while off they return at once
  ([root notifier](notify.md)).
- No custom subagent profiles. The native Agent tool is denied by default,
  preserving existing permission rules. All delegation is root-only through
  [Rex or Herdr](orchestration.md), including same-harness work.
- The common orchestration skill is installed separately into ~/.claude/skills by the
  default orchestration component from one canonical source.
- The shared method skills of `skills/selection.toml`, read from the
  harness-neutral `skills/` tree that Pi, Codex and Antigravity also use (an
  optional skill only where its opt-in component is installed: `discord`
  ([Discord CLI](discord.md)), `browser-debug`, `semgrep`, `api-probes` (`posting`)), plus `/finish-pr`,
  which only an explicit invocation runs (`disable-model-invocation`). Resources use an
  exact file whitelist, never installed Pi paths or whole directories. No Pi
  extensions, profiles or tools.

Auth/keychain, `.claude.json`, sessions, trust, native memory, local hooks/MCPs,
custom agents/skills and unrelated files are untouched. Symlinked targets and
ancestors are refused before writing, even repo-backed links. If
`CLAUDE_CONFIG_DIR` points elsewhere, bootstrap stops rather than silently syncing
the wrong location. Settings merge is repeatable and configuration failure rolls
back only the managed surface. Changes to managed leaves are re-applied on sync;
use project settings or deliberately change the baseline for persistent overrides.

Claude 2.1.332 natively supports loading both `CLAUDE.md` and `AGENTS.md` through
`pluginConfigs["cc-plugin-agents-md@builtin"].options.instructionFiles`. No
per-project duplicate instruction files or bootstrap-generated imports needed.
`/memory` verifies loaded
paths. Native Agent/Task delegation, agent teams and custom subagent routing are
not used. Separate root sessions load their own instructions and skills; they do
not inherit the coordinator's conversation or typed profile settings. Concurrent
writers require separate Worktrunk worktrees. Native `claude --worktree` and
`EnterWorktree` are allowed because the `worktrunk` component's hooks route them
through `wt switch --create` / `wt remove` ([Worktrunk policy](orchestration.md#worktrunk));
`.claude/worktrees` is not used. A read-only instruction remains behavioral, not an OS sandbox.

Effort: `effortLevel=high` is the starting value, which a lane's `--effort` changes, and `maxEffortLevel=high` is
the cap Claude clamps every request to (`/effort`, `--effort`, a model default). There is no
`CLAUDE_CODE_EFFORT_LEVEL` pin: it outranks `--effort`, so every lane ran at high whatever it asked for, and sync
removes the `high` an earlier one wrote (`claude/retired-settings.toml`). The cap is a
[billing setting](orchestration-routing.md#billing-settings) (`billing.local.toml`), and `lane start` refuses an
effort above the routing table's `max_effort`. The fallback chain is empty and fast mode is off. Model aliases track upstream versions, not immutable model IDs.

## Lean context

A session starts with only what it needs; the rest is one step away, and none of
it depends on the claude.ai account signed in. Measured with 2.1.332 in this
repository:

- First turn of `claude -p` with Haiku (input plus cache tokens): 25,683
  before, 18,855 with the baseline below.
- Interactive session at start (`/context`, checked live 2026-12-01): 38.6k
  before. Your own sessions now start at 33.4k with Chrome (system prompt 4.5k,
  21 Chrome tools on demand) and 31.9k without it, as in a lane: system prompt
  3k, system tools 22.1k, memory 4.7k, skills 1.3k (Loomatic's skills plus
  the three artifact skills), messages 0.8k, and no MCP tools or server
  instructions.
- Chrome costs about 1.5k; the claude.ai connectors about 2.4k (MCP tools 0.7k
  plus server instructions 1.7k, their tools on demand).

- `enableWorkflows: false`: no dynamic workflows (the root contract forbids
  native multi-agent orchestration); the `Workflow` tool and the bundled workflow
  commands go.
- `skillOverrides`: Claude Code's own skills that it lists to the model
  (`/code-review`, `/loop`, `/simplify`, `/claude-api`, ...) and the skills synced
  from the claude.ai account (`anthropic-skills:*`, keyed by both names) are
  `user-invocable-only`: hidden from the model, still typed as `/name`. To give
  one back to the model for a project, set it to `"on"` in that project's
  `.claude/settings.local.json` (the `/skills` menu writes there); a user-scope
  value is reset on the next sync. Loomatic's own skills stay listed, and
  `finish-pr` hides itself as before. Left on, by design: `artifact-design`,
  `artifact-capabilities`, `artifact-diagramming` and `claude-in-chrome`, which
  the Artifact and Chrome tools tell the model to load first (the artifact
  skills are listed only when the Artifact tool is on).
- `disableBundledSkills` stays unset on purpose: with 2.1.332 it removes the
  bundled skills and workflows outright, so `/loop`, `/simplify`,
  `/code-review`, `/run`, `/schedule`, `/batch`, `/debug` and `/verify` could no
  longer be typed either, and it leaves `plugin-authoring` and the claude.ai
  synced skills listed anyway (checked with the `/context` probe below,
  2026-12-10). `skillOverrides` hides the same skills from the model and keeps
  them typable.
- `env.CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY = "1"`: no session-quality survey
  prompts. `env.CLAUDE_CODE_DISABLE_EXPLORE_PLAN_AGENTS = "1"`: no built-in
  Explore and Plan agents (the `Agent` tool is denied anyway; root-only
  orchestration).
- A model-only skill (the user cannot type it; today `keybindings-help`) gets
  `"name-only"` instead: hidden, it would be unreachable, and by
  name only it costs a few tokens while Claude can still load it when asked.
- `workflow-authoring` is never hidden: while workflows are on, hiding it moves
  its whole reference into the `Workflow` tool (+6k tokens). `/context` shows
  "System tools" growing as "Skills" shrinks under any override, but their sum
  stays the same: the API usage, not that split, is the measure.
- `scripts/check_claude_runtime.py` runs the installed pinned Claude with
  `/context` (no model call, no session saved, no setting sources but the
  baseline) and fails if Claude Code lists a skill to the model other than a
  `name-only` one: after a pin bump, a new bundled skill shows up there; hide it
  or decide to keep it. A second run, with the baseline's `skillOverrides`
  cleared, fails if a skill it hides with `user-invocable-only` is listed to the
  model but missing from the init message's `slash_commands`: that skill is
  model-only and needs `name-only`. The init message's own `skills` list does not
  serve here: with `/context` as the prompt it omits `keybindings-help` (seen
  with 2.1.332), and with a real prompt it costs a model call.
  The probes load no synced skill, so the check also reads, offline, the names
  claude.ai syncs for the signed-in organization (`skills[].name` of
  `~/.claude/skills/synced/<orgId>_<id>/manifest.json`, the `orgId` and config
  directory from `claude auth status`; every bucket when none is that
  organization's) and warns, without failing, about each one the baseline does
  not override under both its names: a newly synced skill reaches
  every live session until it is added here. `built-in-browser`,
  `chrome-browser`, `computer-use` and `deep-research` were added that way.
  `check_all.py --changed` runs it when `claude/`, `skills/`, `contracts/`,
  `scripts/claude_config.py`, `scripts/skill_selection.py`, the check itself or
  the Claude Code pin changed, and reports it as
  skipped when claude is missing, not the pinned version or not signed in.
- Git instructions and the git status snapshot stay (`includeGitInstructions`,
  about 550 tokens).
- Removing any of these keys later goes through `claude/retired-settings.toml`
  (a skill is the key path `["skillOverrides", "<name>"]`, value
  `"user-invocable-only"`).

Interactive sessions: claude.ai connectors off by default, Chrome as Claude
Code's own setting says. Both are chosen at launch, and neither can be turned on
inside a running session.

- Connectors: `zsh/.config/zsh/env.zsh` exports
  `ENABLE_CLAUDEAI_MCP_SERVERS=false` unless it is already exported.
  `claude-full` starts one session with them, and `claude-full --continue` (or
  `--resume`) reopens the last conversation with them. To keep them on for a
  machine, export `ENABLE_CLAUDEAI_MCP_SERVERS=true` in
  `~/.config/zsh/secrets.zsh`, which `env.zsh` sources after this default.
  `claude-full` also turns the Artifact tool and feedback drafts back on
  ([lean tools](#lean-tools)).
- Chrome: nothing here touches it. It follows Claude Code's own setting
  (`claudeInChromeDefaultEnabled` in `~/.claude.json`, set from `/chrome` or
  `/config`). `claude --chrome` or `claude --no-chrome` overrides it for one
  session. Inside a session started without Chrome, `/chrome` shows "Status:
  not enabled in this session" and offers only Manage permissions, Reconnect
  extension and Turn off by default, so it cannot turn Chrome on there. Quit
  and run `claude --chrome --continue` instead.

Delegated lanes start lean whatever the shell says: `lane start` passes
`--no-chrome` and exports `ENABLE_CLAUDEAI_MCP_SERVERS=false` in the lane's pane
([orchestration](orchestration.md)). Neither switch is
`disableClaudeAiConnectors`, which no other scope or variable can turn back on.
A lane on an Opus `--model` whose role is not `coordinator` also starts with
`--autocompact 600k`, so it compacts at 600K tokens; a coordinator keeps the
full 1M window (issue #142).

## Lean tools

"System tools" was the largest part of a session's start after the lean
context. What the baseline does with the optional tools:

| Tool | Baseline |
|---|---|
| Artifact (+ ArtifactComments) | off by default, on in `claude-full` |
| SendFeedback | off by default, on in `claude-full` |
| ScheduleWakeup, CronCreate, CronDelete, CronList | kept: coordinators' heartbeats and scheduled steps |
| SendMessage, ListAgents | kept |
| RemoteTrigger, ShareOnboardingGuide, PublishPlugin, DesignSync, PushNotification | denied in the baseline |

Measured with 2.1.332 (interactive Haiku session in an owned pane,
`--no-chrome`, installed baseline, `/context`):

| Configuration | Total | System tools |
|---|---:|---:|
| Baseline before | 32.0k | 22.1k |
| `CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0` | 17.7k | 8.5k |
| + the five deny rules | 17.3k | 8.0k |

- `CLAUDE_CODE_DISABLE_ARTIFACT=1` removes the `Artifact` tool (and with it the
  artifact skills' listing); `CLAUDE_CODE_SEND_FEEDBACK=0` removes
  `SendFeedback`. Both are per launch, like the connectors switch:
  `zsh/.config/zsh/env.zsh` exports them unless already exported, and
  `lane start` exports them in a Claude lane's pane or block. They are not the
  settings keys `enableArtifact: false` and `feedbackDrafts: "off"`: a `false`
  in any settings file cannot be turned back on by any other file, flag or
  variable.
- `claude-full` gets them back: it starts `claude` with both variables unset
  (no value of `CLAUDE_CODE_DISABLE_ARTIFACT` turns the tool on) and the
  connectors on, for that session only.
- `permissions.deny` names, by bare name (which removes a tool from the
  context, not just its calls), the five tools above. Deny rules add up
  across settings files, so `claude-full` does not undo them. `schedule` is
  `"off"` in `skillOverrides`: `RemoteTrigger` backs `/schedule` (tools
  reference). `design-sync` keeps its value: neither the documentation nor the
  init message ties it to `DesignSync`.
- `scripts/check_claude_runtime.py` fails when the installed Claude Code, with
  the baseline, offers a tool the baseline denies by bare name (the init
  message's `tools`, no model call). Non-interactive sessions never load
  `Artifact` or `SendFeedback`, so the two variables were verified by the
  coordinator in live sessions (`claude` and `claude-full`).

To get a denied tool back for good, remove it from `permissions.deny` in
`claude/.claude/settings.json` and list it under `deny` in
`claude/retired-settings.toml` (sync then removes it from
`~/.claude/settings.json`), and set a skill that needs it back to its former
value.

## Rex, Herdr and memory

Run `claude` in a Rex terminal or a Herdr pane; both detect the CLI. Rex's
`rex` skill and SessionStart hook come from `rex skill setup`, which the `rex`
component runs ([Rex: agent skill and hooks](rex.md#agent-skill-and-hooks)).
On Herdr, native conversation restore needs Herdr's integration, which the
`herdr` component installs when `~/.claude` exists and it is missing or outdated
(`LOOMATIC_HERDR_AGENT_SETUP=0` skips that); check it with:

```sh
herdr integration status
```

The official integration owns `~/.claude/hooks/herdr-agent-state.sh` and adds its
SessionStart hook to local Claude settings. It reports the session reference to
the inherited local Herdr socket, not to an external service. It does **not**
replace screen-based working/blocked/done detection. It takes effect in new
Claude sessions; there is no reason to stop the Herdr server. A Claude sync
preserves these hooks; their files are Herdr's and Rex's own writes, not
Loomatic's. See [Herdr preferences](herdr.md).

Native compaction stays on; native auto memory is off (`autoMemoryEnabled: false`).
The `engram-memory` component adds a SessionStart hook (recall, also after
compaction) and a PostCompact hook (checkpoints `compact_summary`) so Claude shares
one Engram memory per repository with Pi, Codex and Antigravity; see
[shared Engram memory](pi-engram-memory.md). Herdr tab and pane naming is a Herdr
plugin, not a Claude hook ([naming](orchestration.md#naming-every-root-session)).
No ad-hoc notification hooks beyond the managed [root notifier](notify.md): the root contract
allows no extra hook without an identified gap and explicit authorization.

## Agent tool shell

Claude Code runs tool commands in zsh with bash-like word splitting and no
`nomatch` errors; `zsh/.zshrc` restores stock options while it is sourced, so
Claude's shell snapshot keeps normal startup semantics. How and where this
applies, and how to opt out: [agent tool shell](bootstrap.md#shell-editor-and-terminal-notes).

## Verification

```sh
uv run pytest scripts/test_claude_bootstrap.py scripts/test_herdr_bootstrap.py
python3 scripts/check_claude_runtime.py   # the installed pinned claude, no model call
python3 scripts/check_all.py
claude --version
claude doctor
herdr config check
herdr integration status
```

Source tests use temporary homes and mocks, without API calls, login or remote
package installs. The skill drift probe above is an installed-runtime check
(`check_claude_runtime.py`, run by `check_all.py --changed`), not part of them. `claude doctor` is a local installation/settings diagnostic,
not proof of successful subscription inference. Interactive skill use,
root-session coordination, account/model eligibility and real notification delivery require user validation.

References (checked 2026-10-24): [setup](https://code.claude.com/docs/en/setup.md),
[settings](https://code.claude.com/docs/en/settings-reference.md),
[authentication](https://code.claude.com/docs/en/authentication.md),
[memory](https://code.claude.com/docs/en/memory.md),
[subagents](https://code.claude.com/docs/en/sub-agents.md),
[skills](https://code.claude.com/docs/en/skills.md).

## YOLO mode (removed)

YOLO mode (`/yolo`, unattended sessions in all four harnesses) was removed after
real use: it caused more trouble than it saved and ran hooks on every turn. What
it may have left behind is inert; the manual cleanup is in
[Legacy cleanup](bootstrap.md#legacy-cleanup).

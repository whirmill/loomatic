# Claude Code harness

Claude Code is a default Loomatic component alongside Pi, Codex and Antigravity, not a provider
inside Pi. It uses the native CLI with the user's Claude subscription. The tested
CLI is **2.1.358**; actual model/account availability is verified after user login.

## Install / sync

```sh
# Install the CLI and Worktrunk, then sync the Claude baseline only.
installer/sync install --yes --packages claude,orchestration --dependencies none
# Configuration only; no installation, login, model call or Rex/Herdr changes.
installer/sync install --yes --packages claude,orchestration --skip-dependency-install
installer/sync doctor --components claude
```

Use `--dry-run` to preview or `--home <temporary-directory>` to rehearse.

The pin is exact and identical on every machine. The CLI comes from the package lists
([package sources](package-sources.md)): `installer/mise.toml` names
`aqua:anthropics/claude-code` 2.1.358, and an explicit install runs `mise install --locked`,
which downloads the official GitHub release tarball for macOS (arm64/x64) or Linux
(x86_64/ARM64), checks it against the sha256 `installer/mise.lock` records (each tarball
holds the very binary the 2.1.358 manifest at `downloads.claude.ai` names, checked on every
platform at this pin, 2026-12-26), installs it under mise's installs and links `~/.local/bin/claude` to it;
no Homebrew cask and no remote shell installer. Other Linux architectures/libcs are not
covered. A different `~/.local/bin/claude` (a native-installer link into
`~/.local/share/claude/versions`, the former archive install's link into
`~/.local/share/claude-code/<version>`, an earlier plain binary) moves to the run's backup.
A Homebrew `claude-code` cask, the native installer's versions and a former
`~/.local/share/claude-code` are never removed (remove them yourself, for example with
`brew uninstall --cask claude-code`, if unwanted). The configuration-only sync installs
nothing; `check_claude_runtime.py` runs only on a claude that reports the pin.
Claude Code's own doctor reports the bootstrap link as a custom launcher, which
upstream keeps in place through updates.

Self-update is off: the managed settings set `env.DISABLE_AUTOUPDATER = "1"`, the
documented switch ([setup: disable auto-updates](https://code.claude.com/docs/en/setup#disable-auto-updates));
`claude doctor` shows `Auto-updates: disabled (set by env: DISABLE_AUTOUPDATER)`.
`autoUpdates` is a `~/.claude.json` preference, not a `settings.json` key, and the
binary ignores it for native installs that set `autoUpdatesProtectedForNative`; that
is why a Linux machine whose Claude settings lacked `DISABLE_AUTOUPDATER` updated
itself from 2.1.329 to 2.1.332. An explicit `claude update` still works; moving
the pin is a repository change (the version in `installer/mise.toml`, then `mise lock`
with the oldest mise in use, [mise rules](package-sources.md#mise-rules)), followed by an
explicit install on every machine. A new CLI/model may require revalidating this baseline.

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
`dotfiles/claude/.claude/settings.json`), the expected Claude account, and both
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
  Managed `allow`/`deny` rules are appended to local ones, so removing a rule
  or key from the baseline does not revoke it in an installed home: sync never
  removes a setting it no longer manages (Antigravity and Pi alike, since stage
  8c, #171). Add the exact entry to remove to [cleanup.md](cleanup.md).
  Conflicting managed files are backed up; settings are private (0600).
- `"theme": "dark"`: Claude Code's own dark theme (owner decision, 2026-12-22; #379's custom Merino Dark
  is retired, and its leftover `~/.claude/themes/merino-dark.json` is removed by hand, [cleanup.md](cleanup.md)).
  `/theme` still switches; a theme picked there lasts until the next sync reasserts the baseline's.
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
- Retired hook scripts (the foreground advice, `~/.local/lib/mux/foreground_advice.py`, #159, and the lane authority
  guard's `Bash` group, #167, [lane authority](orchestration.md#1-the-model)): their groups are removed by hand
  since stage 8c, #171 ([cleanup.md](cleanup.md)). For the managed hooks it still owns, sync replaces every form
  an earlier sync wrote (`harness_config.drop_hook_matching`: a command naming the script single-quoted, beside no
  other path but the hooks' interpreter), keeping every other hook, matcher and the order; a form you edited stays
  and is reported.
- Root notifier groups (`hooks.PreToolUse` on `AskUserQuestion`, `hooks.Notification` on
  `permission_prompt`): after `loomux notify on` a root session's question or permission prompt
  goes to the machine-local ntfy server; in a lane or while off they return at once
  ([root notifier](notify.md)).
- Background-launch guard (`hooks.PreToolUse` on `^Bash$`, `loomux --as=bg-guard`, #332): inside Rex or Herdr it
  denies a `run_in_background` Bash call that is not a lane or `loomux-job` wait, pointing to `loomux-job run` and
  `loomux-service start`, and any Bash call that runs a harness non-interactively (`codex exec`, `claude -p`, ...,
  #370), pointing to `lane start <name> --role <role>` (a review: `--role review`); outside them, with `LOOMUX_BG_GUARD=0` or without loomux it returns at once, and it never
  blocks on its own failure ([background launches](loomux.md#background-launches)). Sync owns it, the notifier
  groups, the lane events' groups and the turn-end guard together, so none drops another.
- Lane events (`hooks.Stop`, `hooks.SessionStart`, and `hooks.PostToolUse` on `^Bash$` for a `lane start` or `lane send`;
  `lane rewake --claude` with `asyncRewake`, timeout 14700 s; #587, #588, #589): a coordinator arms no wait. The hook waits
  while Claude Code goes on and wakes it with its lanes' events ([the Claude Code
  hook](orchestration.md#the-claude-code-hook)). `lane watch --mine` as a background command is only the fallback the hook
  names when it cannot wait, and the way without the hook; `Monitor` stays denied ([per
  harness](orchestration.md#4-sending-waiting-and-watching)). Sync installs these entries when Claude Code is 2.1.358 or
  later (the version `~/.local/bin/claude` leads to, else the pin and what the `claude` on PATH says) and the installed
  loomux runs the command; otherwise it keeps the turn-end guard.
- Turn-end guard (`hooks.Stop`, `lane stop-guard --claude`, hidden, #556), only without the hook above:
  when a root or a coordinator lane inside Rex or Herdr ends its turn with open lanes that no live wait or watch
  (or, for a lane on this machine, live event listener) covers, it blocks the stop once, naming them and `lane watch --mine --timeout-min 240` ([what counts as covered](orchestration.md#the-turn-end-guard)). It never
  blocks a stop a hook already continued (`stop_hook_active`), nor the same lanes again within 10 minutes unless they
  were covered in between, and it lets the stop through on any error, at its 10 s timeout or without loomux. Claude
  Code runs no `Stop` hook when you interrupt the turn (its hooks reference, read for 2.1.358; not tried live).
- Status line (`statusLine`, `loomux --as=claude-status-line`, `tools/loomux/internal/claudestatus`,
  #542; the owner's decision under [principle 2](principles.md), 2026-12-28): Claude Code runs it with its status line
  JSON on stdin at each answer. In a Claude lane (`LOOMATIC_LANE` naming a lane whose start record here has this
  `LOOMATIC_LANE_GENERATION` and kind `claude`, the lane's own Claude Code: `CLAUDE_CODE_SESSION_ID`, when set, is the
  JSON's `session_id`) the helper writes `<state dir>/<lane>/.meta/rate-limits.json` (0600): `v`, the lane's
  `generation`, `at` and only `rate_limits.five_hour` and `seven_day`, each only its `used_percentage` and `resets_at`
  (Claude Code's own names, from [its status line docs](https://code.claude.com/docs/en/statusline), read for 2.1.358;
  the JSON has them only for a claude.ai subscription, after the session's first answer). Nothing else of the JSON is
  written: no transcript path, prompt, cwd, model, cost, session or workspace, nor the gateway's `spend_limit`. A
  lane's quota marker reads it ([quota markers](orchestration.md#route-chain-and-quota-markers)). Outside a lane it
  records nothing; it never fails the status line (exit 0, every error silent, its line written whole or not at all).
  - **No status line of yours:** sync writes `{"type": "command", "command": <the helper>}`, which prints one line, the
    rate-limit usage of your subscription: `5h 42% · 7d 18%` (each window's `used_percentage` rounded to an integer,
    the windows Claude Code gives, in that order; the owner's decision, #542), in every session, a lane or not. It
    prints nothing when Claude Code gives no `rate_limits` (an API-key login, before the session's first answer), and
    no colour, nor anything else of its input. It runs in a few milliseconds; without loomux (or with an older one)
    the row stays blank. While any status line is set, this one or yours, Claude Code hides a few footer hints (`?
    for shortcuts`, the voice dictation hint; its docs). Sync never removes a key it no longer manages: to get those hints
    back after you drop the claude component (or to opt out), delete `statusLine` from `~/.claude/settings.json` by
    hand; a later sync of the component writes it again.
  - **A command status line of yours:** sync chains it, once, and says so once on the install's stderr (a `note:`,
    never from `--dry-run` or a check): its `command` becomes `{ <in a lane, the helper --tee> || cat; } | {`, a
    newline, your command as written, a newline and `}`, its other keys (`padding`, `refreshInterval`) untouched. The helper
    copies Claude Code's input to your command byte for byte before it records (and `cat` does where it does not run:
    outside a lane, without loomux, an older loomux), so your command reads the same input and its output, stderr and
    exit status are the status line's (tested with quotes, several lines, a brace group, heredocs, a subshell's exit
    and a command that reads nothing). A later sync takes your command back from between the first line and the
    closing `}`, from any form and home a sync wrote, and writes the current one (edit your command there;
    `/statusline` writing a new one is chained again). To undo the chain, keep only that middle part.
  - **What the chain would break is not chained:** a command that holds only blank lines and comments, or ends in an
    unescaped backslash (the brace group needs a command, and a final backslash would join it to the closing `}`), is
    left as you wrote it, taken back out of a chain it is in, with a warning; a chain you emptied becomes the helper
    alone. A heredoc left without its closing word at the very end is not detected: close it.
  - **Any other `statusLine`** (not a `command` one, or a command that runs the helper in a form no sync wrote): left
    exactly as it is, with a warning on each sync; lane quota markers then read Claude's limits from its messages only.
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
`CLAUDE_CODE_EFFORT_LEVEL` pin: it outranks `--effort`, so every lane ran at high whatever it asked for; the `high`
an earlier sync wrote is removed by hand ([cleanup.md](cleanup.md)). The cap is a
[billing setting](orchestration.md#billing-settings) (`billing.local.toml`), and `lane start` refuses an
effort above the routing table's `max_effort`. The fallback chain is empty and fast mode is off. Claude Code does not switch models on its own in the cases that matter here (principle 4):
`CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1` turns off the automatic switch after a safeguard-flagged message, and
`switchModelsOnFlag: false` ("Ask each time") makes an interactive session stop at the flagged request instead of
switching; `CLAUDE_CODE_DISABLE_MODEL_ACCESS_FALLBACK=1` keeps it from picking another model when the provider refuses
the session's model. A sync resets all three. Narrower paths remain and do not concern the pinned Opus 5.5: Fable's
own limit fallback, an undocumented refusal fallback during compaction (`CLAUDE_CODE_NO_MODEL_FALLBACK` would turn it
off but can make compaction fail, so it is not set), and `--resume` of a session whose saved model was retired.

Model: the baseline pins `"model": "claude-opus-5-5"`, the author's default: a root session coordinates, and Opus
5.5 coordinates best. Opus 5.6 works well as a delegate under a detailed brief, so the author's machine-local
[routing table](orchestration.md#the-routing-table) (`~/.config/loomux/routing.toml`, not shipped here; the example
leaves `writer` on the harness default) sets writer lanes to it (owner decision, 2026-12-22, on trial). An alias
such as `opus` would follow the newest version (since Claude Code 2.1.354, Opus 5.6); a model ID in settings stays
as written. `/model` still switches a session.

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

- `enabledPlugins: {"cc-plugin-easel@builtin": false}`: no charts mod (owner
  decision, #560). easel is a mod built into Claude Code that every session with
  a claude.ai login loads, lanes included: a chart tool (`mcp__easel__chart`), a
  system-prompt line, a server instruction and automatic charts for MCP results.
  Loomatic uses none of them. No environment variable turns it off, and
  `disableAllHooks` does not stop a built-in mod. The merge is key by key, so
  your own plugins keep their entries; easel turned on from `/plugin` lasts
  until the next sync. `claude-full` turns it on for one session.
- `syncClaudeAiPlugins: false`: no plugins synced from the claude.ai account or
  its organization, which would bring their skills, hooks and MCP servers
  unannounced (#560). Synced skills stay on (`syncClaudeAiSkills` is unset);
  `skillOverrides` below hides them from the model.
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
- `installer/sync check check_claude_runtime.py` runs the installed pinned Claude with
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
  `installer/sync verify --changed` runs it when `dotfiles/claude/`, `skills/`, `contracts/`,
  `tools/installer/internal/claudecfg`, `tools/installer/internal/skills`, the check itself or
  the Claude Code pin changed, and reports it as
  skipped when claude is missing, not the pinned version or not signed in.
- Git instructions and the git status snapshot stay (`includeGitInstructions`,
  about 550 tokens).
- Removing any of these keys later leaves it in installed homes: add its removal to [cleanup.md](cleanup.md)
  (a skill is the key path `["skillOverrides", "<name>"]`, value
  `"user-invocable-only"`).

Interactive sessions: claude.ai connectors off by default, Chrome as Claude
Code's own setting says. Both are chosen at launch, and neither can be turned on
inside a running session.

- Connectors: `dotfiles/zsh/.config/zsh/env.zsh` exports
  `ENABLE_CLAUDEAI_MCP_SERVERS=false` unless it is already exported.
  `claude-full` starts one session with them, and `claude-full --continue` (or
  `--resume`) reopens the last conversation with them. To keep them on for a
  machine, export `ENABLE_CLAUDEAI_MCP_SERVERS=true` in
  `~/.config/zsh/secrets.zsh`, which `env.zsh` sources after this default.
  `claude-full` also turns the Artifact tool and easel back on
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
| easel's chart tool (`mcp__easel__chart`) | off by default through `enabledPlugins` ([lean context](#lean-context)), on in `claude-full` (#560) |
| ScheduleWakeup, CronCreate, CronDelete, CronList | kept: coordinators' heartbeats and scheduled steps |
| SendMessage, ListAgents | kept |
| RemoteTrigger, ShareOnboardingGuide, PublishPlugin, DesignSync, PushNotification | denied in the baseline |
| `mcp__claude-code-remote` (locally `list_events`: reads your cloud sessions) | denied in the baseline (#560) |
| Monitor | denied in the baseline: it starts long-lived processes that `bg-guard` never sees (#548) |

Measured with 2.1.332 (interactive Haiku session in an owned pane,
`--no-chrome`, installed baseline, `/context`):

| Configuration | Total | System tools |
|---|---:|---:|
| Baseline before | 32.0k | 22.1k |
| `CLAUDE_CODE_DISABLE_ARTIFACT=1`, and the feedback tool Claude Code has since removed (#565) off | 17.7k | 8.5k |
| + the five deny rules | 17.3k | 8.0k |

- `CLAUDE_CODE_DISABLE_ARTIFACT=1` removes the `Artifact` tool (and with it the
  artifact skills' listing). It is per launch, like the connectors switch:
  `dotfiles/zsh/.config/zsh/env.zsh` exports it unless already exported, and
  `lane start` exports it in a Claude lane's pane or block. It is not the
  settings key `enableArtifact: false`: a `false` in any settings file cannot be
  turned back on by any other file, flag or variable.
- `claude-full` gets it back: it starts `claude` with the variable unset
  (no value of `CLAUDE_CODE_DISABLE_ARTIFACT` turns the tool on), the
  connectors on and `--settings '{"enabledPlugins":{"cc-plugin-easel@builtin":true}}'`,
  for that session only. `--settings` outranks the user settings, so easel is
  back too; a deny on `mcp__easel` could not be undone this way, and it would
  leave the mod's automatic charts running. Passing your own `--settings` to
  `claude-full` replaces its easel override, so easel stays off unless yours
  turns it on.
- `permissions.deny` names, by bare name (which removes a tool from the
  context, not just its calls), the tools above, and `mcp__claude-code-remote`
  as a whole server, so a tool the server adds later is denied too. That server
  is Claude Code's own; it has no environment variable, and Loomatic runs no
  cloud sessions. `Monitor` is there for
  another reason than context (owner decision, 2026-12-26, #548): the
  [background-launch guard](loomux.md#background-launches) judges only shell
  tools, so a `Monitor` command would be a background launch it cannot refuse.
  Wait on a `loomux-job`, and on a lane only when the hook asks, with a `run_in_background` Bash command.
  Deny rules add up
  across settings files, so `claude-full` does not undo them. `schedule` is
  `"off"` in `skillOverrides`: `RemoteTrigger` backs `/schedule` (tools
  reference). `design-sync` keeps its value: neither the documentation nor the
  init message ties it to `DesignSync`.
- `installer/sync check check_claude_runtime.py` fails when the installed Claude Code, with
  the baseline, offers a tool the baseline denies by bare name (the init
  message's `tools`, no model call). Non-interactive sessions never load
  `Artifact`, so its variable was verified by the coordinator in live sessions
  (`claude` and `claude-full`). A server rule
  (`mcp__claude-code-remote`) covers every offered tool of that server. Whether a
  non-interactive session loads that server at all is not verified, and easel is
  no deny rule: check both in a live session.

To get a denied tool back for good, remove it from `permissions.deny` in
`dotfiles/claude/.claude/settings.json`, remove it from `permissions.deny` in
`~/.claude/settings.json` too (sync never removes it there), and set a skill that needs it back to its former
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
plugin, not a Claude hook ([naming](herdr.md#naming-every-root-session)).
No ad-hoc notification hooks beyond the managed [root notifier](notify.md): the root contract
allows no extra hook without an identified gap and explicit authorization.

## Agent tool shell

Claude Code runs tool commands in zsh with bash-like word splitting and no
`nomatch` errors; `dotfiles/zsh/.zshrc` restores stock options while it is sourced, so
Claude's shell snapshot keeps normal startup semantics. How and where this
applies, and how to opt out: [agent tool shell](shell-and-editor.md#agent-tool-shell).

## Verification

```sh
go test ./tools/installer/internal/app -run 'Claude|Herdr'   # the installer's (Go env: AGENTS.md)
installer/sync check check_claude_runtime.py   # the installed pinned claude, no model call
go test ./tests/repo/...   # the source checks (Go env: AGENTS.md)
claude --version
claude doctor
herdr config check
herdr integration status
```

Source tests use temporary homes and mocks, without API calls, login or remote
package installs. The skill drift probe above is an installed-runtime check
(`check_claude_runtime.py`, run by `installer/sync verify`), not part of them. `claude doctor` is a local installation/settings diagnostic,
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
[cleanup.md](cleanup.md).

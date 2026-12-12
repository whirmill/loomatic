# Pi root harness runbook

Pi is a default macOS/Linux component. The shipped root default is the author's choice (the
[README's default models](../README.md#default-models), set in `pi/.pi/agent/settings.json`), on the Google
AI Ultra plan (`google-ai-ultra`, a Pi subscription provider: the user signs in with `/login google-ai-ultra`,
again every 7 days; no key is synced, and `scripts/check_pi_runtime.mjs` names a missing login); change it there, and
explicit model/provider choices remain user-owned. The picker (`enabledModels`) offers
Google AI Ultra Gemini 4 Neon, Hydrogen and Carbon, GPT-6 Luna through `openai-codex` (the ChatGPT plan's Codex
service), Anthropic Claude Fable 5.1, Haiku 5.5, Opus 5.5 and Sonnet 5.5, OpenRouter DeepSeek V4.1 Flash, GPT-6.2 Sol, Claude Opus 5.5, Claude Haiku 5.5, Gemini 4 Neon and
Gemini 3.8 Flash. Sync removes the entries the picker dropped
(pi/retired-settings.toml): Sol 6.1, Astra, GPT-5.6 Terra, Claude Opus 5, Sonnet 5 and
Fable 5, OpenRouter MiMo V2.6 Flash and Qwen3 Coder Next, the `openai` sign-in GPT-6 Luna and the
Z.ai GLM 5.3 models. Pi now has **no native
subagent system**. All useful delegation, same or different harness, uses separate
root CLI sessions through [Rex or Herdr orchestration](orchestration.md).

## Install, sync and verification

```sh
python3 scripts/bootstrap.py install --yes --packages pi,mux,herdr,orchestration --dependencies pi-coding-agent,worktrunk,agent-search,agent-shell,agent-checks
python3 scripts/bootstrap.py install --yes --packages pi,orchestration --skip-dependency-install
uv run pytest scripts/test_pi_bootstrap.py scripts/test_pi_package_manifests.py scripts/test_orchestration.py \
  scripts/test_pi_engram_memory.py scripts/test_pi_browser_helper.py
python3 scripts/check_agent_shell_tools.py
node scripts/test_pi_rex_status.mjs        # one of the scripts/test_pi_*.mjs package tests
node scripts/check_pi_runtime.mjs
node scripts/check_pi_packages.mjs
node scripts/check_pi_engram_extension.mjs
node scripts/check_pi_render.mjs
node scripts/check_pi_background.mjs
```

Runtime checks are offline, no paid inference. Full install resolves exactly Pi 1.9.1
from the bootstrap-managed copy only, on Pi's pinned Node (nvm's v24.24.0, `node_version`
in the manifest, installed with `nvm install` when missing): that Node's `npm install -g
--prefix ~/.local --before 2026-12-11T00:00:00Z @earendil-works/pi-coding-agent@1.9.1` on
macOS and Linux alike (the cutoff resolves the same transitive packages everywhere), into
`~/.local/lib/node_modules/@earendil-works/pi-coding-agent`, with `~/.local/bin/pi` a
managed shim that runs it on `~/.nvm/versions/node/v24.24.0/bin/node`, never the `PATH`
or a project's Node, with `PI_SKIP_VERSION_CHECK=1`
since Pi never updates itself here. Any other `pi`, even at 1.9.1, is replaced: an older,
newer or unmanaged one is reported, and a different `~/.local/bin/pi` moves to the
bootstrap backup. Nothing is written into a Homebrew or nvm prefix: a
`pi-coding-agent` formula's `/opt/homebrew/bin/pi` stays installed, shadowed and
listed by `bootstrap.py doctor`. Worktrunk 0.84.0, the agent toolbelt (agent-search, agent-shell, agent-checks) and pinned npm packages. Transitive
npm resolution is not byte-identical across dates; do not pi update blindly.
Configuration-only sync installs no package. Runtime rules live in
~/.pi/agent/AGENTS.md, rendered from `contracts/`; it absorbed the former
ROUTING.md (model routing) and HARNESS.md (setup, now this runbook). The shared skill is a real file under
~/.agents/skills/orchestration, natively discovered by Pi and Codex.

Pi 1.9.1 additions (checked against 1.9.0's package on 2026-12-11, issue #162): the first
fullscreen interactive start on a machine plays a full-screen Pi to Radius animation (the
vendor's own service) once, then records `radiusIntroShown: true` in
~/.pi/agent/settings.json; Esc closes it, Enter or a click on it opens `/login radius`
while Radius is signed out, and `/radius` replays it. It has no environment variable or
flag of its own. The managed settings set `radiusIntroShown: true`, so it never plays on
its own: an unattended lane would otherwise meet an overlay that reports idle and takes
the brief's Enter as a sign-in ([lane harness flags](orchestration-coordination.md)).
Run `/radius` to see it. A Pi bump checks for any new intro of this kind. The
system prompt also gains a `model` section naming the model each request goes to
(`You are powered by the model <name> (id: <id>, provider: <provider>).`), following
model switches; Pi has no setting to drop it. No new network host or telemetry.

## Managed surface

Bootstrap copies an exact whitelist of instructions, prompts, skills, local
package sources, the managed theme and ~/.local/bin helpers, merging settings/models while preserving
auth, trust, sessions, other theme files, unrelated packages, skills and runtime state.
Conflicts go to the run's directory under ~/.local/state/loomatic/backups/; configuration failures roll back the
managed surface. Package installation/cache changes are external effects.
Formerly managed files are retired through the shared fingerprint manifest
([Retiring managed files](repository-map.md#retiring-managed-files)). Settings the
baseline drops (a settings.json key, a model no longer selectable, a skill
exclusion, a package entry, a web-search.json key, a models.json model) go in
`pi/retired-settings.toml`: sync removes each only while the installed entry or
value is exactly the formerly managed one, so anything you changed or added stays
(a retired model's thinking level goes with it). List a package as the baseline
last wrote it, and a models.json model (`[[models_json]]`) by provider, id and
every table the baseline gave it; its provider stays, even with no models left. Existing
Pi roots must `/reload` or restart to unload already-running JavaScript; file
removal does not unload an extension.

Theme: bootstrap installs `~/.pi/agent/themes/claude-dark-teal.json` and the settings merge selects it
(`"theme": "claude-dark-teal"`, a managed key like `defaultModel`, so a local choice such as `dracula` is
replaced on the next sync; other files in `~/.pi/agent/themes/` stay). It follows Claude Code's default dark
theme (palette read from the Claude Code binary): white text, `#999999` secondary text, `#888888` borders,
`#373737` user messages, Claude's success/error/warning, diff rows (`#225C2B`/`#7A2936`), lavender inline code
and links, its Monokai Extended code colours and its pink bash-mode border. The one deliberate change is the
accent: teal `#2DD4BF` wherever Claude Code uses its orange brand colour (accent, highlighted borders, the
prompt glyph, selected items), so Pi stays recognizable beside Claude Code. Thinking levels go grey (off,
minimal), lavender, blue, violet (high, the default), rose and orange (max). `/theme` still switches for a
session; to keep another theme, drop `theme` from the managed baseline (`pi/.pi/agent/settings.json`) rather
than editing the installed file: the install then leaves the installed `theme` as it is.

Clipboard: on Linux, inside a Rex or Herdr terminal (`REX_BLOCK` or `HERDR_ENV`),
`env.zsh` exports `PI_CLIPBOARD_OSC52=1` (a value already set wins), so Pi copies
through OSC 52 to the terminal you are looking at. Without it Pi sends OSC 52 only
over SSH, and a Rex or Herdr server running in the Linux desktop session would make
it ask for `wl-copy` and the Linux machine's clipboard instead. macOS uses the native
clipboard as before.

## Active packages and skills

- pi-worktrunk 0.13.2: worktrunk tool and /wt placement. Because `pi-worktrunk` appends a
  display-only `custom_message` (`customType: "pi-worktrunk"`, `content: ""`) on session moves
  that `google-ai-ultra` (`google-interactions`) rejects with HTTP 400 (`Missing text in content of
  type text.`), `loomatic-core`'s `sanitize-context.ts` strips empty `text` blocks from `custom`
  and `user` messages on Pi's `context` hook while keeping the TUI transition card intact
  (`scripts/test_pi_sanitize_context.mjs`).
- rpiv-ask-user-question 2.16.0: native root question tool. Its prompt text is
  managed: sync merges `pi/.config/rpiv-ask-user-question/config.json` into
  `~/.config/rpiv-ask-user-question/config.json`, whose `guidance` (`description`,
  `promptSnippet`, `promptGuidelines`) replaces the package's defaults: about 890
  characters (~220 tokens) instead of about 2,980 (~750), keeping when to ask, one
  question per decision, options with the recommendation first, multi-select only
  when needed and never asking what is already settled. The parameter schema's own
  descriptions (~2,000 characters) are not configurable and stay. Local keys there
  (`collapseKey`, `notesKey`) are kept; `guidance` is replaced whole. The package
  reads `$XDG_CONFIG_HOME/rpiv-ask-user-question/config.json` instead when that file
  exists. Restart Pi (or `/reload`) to pick up a change.
- Local pi-render: compact Claude Code style tool rows (`⏺ Read(path)` / `⎿ Read 120 lines`,
  collapsed output with Pi's expand toggle, edit and write diffs with line numbers, red and
  green rows and word marks) with Shiki syntax highlighting in the Pi theme's colours, for every
  built-in tool plus a generic row for other and MCP tools. In the TUI it also draws a `❯ ` prompt on
  the input's first row and a two-line Claude Code style footer (cwd, branch, extension statuses and
  `esc to interrupt`; tokens, cost, context and `provider/model · thinking`, in theme tokens, the thinking
  level in its input-border colour). Rendering only: it
  registers one tool renderer and handlers for four notification events (`session_start`,
  `agent_start`, `agent_settled`, `session_shutdown`), nothing that reaches the model (guarded by
  `scripts/test_pi_render.mjs`). The managed `settings.json` sets `"showHardwareCursor": true`, so Pi
  shows the terminal's own (blinking) cursor instead of a reverse-video cell. Its Shiki
  4.6.0 dependencies come from its `package-lock.json`: the pi component runs Pi's Node `npm ci
  --omit=dev --omit=peer --ignore-scripts --before <components.pi.npm_before>` in
  ~/.pi/agent/packages/pi-render when the lockfile or cutoff changes; with
  `--skip-dependency-install` that step is skipped and reported, and rows draw plain text.
  `scripts/check_pi_render.mjs` (installed runtime) checks real highlighting.
- pi-web-access 0.48.0: `web_search`, `fetch_content` (Readability, PDFs, GitHub
  repos cloned per session) and `get_search_content`. Managed defaults merged into
  ~/.pi/agent/web-search.json: DuckDuckGo as the only allowed search provider, no
  curator, no browser cookies, and the package's `source_check` tool off
  (`tools.sourceCheck.enabled: false`); hosted fetchers stay off by default. API
  keys or a proxy added there locally are kept.
  Tools load on request (`"toolActivation": "dynamic"`, the package's native
  activation): a new session starts with only `web_enable` active, its guidance
  listing the enabled capabilities. When the model calls it, the three web tools
  become active on the next model request. Nothing is
  searched or fetched by `web_enable` itself. Enabling tools mid-conversation can
  cost one prompt-cache miss. A resumed or warm session keeps the tool selection it
  recorded, so start a new session to use web tools there; after an upgrade, restart
  Pi (or `/reload`) to pick up the changed file. Dynamic activation needs Pi 0.86.0
  or newer (Pi is pinned to 1.9.1); an older Pi keeps every web tool available.
  A local `toolActivation` value is replaced on the next sync, like other managed
  top-level keys; changing the default is a repository change.
- Local engram-memory: project recall/checkpoints and pi-memory CLI.
- Local loomatic-core `rex-status.ts`: adds Pi's background waits to its OSC 7501 Program Status in Rex
  (TUI mode with a TTY stdout when `REX_BLOCK` is set or `PI_PROGRAM_STATUS=1`; off when
  `PI_PROGRAM_STATUS=0` or in RPC/JSON/print modes). Pi's built-in `ProgramStatusReporter` owns
  the root record (`working`, `blocked`, `done`, `error`, `idle`); rex-status.ts writes no root
  record and no tool activity. It reports armed `lane_wait` and `job_wait` waits
  (`mux:lane-wait` events from the same package's `index.ts`) as child records (`id=lane-...`,
  `id=lane-job-<name>`, `title`) that stay visible across turns, and clears them when the wait
  ends, on a new session and on shutdown. Zero model tools, commands or prompt context
  (`scripts/test_pi_rex_status.mjs`).
- Local GPU kits `pi-colab` (`/colab`, `/candor`), `pi-vast` (`/vast`) and `pi-azure`
  (`/azure`), with their shared job runner `pi-gpu-common` ([GPU kit jobs](#gpu-kit-jobs)): listed in
  `settings.json` but inactive (no extensions loaded) until their opt-in component is installed
  ([Colab](colab-llm.md), [Vast](vast-llm.md), [Azure](azure-llm.md)).

### GPU kit jobs

`/colab`, `/vast` and `/azure` run their long launcher commands (a VM start, a model load, a bench, Azure's
`down`) through `pi-gpu-common/gpu-job.ts` as a [`mux-job`](mux.md#mux-job) (Rex window or Herdr tab
`job-<name>`), so a job survives closing Pi and the terminal:

- **Name:** one per kit, `vast-llm`, `azure-llm` and `colab-<session>` (`colab-llm` by default; a session that
  is not a valid job name becomes `colab-<12 hex of its SHA-256>`). mux-job refuses a second run of a name that
  still runs, and the kit's own record refuses one more (no two concurrent operations).
- **Backend:** the one `mux backend --json` names (the session, `MUX_BACKEND`, else `~/.config/mux/config.toml`).
  With none, the kit refuses with `mux backend set rex|herdr` and starts nothing: there is no fallback to another
  runner or to a bare background process. The record keeps the backend, and every later `status` or `stop`
  passes it as `MUX_BACKEND`, so a job started in Rex is still found from a Herdr pane or a plain terminal.
- **Records:** the kit's state directory keeps the record (`job.json`, Colab `job-<session>.json`: run ID,
  mux-job name, backend, arguments, served model) and the launcher's output (`job.log`, Colab
  `job-<session>.log`) ending with `[<launcher>] exit <rc>`; mux-job keeps its own record, log and result under
  `${XDG_STATE_HOME:-~/.local/state}/mux-job/<backend>/`. The launcher writes only to the kit log (a process it
  leaves behind, the SSH proxy, holds that file, so the job still ends with the launcher); the job's shell copies
  that log to the window live (and so to mux-job's log) from a follower it stops and reaps before it exits.
- **Following:** Pi's widget shows the kit log; a job ends at its exit marker, or when `mux-job status` (read
  every 5 s) reports it done, failed, stopped or gone (window closed by hand). A reopened Pi follows the recorded
  job but never switches the model on its own. Inspect from a terminal with `mux-job status <name>`,
  `mux-job log <name>` and the kit log; `/vast down`, `/azure down` and `/colab stop` (or `colab-llm stop`) run
  `mux-job stop <name>`, which ends the job's process group and closes its window.
- **Environment:** the job starts from `env -i` and sources an allowlisted snapshot of Pi's environment, so it
  never sees a stale terminal environment nor an unrelated exported secret. Pi writes the snapshot 0600 into
  `<kit state>/env/` (0700), named by the run ID; the job's shell sources it and removes it before the
  launcher starts (and on every exit of that shell), and Pi removes it when `mux-job run` fails, on stop and
  before the next run. Only its path appears in the mux-job command and record; nothing of it is printed.
  Every kit gets `PATH` (with `~/.local/bin` first), `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `TZ`,
  `LANG`, `LC_*`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME` and
  `PI_CODING_AGENT_DIR`; each kit adds its own (Vast: `VAST_LLM_*`; Azure: `AZURE_LLM_*`, `AZURE_CONFIG_DIR`;
  Colab: `COLAB_LLM_*`, `COLAB_BIN`, `GPU_UTIL`, `VLLM_VERSION`, `LLM_CATALOG`, the run's
  `COLAB_LLM_CANCEL_FILE`, and `HF_TOKEN` only with `COLAB_LLM_USE_HF_TOKEN=1`). Vast's key stays in
  `~/.config/vastai/vast_api_key` and Azure's login in az's own store: neither is in the environment. SSH agent,
  proxy and API-key variables are not passed; a kit that needs another one names it in its `index.ts`.
- **Leftovers:** the launcher's output goes to the kit log, not to mux-job's pipe, so what it leaves behind (the
  SSH tunnel and its proxy, Colab's idle watch) outlives the job and its window; `mux-job stop` ends the whole
  process group, which the stop commands follow with the launcher's own `stop`/`down`.

Local packages load from ~/.pi/agent/packages; no private registry is needed. A local package
with a `package-lock.json` gets its dependencies from npm through that lockfile (pi-render).
Local packages share one npm scope, are marked `private` in `package.json` and are never published.
skills/selection.toml selects the method skills every harness installs from the shared skills/ tree, as exact
files (discord, browser-debug, semgrep and api-probes only where their component is installed; provenance in pi/PROVENANCE.md). Root sessions load native instructions/
extensions and explicit skills, not a typed profile or inherited conversation.
Railway stays project-scoped; service resources live in pi/project-resources.

/review uses a fresh read-only root in a Rex or Herdr lane and complete evidence; /plan is read-only;
/handoff writes resumability only on request. The shared finish-pr skill
(/skill:finish-pr) is a user-invoked finalization workflow, never model-invoked
and not standing merge authority. A requested second opinion
uses bounded read-only root sessions with explicit harness/model choices
([orchestration](orchestration.md)); the former council skill is retired.

## Models, context and memory

No xhigh/max or automatic model/provider fallback. GPT-6 Luna/high (`openai-codex`)
remains available for explicit root selection or requested comparisons, not
autonomous consultation. Optional OpenRouter entries are selectable, not a delegation roster;
matching labels prove neither billing nor behavior and missing pricing is not free.
Pi auth remains independent of Claude Code's subscription.

Nonempty OPENROUTER_API_KEY/ANTHROPIC_API_KEY/ZAI_API_KEY in the
user's local shell secrets can sync only those provider credentials privately; blank/replace-me
values are ignored and secrets are not logged. Keep ~/.config/zsh/secrets.zsh mode 0600.

A provider of your own (another endpoint, or the same OpenRouter endpoint under a second key) is
machine-local: add it to `~/.pi/agent/models.json` with `"apiKey": "$YOUR_VARIABLE"` (Pi reads that
variable at request time; export it in secrets.zsh and list its name in
`~/.config/zsh/secrets.names.local`), and its `<provider>/<model>` entries to `enabledModels` and
`modelThinkingLevels` in `~/.pi/agent/settings.json`. Sync keeps all three, never syncs that key and
never removes a provider; only a model listed in pi/retired-settings.toml goes, and only while its
entry still equals a table the baseline once shipped. Choose it explicitly, never as a fallback.
A resumed session retains its native model/provider until explicitly changed.

Local and rented servers are opt-in components that add only their own provider to models.json:
`colab`, `vast` and `azure`. None of them becomes a default.

Use Pi's native compaction (default reserveTokens 16384, keepRecentTokens 20000),
/compact when requested, and local modelOverrides only deliberately. Engram is active per Git repository with opt-out:
see [Engram](pi-engram-memory.md). Memory is prior context, never authority.

## Notifications and services

Herdr and Rex own in-app notifications, so they also reach SSH sessions. A root
Pi's questions can also go to ntfy: the `loomatic-core` package's `root-notify.ts`
hands each `ask_user_question` call to the mux component's notifier, off until
`mux notify on` and never in a lane ([root notifier](notify.md)).

Herdr's own agent-state extension (~/.pi/agent/extensions/herdr-agent-state.ts,
native session restore on Herdr) is installed by the `herdr` component when it is
missing or outdated (`herdr integration install pi`; `LOOMATIC_HERDR_AGENT_SETUP=0`
skips it); `herdr integration status` reports it. It reports only the state; the `loomatic-core` package's `herdr-status.ts` adds what
Pi is doing ("Running git status", allowlisted: never arguments) and the lane and job
waits it runs, as the `$activity` token of Pi's row in Herdr's sidebar
([parity](mux.md#parity-between-rex-and-herdr)); `PI_HERDR_STATUS=0` turns it off.
The same package's `blocked.ts` forwards Pi's open dialogs to Herdr as
`herdr:blocked`, so a Pi lane waiting on a dialog reads `blocked`, not `idle`.

As a coordinator, Pi keeps a lane wait running across turns with the `lane_wait`
tool of the local `loomatic-core` package (a wrapper around `~/.local/bin/lane`, the neutral launcher, else
`herdr-lane`; `prompt` to send), which wakes it with a follow-up
message when the lane settles ([waking the coordinator](orchestration.md)).
Every Pi session, delegated lanes included, waits on its own long jobs with the
same package's `job_wait` tool: start the job with `mux-job run <name> -- <command>`
(an unfocused Rex window or Herdr tab, [mux-job](mux.md#mux-job)), then call
`job_wait {"jobs": ["<name>"]}`. It returns at once and does not end the turn;
each job's outcome (its result file, or the timeout) arrives as a steer while Pi
works, or starts a turn when Pi is idle. Plan long commands as jobs. Esc (and Alt+Up)
clears Pi's queue, custom messages included: a `lane_wait` or `job_wait` wake
queued then is lost (Pi 1.8.0 to 1.9.1), so the package re-sends any wake not yet in the
conversation when the agent settles. Steering is Enter (soft steer) and Esc, then
Enter (stop and redirect), as in the other harnesses
([steering](orchestration.md#steering-a-busy-harness)).

A foreground `bash` call that runs longer than expected can be moved to the
background with Ctrl+B (`background.ts`, same package): the call returns at once with
the output so far, so the turn goes on and a queued or new message is handled right
away, while the command keeps running; its exit code, last 20 lines and log path
(`~/.local/state/pi-bg/`, pruned after 7 days) arrive later as a steer. The package
registers Pi's own `bash` again (`createBashToolDefinition` with wrapped local shell
operations: same prompt text, results and renderer, so no new tool and no system prompt
change). Ctrl+B is taken only while a `bash` call runs; otherwise it stays the editor's
cursor left, with no keybinding change. A detached command lives inside Pi: the model's
`timeout` no longer bounds it, Esc does not stop it, and `/jobs` stop or the end of the
session does. Use `mux-job` for anything that must outlive Pi. A line above the editor
lists running jobs (these and this pane's or lane's `mux-job` jobs) while there are any;
`/jobs` shows a job's last lines, focuses a `mux-job` job's own pane (its Rex block or
Herdr tab), or stops a job
(`/jobs tail|focus|stop <name>`). `scripts/test_pi_background.mjs` tests it on a stub SDK;
`scripts/check_pi_background.mjs` (a Pi runtime check) runs it on the pinned Pi's real `bash`.

As a lane, the same package's `lane-authority.ts` blocks `bash` calls the lane
was not granted (gh pr merge, forge-task ready/finish, mirror pushes,
production kube contexts) through the mux component's guard
(`~/.local/lib/mux/lane_authority.py`, on the interpreter the bootstrap recorded,
`~/.local/lib/loomatic/python3`)
([lane authority](orchestration.md#lane-authority)); in every session, a coordinator
included, it blocks a backgrounding `&` with guidance to use `mux-job`, `mux-service` and
`job_wait`; outside a lane that is the only rule. Inside a lane an unusable
interpreter, a missing guard, a spawn error, a crash or non-zero exit, a timeout
or an unreadable answer blocks the call with the cause and the fix
([principle 6](principles.md#6-fail-closed-where-a-mistake-is-expensive)); a
coordinator is let through in each case. The root notifier
(`root-notify.ts`) runs on the same recorded interpreter, and sends nothing
without it.

In every session the package's `foreground-advice.ts` (issue #75) advises,
never blocks: a `bash` call whose command holds one of the candidate words of
the Claude Code and Codex hooks starts the mux component's classifier
(`~/.local/lib/mux/foreground_advice.py pi`, on the recorded interpreter, else
`python3`) asynchronously, while the command runs. When the command starts
Docker, another machine, an install, a test suite or a network fetch without a
timeout, the call's `tool_result` gets one appended text block telling the
model to run it with `mux-job run` and the `job_wait` tool; the original blocks
and `details` are kept. A missing script, a crash, a non-zero exit or a
classifier past 5 s append nothing; a blocked or aborted call (no
`tool_result`) drops its entry on `tool_execution_end`.

Use task-owned Rex or Herdr panes with explicit IDs and --no-focus; no nested
tmux. Shared project service sessions remain shared, not task-owned.
Record owned process/pane/window IDs, verify release and report scoped stop
commands for leftovers. Never stop/restart Rex or Herdr or kill shared processes for
ordinary cleanup. CLI tools remain ordinary shell commands; safe-run is optional
containment, not a child sandbox.

`safe-run [options] -- COMMAND` (`~/.local/bin/safe-run`, `--help` for options)
contains writes and network, not reads: it is not a confidentiality boundary.
Without `--network` the command has no network. It may write only to the
`--rw` directories (default `$PWD`), the run's private directory, exported as
`TMPDIR` (and `HOME` with `--temp-home`) and removed afterwards, and `/tmp`:
on Linux (bwrap) a private, empty tmpfs; on macOS (Seatbelt) the shared system
`/tmp`, kept writable on purpose because Seatbelt cannot remap a path and
`lane-heavy`'s (and `herdr-heavy`'s) slot directory `/tmp/herdr-heavy-<uid>` and tools that hard-code
`/tmp` need it. Unless `--trust-home`, it masks (no read, no write) each of
these that exists: `~/.ssh`, `~/.gnupg`, `~/Library/Keychains`, `~/.aws`,
`~/.netrc`, `~/.config/gh`, `~/.config/glab-cli`, `~/.config/zsh/secrets.zsh`,
`~/.kube`, `~/.azure`, `~/.docker/config.json`, `~/.pi/agent/auth.json`,
`~/.codex/auth.json`, `~/.claude/.credentials.json` and `~/.claude.json`; the
deny is per path, so a hardlink elsewhere stays readable.

Colab adoption never copies credentials/logs and adds no model tool or implicit job allocation.

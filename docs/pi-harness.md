# Pi root harness runbook

Pi is a default macOS/Linux component. The shipped root default is the author's choice (the
[README's default models](../README.md#default-models), set in `dotfiles/pi/.pi/agent/settings.json`), on the Google
AI Ultra plan (`google-ai-ultra`, a Pi subscription provider: the user signs in with `/login google-ai-ultra`,
again every 7 days; no key is synced, and `installer/checks/check_pi_runtime.mjs` names a missing login); change it there, and
explicit model/provider choices remain user-owned. The picker (`enabledModels`) offers
Google AI Ultra Gemini 4 Neon, Hydrogen and Carbon, GPT-6 Luna through `openai-codex` (the ChatGPT plan's Codex
service), Anthropic Claude Fable 5.1, Haiku 5.5, Opus 5.5, Opus 5.6 and Sonnet 5.6 (Sonnet 5.6 replaces 5.5; owner
decision 2026-12-22), OpenRouter DeepSeek V4.1 Flash, GPT-6.2 Sol, Claude Opus 5.5, Claude Haiku 5.5, Gemini 4 Neon and
Gemini 3.8 Flash. The entries the picker dropped (Sol 6.1, Astra, GPT-5.6 Terra, Claude Opus 5, Sonnet 5, Sonnet 5.5 and
Fable 5, OpenRouter MiMo V2.6 Flash and Qwen3 Coder Next, the `openai` sign-in GPT-6 Luna and the
Z.ai GLM 5.3 models) are removed by hand where an earlier sync left them ([cleanup.md](cleanup.md)). Pi now has **no native
subagent system**. All useful delegation, same or different harness, uses separate
root CLI sessions through [Rex or Herdr orchestration](orchestration.md).

## Install, sync and verification

```sh
installer/sync install --yes --packages pi,agent-shell,mux,herdr,orchestration   # wt with pi's package lists
installer/sync install --yes --packages pi,orchestration --skip-dependency-install
go test ./tools/installer/internal/app -run 'Pi|Orchestration|Engram'  # the installer's (Go env: AGENTS.md)
go test -count=1 -run 'TestLocalPackages|TestNoRegistry|TestRenderDependencies|TestCoreRegisters|TestGPUKits|TestNativeDelegation|TestMemoryIsSkillOnly' ./tests/repo
go test ./tools/engram/...  # loomem, the memory CLI and its hook (Go env: AGENTS.md)
go test ./tools/helpers/internal/browsersession  # the browser-debug session helper (Go env: AGENTS.md)
installer/sync check check_agent_shell_tools.py
node pi-packages/pi-loomatic-core/test/test_pi_rex_status.mjs  # one of the pi-packages/*/test/*.mjs package tests
node installer/checks/check_pi_runtime.mjs
node installer/checks/check_pi_packages.mjs
node installer/checks/check_pi_engram_extension.mjs
node installer/checks/check_pi_render.mjs
node installer/checks/check_pi_background.mjs
```

Runtime checks are offline, no paid inference. An explicit install puts in exactly Pi 1.12.0 from the package lists
(#171, F6/F7): `installer/mise.toml`'s `npm:@earendil-works/pi-coding-agent` key, its whole npm graph locked in an aube
sidecar beside `installer/mise.lock` (resolved with `minimum_release_age` 2026-12-26, the former `npm --before`), with
mise's Node 26.15.1 (the `node` key, nodejs.org's archive checked against the lock's sha256) installed first. On macOS
and Linux alike `~/.local/bin/pi` is a managed shim that runs Pi's `cli.js` on that Node's resolved path
(`<mise data>/installs/node/26.15.1/bin/node`), never the `PATH`'s, a project's or nvm's Node and never through shell
startup, with `PI_SKIP_VERSION_CHECK=1` since Pi never updates itself here. A different `~/.local/bin/pi` (a hand-placed
copy, a former npm link) moves to the run's backup; an earlier managed shim (nvm's Node) is rewritten in place. A
Homebrew `pi-coding-agent` formula's `/opt/homebrew/bin/pi` stays installed and shadowed. `pi install` of the pinned
extensions and the local packages' `npm ci` run with that Node's npm first on `PATH`. Worktrunk 0.85.1, the agent toolbelt (the `agent-shell` component pi implies) and pinned npm packages. Transitive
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
the brief's Enter as a sign-in ([lane harness flags](orchestration.md#2-starting-a-lane)).
Run `/radius` to see it. A Pi bump checks for any new intro of this kind. The
system prompt also gains a `model` section naming the model each request goes to
(`You are powered by the model <name> (id: <id>, provider: <provider>).`), following
model switches; Pi has no setting to drop it. No new network host or telemetry.

Pi 1.10.0 changes (checked against 1.9.1's package on 2026-12-21): the Pi to Radius intro is
switched off in the code, so it plays neither on startup nor through `/radius`; the managed
`radiusIntroShown: true` stays, harmless, in case a later Pi turns it back on, and no new intro
of this kind appears. Extensions gain `pi.registerPendingNamespace()` and
`pi.getPendingNamespaces()`, and codemode's `reachesTools` now returns no tools (its scripts wait
for pending namespaces instead): no local package and no pinned extension registers tools from a
`tool_call` handler or reads `reachesTools`, so none is affected. The system prompt's `model`
section now follows a model switch for extensions too (`before_agent_start`,
`getSystemPromptOptions()`). The bash tool, the theme, the editor, pi-agent-core and
`ProgramStatusReporter` are unchanged. No new network host or telemetry.

Pi 1.11.0 changes (checked against 1.10.0's package on 2026-12-22): Claude Opus 5.6 and Sonnet 5.6
on the `anthropic` provider. With the Radius provider, Pi starts on the model Radius recommends only
without a session or saved model; the managed `defaultProvider` and `defaultModel` are a saved
preference, so they still win, and the footer marks Radius usage `(sub)` or `(payg)`. Extensions
gain `ToolDefinition.directCallError` and providers `getDefaultModelId`; `@` file completion
inserts plain paths and file tools keep a leading `@`. The bash tool looks its shell up once and
keeps it. The theme, Esc's queue clearing and `ProgramStatusReporter` are unchanged. No new
network host.

Pi 1.12.0 changes (checked against 1.11.0's package on 2026-12-26): fixes only. The bash tool counts
a shell's run time and its timeout from when `spawn()` returns, so slow setup no longer adds to them,
and `semver` moves to 7.8.6 (a ReDoS fix). The Radius MCP prompt and the Google AI Ultra sign-in
errors are reworded. The extension API's types, pi-tui (key parser included), pi-agent-core and
`ProgramStatusReporter` are unchanged. No new network host.

## Managed surface

Bootstrap copies an exact whitelist of instructions, prompts, skills, local
package sources, the managed themes and ~/.local/bin helpers, merging settings/models while preserving
auth, trust, sessions, other theme files, unrelated packages, skills and runtime state.
Conflicts go to the run's directory under ~/.local/state/loomatic/backups/, which a failed install keeps (nothing
is rolled back). Package installation/cache changes are external effects.
Sync never removes a formerly managed file or a settings entry the baseline dropped (a settings.json key, a model no
longer selectable, a skill exclusion, a package entry, a web-search.json key, a models.json model): each is removed by
hand, listed with its command in [cleanup.md](cleanup.md)
([Retiring managed files](repository-map.md#retiring-managed-files)). Existing
Pi roots must `/reload` or restart to unload already-running JavaScript; file
removal does not unload an extension.

Theme: bootstrap installs `~/.pi/agent/themes/merino-dark.json` and `claude-dark-teal.json`, and the settings
merge selects `merino-dark` (`"theme": "merino-dark"`, a managed key like `defaultModel`, so a local choice such as
`dracula` is replaced on the next sync; other files in `~/.pi/agent/themes/` stay). `merino-dark` is Rex's Merino
Dark (owner decision, 2026-12-21: the terminal programs follow Rex's theme, [rex.md](rex.md)): `#e6edf3` text,
`#8b949e` secondary text, `#161b22` user messages and pending tools, diff rows `#12261e`/`#301b1e`, the blue
`#58a6ff` accent, and code colours one hue per role as in Neovim (purple keywords, green strings, blue functions,
yellow types, orange numbers); thinking levels go grey (off, minimal), light blue, blue, purple (high, the
default), red and orange (max). `claude-dark-teal`, still
available with `/theme`, follows Claude Code's default dark
theme (palette read from the Claude Code binary): white text, `#999999` secondary text, `#888888` borders,
`#373737` user messages, Claude's success/error/warning, diff rows (`#225C2B`/`#7A2936`), lavender inline code
and links, its Monokai Extended code colours and its pink bash-mode border. The one deliberate change is the
accent: teal `#2DD4BF` wherever Claude Code uses its orange brand colour (accent, highlighted borders, the
prompt glyph, selected items), so Pi stays recognizable beside Claude Code. Thinking levels go grey (off,
minimal), lavender, blue, violet (high, the default), rose and orange (max). `/theme` still switches for a
session; to keep another theme, drop `theme` from the managed baseline (`dotfiles/pi/.pi/agent/settings.json`) rather
than editing the installed file: the install then leaves the installed `theme` as it is.

Clipboard: on Linux, inside a Rex or Herdr terminal (`REX_BLOCK` or `HERDR_ENV`),
`env.zsh` exports `PI_CLIPBOARD_OSC52=1` (a value already set wins), so Pi copies
through OSC 52 to the terminal you are looking at. Without it Pi sends OSC 52 only
over SSH, and a Rex or Herdr server running in the Linux desktop session would make
it ask for `wl-copy` and the Linux machine's clipboard instead. macOS uses the native
clipboard as before.

## Active packages and skills

- pi-worktrunk 0.13.2: worktrunk tool (off in [lanes](#the-tools-of-a-lane)) and /wt placement. Because
  `pi-worktrunk` appends a display-only `custom_message` (`customType: "pi-worktrunk"`, `content: ""`) on session moves
  that `google-ai-ultra` (`google-interactions`) rejects with HTTP 400 (`Missing text in content of
  type text.`), `loomatic-core`'s `sanitize-context.ts` strips empty `text` blocks from `custom`
  and `user` messages on Pi's `context` hook while keeping the TUI transition card intact
  (`pi-packages/pi-loomatic-core/test/test_pi_sanitize_context.mjs`).
- rpiv-ask-user-question 2.16.0: native root question tool ([off in most lanes](#the-tools-of-a-lane)). Its
  prompt text is managed: sync merges `dotfiles/pi/.config/rpiv-ask-user-question/config.json` into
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
  `pi-packages/pi-render/test/test_pi_render.mjs`). The managed `settings.json` sets `"showHardwareCursor": true`, so Pi
  shows the terminal's own (blinking) cursor instead of a reverse-video cell. Its Shiki
  4.6.0 dependencies come from its `package-lock.json`: the pi component runs Pi's Node `npm ci
  --omit=dev --omit=peer --ignore-scripts --before <components.pi.npm_before>` in
  ~/.pi/agent/packages/pi-render when the lockfile or cutoff changes; with
  `--skip-dependency-install` that step is skipped and reported, and rows draw plain text.
  `installer/checks/check_pi_render.mjs` (installed runtime) checks real highlighting.
- pi-web-access 0.49.0: `web_search`, `fetch_content` (Readability, PDFs, GitHub
  repos cloned per session) and `get_search_content`. Managed defaults merged into
  ~/.pi/agent/web-search.json: search routed to Keenable (its keyless public endpoint), then DuckDuckGo
  when Keenable fails or returns nothing (`searchRouting`; both the only allowed providers, no top-level
  `provider`, which a sync removes since routing needs none). DuckDuckGo alone failed: its bot check answers
  pi-web-access's fixed User-Agent (0.48.0 and 0.49.0 alike, checked 2026-12-21). Keenable is a third party:
  the query (and any objective, domain or date filter) goes to `api.keenable.ai/v1/search/public`, which logs
  requests under its default data policy and limits each IP (1,000 requests an hour): keep secrets and sensitive
  internal data out of search queries. A local `keenableApiKey` (or `KEENABLE_API_KEY`) in web-search.json uses
  the authenticated endpoint with higher limits; past the limit search falls back to DuckDuckGo. No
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
  or newer (Pi is pinned to 1.12.0); an older Pi keeps every web tool available.
  A local `toolActivation` value is replaced on the next sync, like other managed
  top-level keys; changing the default is a repository change.
- Local engram-memory: project recall/checkpoints over the shared `loomem` CLI (the `engram-memory` component).
- Local loomatic-core `rex-status.ts`: adds Pi's background waits to its OSC 7501 Program Status in Rex
  (TUI mode with a TTY stdout when `REX_BLOCK` is set or `PI_PROGRAM_STATUS=1`; off when
  `PI_PROGRAM_STATUS=0` or in RPC/JSON/print modes). Pi's built-in `ProgramStatusReporter` owns
  the root record (`working`, `blocked`, `done`, `error`, `idle`); rex-status.ts writes no root
  record and no tool activity. It reports armed `lane_wait` and `job_wait` waits
  (`mux:lane-wait` events from the same package's `index.ts`) as child records (`id=lane-...`,
  `id=lane-job-<name>`, `title`) that stay visible across turns, and clears them when the wait
  ends, on a new session and on shutdown. Zero model tools, commands or prompt context
  (`pi-packages/pi-loomatic-core/test/test_pi_rex_status.mjs`).
- Local GPU kits in one package, `pi-gpu`: one command, `/gpu <provider>` (`/gpu colab` and Colab's `/candor`,
  `/gpu vast`, `/gpu azure`), with its job runner `gpu-job.ts` ([GPU kit jobs](#gpu-kit-jobs)): listed in
  `settings.json` but inactive (`"extensions": []`) until a kit's opt-in component is installed, which adds the one
  extension (`index.ts`) to the entry's filter (dropping the per-kit `colab/index.ts`, `vast/index.ts` and
  `azure/index.ts` of before #227); a Pi sync keeps the filter. `/gpu` offers only the providers whose kits are
  installed (a one-kit home offers exactly its own), and holds no provider logic: it runs what the kits' provider
  interface (`~/.local/bin/loomgpu provider`, #334, which every kit component builds) plans, its billing guards included
  ([Colab](colab-llm.md), [Vast](vast-llm.md), [Azure](azure-llm.md)).
- Local `pi-agy-acp` (#648): the provider `agy-acp`, Pi driving Antigravity through `agy acp --stdio` on agy's
  own login, a private `--gemini-dir` and Loomatic's guards; it registers the models a start names (`--model
  agy-acp/<agy model id>`) and starts nothing until such a model takes a turn ([pi-agy-acp](pi-agy-acp.md)).

### GPU kit jobs

`/gpu colab`, `/gpu vast` and `/gpu azure` run their long launcher commands (a VM start, a model load, a bench, Azure's
`down`) through pi-gpu's `gpu-job.ts` as a [`loomux-job`](loomux.md#loomux-job) (Rex window or Herdr tab
`job-<name>`), so a job survives closing Pi and the terminal:

- **Name:** one per kit, `vast-llm`, `azure-llm` and `colab-<session>` (`colab-llm` by default; a session that
  is not a valid job name becomes `colab-<12 hex of its SHA-256>`). loomux-job refuses a second run of a name that
  still runs, and the kit's own record refuses one more (no two concurrent operations).
- **Backend:** the one `loomux backend --json` names (the session, `LOOMUX_BACKEND`, else `~/.config/loomux/config.toml`).
  With none, the kit refuses with `loomux backend set rex|herdr` and starts nothing: there is no fallback to another
  runner or to a bare background process. The record keeps the backend, and every later `status` or `stop`
  passes it as `LOOMUX_BACKEND`, so a job started in Rex is still found from a Herdr pane or a plain terminal.
- **Records:** the kit's state directory keeps the record (`job.json`, Colab `job-<session>.json`: run ID,
  loomux-job name, backend, arguments, served model) and the launcher's output (`job.log`, Colab
  `job-<session>.log`) ending with `[<launcher>] exit <rc>`; loomux-job keeps its own record, log and result under
  `${XDG_STATE_HOME:-~/.local/state}/loomux-job/<backend>/`. The launcher writes only to the kit log (a process it
  leaves behind, the SSH proxy, holds that file, so the job still ends with the launcher); the job's shell copies
  that log to the window live (and so to loomux-job's log) from a follower it stops and reaps before it exits.
- **Following:** Pi's widget shows the kit log; a job ends at its exit marker, or when `loomux-job status` (read
  every 5 s) reports it done, failed, stopped or gone (window closed by hand). A reopened Pi follows the recorded
  job but never switches the model on its own. Inspect from a terminal with `loomux-job status <name>`,
  `loomux-job log <name>` and the kit log; `/gpu vast down`, `/gpu azure down` and `/gpu colab stop` (or `colab-llm stop`) run
  `loomux-job stop <name>`, which ends the job's process tree and closes its window.
- **Environment:** the job starts from `env -i` and sources an allowlisted snapshot of Pi's environment, so it
  never sees a stale terminal environment nor an unrelated exported secret. Pi writes the snapshot 0600 into
  `<kit state>/env/` (0700), named by the run ID; the job's shell sources it and removes it before the
  launcher starts (and on every exit of that shell), and Pi removes it when `loomux-job run` fails, on stop and
  before the next run. Only its path appears in the loomux-job command and record; nothing of it is printed.
  Every kit gets `PATH` (with `~/.local/bin` first), `HOME`, `USER`, `LOGNAME`, `SHELL`, `TMPDIR`, `TZ`,
  `LANG`, `LC_*`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME` and
  `PI_CODING_AGENT_DIR`; each kit adds its own (Vast: `VAST_LLM_*`; Azure: `AZURE_LLM_*`, `AZURE_CONFIG_DIR`;
  Colab: `COLAB_LLM_*`, `COLAB_BIN`, `GPU_UTIL`, `VLLM_VERSION`, `LLM_CATALOG`, the run's
  `COLAB_LLM_CANCEL_FILE`, and `HF_TOKEN` only with `COLAB_LLM_USE_HF_TOKEN=1`). Vast's key stays in
  `~/.config/vastai/vast_api_key` and Azure's login in az's own store: neither is in the environment. SSH agent,
  proxy and API-key variables are not passed; a kit that needs another one names it in its `index.ts`.
- **Leftovers:** the launcher's output goes to the kit log, not to loomux-job's pipe, so what it leaves behind (the
  SSH tunnel and its proxy, Colab's idle watch) outlives the job and its window; `loomux-job stop` ends the job's
  whole process tree, but not what the launcher left detached (adopted by init or launchd), which the stop commands
  follow with the launcher's own `stop`/`down`.

Local packages load from ~/.pi/agent/packages; no private registry is needed. A local package
with a `package-lock.json` gets its dependencies from npm through that lockfile (pi-render).
Local packages share one npm scope, are marked `private` in `package.json` and are never published.
skills/selection.toml selects the method skills every harness installs from the shared skills/ tree, as exact
files (discord, browser-debug, semgrep and api-probes only where their component is installed; provenance in skills/PROVENANCE.md). Root sessions load native instructions/
extensions and explicit skills, not a typed profile or inherited conversation.
Railway stays project-scoped; service resources live in skills/project-resources.

/review uses a fresh read-only root in a Rex or Herdr lane and complete evidence; /plan is read-only;
/handoff writes resumability only on request. The shared finish-pr skill
(/skill:finish-pr) is a user-invoked finalization workflow, never model-invoked
and not standing merge authority. A requested second opinion
uses bounded read-only root sessions with explicit harness/model choices
([orchestration](orchestration.md)); the former council skill is retired.

## Models, context and memory

No xhigh/max or automatic model/provider fallback. GPT-6 Luna/high (`openai-codex`)
remains available for explicit root selection or requested comparisons, not
autonomous consultation. More OpenAI subscription accounts run on Pi through the routing table (#644): an alias of
`openai-codex` per extra account (`[billing.pi_aliases]`, e.g. `openai-codex-alt`), and Pi's own `openai` on its
"Sign in with ChatGPT" sign-in (`[billing] pi_oauth_subscriptions = ["openai"]`; its API key stays metered).
pi-loomatic-core's `pi-aliases.ts` registers the aliases in a root session (read from `lane route --pi-aliases`) and
holds a lane on such a route to its admitted provider alone, model and effort, OAuth only (`lane start` unsets
`OPENAI_API_KEY` before Pi starts on the openai route); the sign-ins are `/login openai-codex-alt` and
`/login openai` ("Sign in with ChatGPT"), once per host, in an interactive Pi session (over SSH, the manual or device
path). Rules, the rollout order and the rollback: [orchestration.md](orchestration.md#more-openai-subscriptions-on-pi-644).
On every Pi pin bump `installer/checks/check_pi_runtime.mjs` runs the offline alias probe
(`installer/checks/pi_aliases_probe.mjs`: the extension through Pi's loader, two-turn tool-call id pairing at the
built-in transport); the live two-turn check on an alias, after the owner's sign-in, stays a manual step
(`pi-packages/pi-loomatic-core/test/test_pi_aliases.mjs` tests the extension on a fake transport). Optional OpenRouter entries are selectable, not a delegation roster;
matching labels prove neither billing nor behavior and missing pricing is not free.
Pi auth remains independent of Claude Code's subscription.

Nonempty OPENROUTER_API_KEY/ANTHROPIC_API_KEY/ZAI_API_KEY in the
user's local shell secrets can sync only those provider credentials privately; blank/replace-me
values are ignored and secrets are not logged. Keep ~/.config/zsh/secrets.zsh mode 0600.

A provider of your own (another endpoint, or the same OpenRouter endpoint under a second key) is
machine-local: add it to `~/.pi/agent/models.json` with `"apiKey": "$YOUR_VARIABLE"` (Pi reads that
variable at request time; export it in secrets.zsh), and its `<provider>/<model>` entries to `enabledModels` and
`modelThinkingLevels` in `~/.pi/agent/settings.json`. Sync keeps all three, never syncs that key and
never removes a provider or a model. Choose it explicitly, never as a fallback.
A resumed session retains its native model/provider until explicitly changed.

Local and rented servers are opt-in components that add only their own provider to models.json:
`colab`, `vast` and `azure`. None of them becomes a default.

Use Pi's native compaction (default reserveTokens 16384, keepRecentTokens 20000),
/compact when requested, and local modelOverrides only deliberately. Engram is active per Git repository with opt-out:
see [Engram](pi-engram-memory.md). Memory is prior context, never authority.

## Notifications and services

Herdr and Rex own in-app notifications, so they also reach SSH sessions. A root
Pi's questions can also go to ntfy: the `loomatic-core` package's `root-notify.ts`
hands each `ask_user_question` call to the mux component's notifier (`loomux --as=loomux-notify`), off until
`loomux notify on` and never in a lane, except an owner-facing coordinator lane or an advisor lane ([root notifier](notify.md)).

Herdr's own agent-state extension (~/.pi/agent/extensions/herdr-agent-state.ts,
native session restore on Herdr) is installed by the `herdr` component when it is
missing or outdated (`herdr integration install pi`; `LOOMATIC_HERDR_AGENT_SETUP=0`
skips it); `herdr integration status` reports it. It reports only the state; the `loomatic-core` package's `herdr-status.ts` adds what
Pi is doing ("Running git status", allowlisted: never arguments) and the lane and job
waits it runs, as the `$activity` token of Pi's row in Herdr's sidebar
([parity](loomux.md#parity-between-rex-and-herdr)); `PI_HERDR_STATUS=0` turns it off.
The same package's `blocked.ts` forwards Pi's open dialogs to Herdr as
`herdr:blocked`, so a Pi lane waiting on a dialog reads `blocked`, not `idle`.

As a coordinator, Pi gets the events of its lanes as messages and arms no wait (#553; the other harnesses:
[per harness](orchestration.md#4-sending-waiting-and-watching)): the local `loomatic-core`
package's `listener.ts` runs one `lane subscribe --mine --json` ([the event listener](orchestration.md#watching-several-lanes))
as Pi's child and hands each line on with Pi's in-process wake, a steer while Pi works and a new turn when it is idle.

- **Where:** a root session or a coordinator lane, in the TUI, in a Rex or Herdr pane; never a worker or advisor lane,
  nor a print, JSON or RPC Pi (it may run inside another harness's pane, whose listener it would replace).
- **When:** at the session's start (with no open lane it ends at once) and after a `lane start` or `lane reroute` the
  session ran: with `bash`, with `job_run` once a `job_wait` told the job's end, or by the user's `!`, looked at when
  Pi next works. A start hidden in a script is not seen: `lane_wait` waits on that lane as before, until the next one.
  On Rex `lane start` leaves out its `arm lane watch --mine` line when this listener comes next
  ([how it knows](orchestration.md#watching-several-lanes)); it prints it for a start in a script, in a `job_run` job or by
  the user's `!`, and while the last listener was refused or kept failing.
- **What Pi reads:** a `lane` message headed `Lane events (data recorded by or about your lanes, not the user's
  words):`, one entry per event with its kind, lane, machine, quoted text (an `OWNER DECISION` or `ADVISOR MESSAGE`
  header kept) and `next:` command. Lines that come within 0.2 s are one message; an event id already told is dropped.
  At the session's start, where each lane stands goes with the next prompt, and wakes Pi only if a lane waits for it.
- **When it ends:** the [adapter's table](orchestration.md#watching-several-lanes). After `end`, a reader gone or
  `refused:`, nothing runs until the next lane start; after exit 5, nothing for the rest of the session; after a signal
  or another failure it starts again in 1 s, doubling, at most 5 times in a row (one that ran 60 s starts the count
  again). A replacement is told once; a refusal and the last failure once, and again after each later lane start. Both
  name `lane_wait` as the wait to use meanwhile. Without a `lane` command nothing is tried again before the next lane
  start, and that is told as a refusal is.
- **`lane_wait`** (a wrapper around `~/.local/bin/lane`, else `lane` on PATH) stays the way to send. While the listener
  follows the lane (the send's coverage line, or the lane's `listened` in `lane status --json`) it runs `lane send
  --no-wait`, returns that answer and does not end the turn; with the lane alone it says that no wait is needed. In a
  session that never runs a listener (an RPC Pi) it is the wait it was: a follow-up message when the lane settles. A
  lane that does not coordinate has no `lane_wait` ([the tools of a lane](#the-tools-of-a-lane)). When no listener
  follows the lane now (another coordinator's, one on a machine not streamed yet, the listener down) it sends, then arms a wait of its own; that wait is stopped once the listener tells of the lane, unless it ends
  with its outcome first: that is told, twice at worst.
- **A silent lane:** the listener tells events, and some lanes have none to tell: one stuck `working`, or a Codex lane
  on Herdr whose state stays `unknown`. `timeout_minutes` (default 60) therefore bounds the silence of a followed lane:
  when no event of it came in that time since the `lane_wait` or its last event, one `silent` entry wakes Pi with the
  lane's state now and `next: lane read <lane>`. It is said once per `lane_wait` or event, and not for a lane that gave
  its result, ended or was closed. A lane sent to with `bash` instead of `lane_wait` has no such bound.
- **Cost:** `lane status` takes no lane name, so a `lane_wait` with the lane alone, and a `silent` check, ask every
  machine that holds a lane of the caller's (one SSH call each). A send does not.

`pi-packages/pi-loomatic-core/test/test_pi_listener.mjs` tests it on a stub SDK and a fake `lane`.
Every Pi session, delegated lanes included, waits on its own long jobs with the
same package's `job_wait` tool: start the job with `loomux-job run <name> -- <command>`
(an unfocused Rex window or Herdr tab, [loomux-job](loomux.md#loomux-job)), then call
`job_wait {"jobs": ["<name>"]}`. It returns at once and does not end the turn;
each job's outcome (its result file, or the timeout) arrives as a steer while Pi
works, or starts a turn when Pi is idle. Plan long commands as jobs. In a Rex or
Herdr pane (`REX_BLOCK`, or `HERDR_ENV=1`; refused elsewhere) the `job_run` tool
does both in one call, since Pi's model cannot background `bash` itself:
`job_run {"name": "<name>", "command": "<shell command>"}` runs
`loomux-job run <name> -- sh -c <command>` (an array `command` passes as argv
verbatim; `cwd` adds `--cwd`) from the session's directory and, unless `"wait": false`,
arms the same wait as `job_wait` (60 min), so a later `job_wait` on it changes nothing.
A failed `loomux-job run` (a name already running, say) is the tool's error, with no wait. Esc (and Alt+Up)
clears Pi's queue, custom messages included: a lane event, `lane_wait` or `job_wait` wake
queued then is lost (Pi 1.8.0 to 1.12.0), so the package re-sends any wake not yet in the
conversation when the agent settles. Steering is Enter (soft steer) and Esc, then
Enter (stop and redirect), as in the other harnesses
([steering](orchestration.md#steering-a-busy-harness)).

A foreground `bash` call or user `!` / `!!` command (`user_bash`) that runs longer than expected can be moved to
the background with **Ctrl+B** or **Ctrl+Enter** (`background.ts` + `background-ui.ts`, same package, #706): Ctrl+B
detaches immediately; Ctrl+Enter (in terminals reporting modified Enter via Kitty CSI-u or modifyOtherKeys, as in
Rex and Herdr; legacy terminals send plain Enter, where Ctrl+B still detaches) sends typed text first (awaiting
`editor.onSubmit` so the steer is queued without racing) then detaches, or detaches immediately on an empty editor
(both ignore Kitty key-release events). The
managed `settings.json` sets `"steeringMode": "all"` so multiple queued steers or background completions flush
together. Detached `bash` calls return at once with the output so far (`pi-render` draws a compact `Running in the
background (bg-N · /jobs)` row and shows a running elapsed/shortcut hint while in foreground), while the command
keeps running; a model `bash` job's exit code, last 20 lines and log path (`~/.local/state/pi-bg/`, pruned after 7
days) arrive later as a steer with compact expandable (`Ctrl+O`) message rendering for both `pi-bg` and `loomux-job`,
while detached user `!` commands record their outcome with `nextTurn` plus a notification (never starting an
unrequested turn) and `!!` commands only notify the user without entering model context. The package registers Pi's own `bash` again (`createBashToolDefinition`
with wrapped local shell operations: same prompt text and schema, so no new tool and no system prompt change).
Ctrl+B is taken only while a foreground bash call runs; otherwise it stays the editor's cursor left. Detached jobs
emit `mux:lane-wait` so Rex (`rex-status.ts`) and Herdr (`herdr-status.ts`) show them while Pi is idle. A detached
command lives inside Pi: the model's `timeout` no longer bounds it, Esc does not stop it, and `/jobs` stop or the
end/replacement of the session does. Use `loomux-job` for anything that must outlive Pi. A line above the editor
lists running jobs (these and this pane's or lane's `loomux-job` jobs) while there are any; `/jobs` opens a live
interactive overlay in TUI (durations, live tail, `f` focus pane, `k` stop, `r` refresh, `Esc` close), while
`/jobs tail|focus|stop <name>` and non-TUI fallback stay intact.
`pi-packages/pi-loomatic-core/test/test_pi_background.mjs` tests it on a stub SDK;
`installer/checks/check_pi_background.mjs` (a Pi runtime check) runs it on the pinned Pi's real `bash`.

The lane authority guard's `lane-authority.ts` is retired (#167;
[lane authority](orchestration.md#1-the-model)): an installed copy is removed by hand ([cleanup.md](cleanup.md)).
The root notifier (`root-notify.ts`) runs the loomux binary, and sends nothing without it (#311: never the former
Python notifier).

### The system prompt of a lane

In a delegated lane, loomatic-core's `lane-prompt.ts` (#690) sends Pi's system prompt without its `docs` section: the
pointers to Pi's own README, documentation and examples, for work on Pi itself. Dropping it changed no answer in the #648
probe and saves 546 (`openai-codex`) to 651 (Gemini) input tokens on a session's first request; later ones read most of
it from the cache. Everything else is Pi's: preamble, tools, rules, project context, skills, Engram, model and cwd.

- **Lanes only:** a root session, yours included, sends Pi's prompt unchanged. Every lane drops the section, an
  owner-facing lane and an advisor too; a lane that works on Pi itself finds the documentation in the installed package
  (`docs/`, `examples/`), or its brief names it.
- **Per request:** Pi's `context_with_system` hook edits the request's copy. The session file still records the whole
  prompt, so a session resumed outside a lane sends the section again. A `SYSTEM.md` cannot do this: a custom prompt
  replaces the preamble and drops tools, rules and docs together.
- **By name:** a Pi that renames the section would send it again. `installer/checks/check_pi_packages.mjs` runs the
  extension on the pinned Pi's real prompt and fails then; `pi-packages/pi-loomatic-core/test/test_pi_lane_prompt.mjs`
  tests it without Pi.

### The tools of a lane

A delegated Pi lane carries only the tools it needs (#642): `lane start` runs Pi with `--no-mcp` (no server connects, no MCP
tool: the MCP servers of your own Pi configuration are not loaded in a lane) and `--exclude-tools` (the tools below that
its class lacks). Root sessions are unchanged: a root keeps its servers and every tool.

| Tool | Offered in |
|---|---|
| `ask_user_question` | an owner-facing lane and an advisor; any other lane's questions go to its coordinator (`lane checkpoint --kind question`, or `RESULT: BLOCKED`) |
| `edit` | every lane but one of class `review` or `advise` (`write` and `bash` stay: this saves tokens, it is no write guard) |
| `lane_wait` | a coordinator lane |
| `worktrunk` | no lane: its worktree is given (`wt` stays a shell command, `/wt` a command of the user's) |

- **Whatever the load order:** Pi never registers an excluded tool, so no extension brings it back, not even
  `rpiv-ask-user-question`, which switches its own on before every run; `/reload` and `/new` keep the exclusion.
- **By name:** Pi ignores a name it does not know. `installer/checks/check_pi_runtime.mjs` fails when an installed package
  renames one of these tools.
- **Only from `lane start`** (a resume and a reroute included): a `pi` typed by hand in a lane's pane has every tool.
- **Saving** (Pi 1.12.0, the managed packages; tool schemas plus system prompt, without context files and skills, in
  bytes): a root 15,781; a writer, reader or plain lane 7,752 (-51%), a review lane 6,241 (-60%), an advisor 9,261
  (-41%), a coordinator lane 9,859 (-38%), an owner-facing one 12,879 (-18%). Measured before the docs section above was
  dropped: about 1.9 KB less in each lane since.

In a delegated lane, loomatic-core's `lane-guard.ts` (#478) hands each `bash` or `job_run` call that names git or holds an `&` to
the [lane guard](loomux.md#the-lane-guard) (`loomux --as=bg-guard pi`) and blocks it with the guard's reason: a
backgrounding `&`, or a destructive git form the lane's brief does not grant. It fails closed in a lane (no binary,
a guard that fails, times out or answers no `{"block": ...}`: blocked); a root session spawns nothing.
`pi-packages/pi-loomatic-core/test/test_pi_lane_guard.mjs` tests it.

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
`lane-heavy`'s slot directory `/tmp/lane-heavy-<uid>` and tools that hard-code
`/tmp` need it. Unless `--trust-home`, it masks (no read, no write) each of
these that exists: `~/.ssh`, `~/.gnupg`, `~/Library/Keychains`, `~/.aws`,
`~/.netrc`, `~/.config/gh`, `~/.config/glab-cli`, `~/.config/zsh/secrets.zsh`,
`~/.kube`, `~/.azure`, `~/.docker/config.json`, `~/.pi/agent/auth.json`,
`~/.codex/auth.json`, `~/.claude/.credentials.json` and `~/.claude.json`; the
deny is per path, so a hardlink elsewhere stays readable.

Colab adoption never copies credentials/logs and adds no model tool or implicit job allocation.

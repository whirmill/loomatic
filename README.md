# Loomatic

*Loomatic* combines **"loom" + "automatic"**: the workshop that builds the looms
on which many agents' threads are woven into one piece of work.

Loomatic is a set of dotfiles and a toolkit for orchestrating AI coding agents as
separate root sessions across harnesses. A Python bootstrap syncs versioned
sources into `$HOME` as real files: shell, editor, terminal and Git
configuration, plus a managed baseline for the Pi, Claude Code, Codex and
Antigravity CLIs, with one shared Engram memory per repository.

The orchestration toolkit ([`tools/mux`](tools/mux/README.md)) runs on the Rex and Herdr terminal multiplexers:

- **`lane`**: start, wait on, message and close delegated root sessions
  ("lanes"), each in its own pane and Worktrunk worktree, with a written brief,
  scoped authority, checkpoints and a result file;
- **`mux-job`**: one-shot background jobs with a log, a result file and a
  notification when they end;
- **`mux-service`**: persistent services in their own pane, with readiness,
  down/up notifications and optional respawn;
- smaller helpers: `lane start --role` (a routed harness and model per role),
  `lane-heavy` (a slot limit for heavy commands),
  and `mux notify` (forward a root session's questions to ntfy).

Native subagents stay off in every harness: delegated work is always a separate
root CLI session that the coordinating session briefs, waits on and verifies
([orchestration](docs/orchestration.md), [mux](docs/mux.md)).

Loomatic is a personal project published as is. Use it as a whole, or read it as
a reference and take the pieces you need.

## Principles

What this setup is built on, in short; the reasons, the rejected alternatives
and where each rule is enforced are in [principles](docs/principles.md).

- **One contract, every harness:** the agents' rules are written once in
  `contracts/` and rendered for Claude Code, Codex, Pi and Antigravity.
- **Lean tools:** agents use plain CLIs (`rg`, `fd`, `jq`, `yq`, `ast-grep`,
  `gh`) with small, bounded output, over MCP servers and plugins; no MCP server,
  plugin, hook or tool is added without a gap the existing ones cannot fill.
- **Root sessions, not subagents; Rex and Herdr are peers:** delegated work runs
  as a separate harness session in its own pane and worktree, and the coordinating
  session keeps the authority and checks the result. Orchestration is to work the
  same on both multiplexers (a goal, not yet complete), and neither is a built-in
  default: each machine chooses one with `install --mux-backend rex|herdr` or
  `mux backend set rex|herdr` and installs only that one, the other opt-in
  ([details](docs/principles.md#3-root-sessions-only-rex-and-herdr-are-peers)).
- **Your accounts, no surprises:** no paid usage, highest effort levels
  (`xhigh`/`max`) or model/provider fallback without your decision; the one
  fallback is a route you declare for a role (a metered one only when you list
  it), always reported.
- **Your data stays yours:** secrets, logins and per-machine settings live in
  local files, never in the repository; a private overlay can version the
  per-machine settings, never secrets or logins.
- **Fail closed:** where a mistake is costly (billing settings, secrets,
  irreversible forge actions such as a merge or a force push), the tooling refuses
  what it cannot verify, the server's rules hold where the forge offers them, and
  the owner's approval elsewhere.
- **One owner each:** one writer per worktree, no command backgrounded with `&`
  (jobs and services run in their own panes), and one shared memory (Engram) for
  every harness.
- **Tested changes:** every behavioral change ships a test that fails without it,
  and a behavioral or risky change gets a read-only reviewer of another vendor.

## Support tiers

| Platform | Tier | Meaning |
|---|---|---|
| macOS (Apple Silicon) | primary | the author's workstation; every change is gated there |
| Linux (glibc x64/ARM64; apt, dnf, pacman or yay) | secondary | bootstraps and runs the toolkit; Linux-only issues are fixed when observed |

Windows is not supported. CI runs the hermetic gate on Linux for every pull request and push to main, and on both
macOS and Linux nightly.

## Quick start

Requirements: Git and Python 3.11+ (on macOS install Homebrew's Python: the
system `/usr/bin/python3` is 3.9).

```sh
git clone https://github.com/whirmill/loomatic.git ~/Sources/loomatic
cd ~/Sources/loomatic
python3 installer/sync.py preview                    # what would be installed, without touching anything
python3 installer/sync.py                            # interactive selector in a terminal
python3 installer/sync.py install --yes              # non-interactive, platform defaults
python3 installer/sync.py install --yes --skip-dependency-install   # files only, no packages
```

Choose components with `--components` (`none` skips them); `--dependencies`
takes only retired dependency names, which select the components carrying them.
Conflicting files are backed up under
`~/.local/state/loomatic/backups/` before they are replaced (see [docs/cleanup.md](docs/cleanup.md)
for what an old home may still hold). The bootstrap never
logs in, buys usage or runs paid prompts: harness logins stay yours.
Read the [bootstrap reference](docs/bootstrap.md) for the full component list,
install behaviour and pins, and the platform runbooks
([macOS](docs/macos-bootstrap-runbook.md), [Linux](docs/linux-bootstrap-runbook.md))
for a first install.

## Local overlays

Machine-specific and secret settings live in local files that are never
committed. The bootstrap seeds the first three from examples when missing and
never overwrites them; the others exist only once you copy them from their
examples (the Codex one: `~/.codex/config.local.example.toml`) or install them
with `--overlay`:

| File | Holds |
|---|---|
| `~/.config/zsh/secrets.zsh` (0600) | shell secrets and provider API keys |
| `~/.gitconfig.local` | Git identity, signing and workstation options |
| `~/.ssh/config.local` | SSH host entries and the GitHub authentication key |
| `~/.codex/config.local.toml` | local Codex overrides |
| `~/.config/loomatic/profile.toml` | optional: reply and lane language and each root contract's account/model phrase, rendered into the installed contracts (`contracts/profile.example.toml`; default English) |
| `~/.config/mux/routing.toml` | optional: the lane routing table `lane start --role` reads (`tools/mux/routing.example.toml`) |

Auth, sessions, logs, caches and runtime state of every tool stay local too.
Signing and GitHub SSH setup: [GitHub keys](docs/github-keys.md).

To keep these files in a repository of your own (private, outside Loomatic)
instead of editing them by hand on every machine, list them in a
`loomatic-overlay.toml` there and install with
`python3 installer/sync.py install --yes --overlay <path>`: the bootstrap
copies them over the managed baseline with the usual backups, applies a
per-machine section with `--overlay-machine <label>`, installs the opt-in
components and dependencies its `[selection]` names along with the defaults,
remembers the path for later installs and refuses `secrets.zsh`, keys, tokens,
auth stores and sessions. Layout and rules: [Overlay](docs/bootstrap.md#overlay-your-machine-local-files-from-a-repository-of-your-own).

## The author's defaults

The root contracts (the instructions every harness loads: `CLAUDE.md`,
Codex and Pi `AGENTS.md`, `GEMINI.md`) are rendered from `contracts/`. The
tracked copies are the neutral default render: sessions answer in English, lane
traffic is English, and each contract points to its harness's own settings for
the model and effort. Personal values come from machine-local files that are
never committed:

- `~/.config/loomatic/profile.toml` (example: `contracts/profile.example.toml`):
  the reply and lane languages and each contract's account/model phrase, which
  the bootstrap renders into the installed contracts;
- `~/.config/mux/routing.toml` (example: `tools/mux/routing.example.toml`): the
  harness, model and effort each lane role gets with `lane start --role`.

To change the shared contract text itself, edit `contracts/` and run
`python3 installer/sync.py render-contracts --write` (never edit the rendered files).

### Default models

The harness settings carry the author's choices, which need the author's plans
(Claude subscription, ChatGPT account, Google AI Ultra): a sync resets each
harness's managed model keys to these values.

| Harness | Default model | Effort | Set in | Local override without editing the checkout |
|---|---|---|---|---|
| Claude Code | `opus` | high | `dotfiles/claude/.claude/settings.json` (`model`, `effortLevel`) | `ANTHROPIC_MODEL` in the machine's shell environment, or `claude --model` for one session |
| Codex | `gpt-5.6-terra` (also `/review`) | high, Plan mode high | `dotfiles/codex/.codex/config.toml` | `model` and the effort keys in `~/.codex/config.local.toml`, applied last on every render |
| Pi | `google-ai-ultra/gemini-4-neon` | high | `dotfiles/pi/.pi/agent/settings.json` (`defaultProvider`, `defaultModel`, `defaultThinkingLevel`) | none that survives a sync: `pi --model <provider>/<id>` (and `--thinking`) for one session |
| Antigravity | `Gemini 4 Hydrogen (Medium)` | medium (part of the model name) | `dotfiles/antigravity/.gemini/antigravity-cli/settings.json` (`model`) | none that survives a sync: `agy --model` (and `--effort`) for one session |

Otherwise change a default in the file named above in your checkout.

## Validation

```sh
uv run pytest tools/forge -n auto          # one unit's tests (xdist), in temporary homes
uv run pytest tools/forge/tests/test_forge_task.py   # the focused tests of one area
uv run pytest tests/repo -n auto           # the repository-level tests and source checks
uv run ruff check                          # lint
python3 installer/sync.py verify --changed # on a workstation: the installed-runtime probes the change needs
```

The tests never install dependencies, log in or run model inference. CI
(`.github/workflows/`) runs on GitHub-hosted runners: `pr-gate` (Linux, every ready pull request into `main`; drafts
run no CI) runs ruff, the lock checks and the repository tests; one `unit-<name>` workflow per unit runs its tests when
a change reaches it; `nightly` runs every unit on macOS and Linux.
Feature pull requests target `develop` and run no CI (focused tests, each reached unit's tests on the workstation and
the review gate them); each stage's `develop -> main` promotion pull request needs CI green on its head commit plus
`installer/sync.py verify --changed` on the workstation (the runtime probes, which CI cannot run), which runs again on
the default branch after each promotion. Details:
[validation](docs/bootstrap.md#validation) and [CONTRIBUTING](CONTRIBUTING.md).

## Documentation

| Document | Scope |
|---|---|
| [principles.md](docs/principles.md) | the principles behind the setup: what, why, what was rejected, where each is enforced |
| [bootstrap.md](docs/bootstrap.md) | commands, preview, install behaviour, components, dependencies, harness pins, [package sources](docs/bootstrap.md#package-sources) (the stage 8 inventory and bootstrap order), Git and SSH, where validation lives |
| [shell-and-editor.md](docs/shell-and-editor.md) | zsh startup, the agent tool shell, antidote and compinit, direnv, mise activation, the fresh default branch, Neovim |
| [repository-map.md](docs/repository-map.md) | layout, bootstrap flow, where each concern lives |
| [cleanup.md](docs/cleanup.md) | what an earlier sync or a retired component may have left in a home, each with its removal command |
| [macos-bootstrap-runbook.md](docs/macos-bootstrap-runbook.md), [linux-bootstrap-runbook.md](docs/linux-bootstrap-runbook.md) | platform setup and checks |
| [pi-harness.md](docs/pi-harness.md), [claude-code.md](docs/claude-code.md), [codex.md](docs/codex.md), [antigravity.md](docs/antigravity.md) | harness runbooks |
| [orchestration.md](docs/orchestration.md) with [lane commands](docs/orchestration-coordination.md), [machines](docs/orchestration-machines.md) and [routing](docs/orchestration-routing.md) | root-only delegation on Rex or Herdr: lane authority and the guard, lane start/wait/result mechanics, lanes on other machines, role routing |
| [herdr.md](docs/herdr.md) | Herdr preferences, plugins, services and the optional `herdr-app` component (Herdr desktop app on macOS; herdr-core on Linux is a manual step) |
| [mux.md](docs/mux.md) | multiplexer-neutral `lane`, `lane-heavy`, `mux-service`, and `mux-job` (background jobs on either backend; Rex/Herdr parity): backend choice, env names, lane on Rex |
| [notify.md](docs/notify.md) | root notifier: forward a root session's questions to an ntfy server (`mux notify on/off/status/test`), what is sent, privacy |
| [rex.md](docs/rex.md) | Rex terminal: Rex.app from its Homebrew cask, managed config, CLI shim, app-only settings, agent status |
| [pi-engram-memory.md](docs/pi-engram-memory.md) | shared Engram memory |
| [github-keys.md](docs/github-keys.md) | commit signing and GitHub SSH authentication |
| [codex-mcp-startup-latency.md](docs/codex-mcp-startup-latency.md) | Codex MCP startup troubleshooting |
| [browser-tools-and-process-lifecycle.md](docs/browser-tools-and-process-lifecycle.md) | browser routing and owned processes |
| [colab-llm.md](docs/colab-llm.md) | optional Colab kit |
| [vast-llm.md](docs/vast-llm.md) | Vast.ai GPU instances serving GLM, DeepSeek and Qwen (llama.cpp / vLLM) for Pi |
| [azure-llm.md](docs/azure-llm.md) | Azure GPU VMs (spot, North Europe, pinned subscription) serving the vast-llm profiles for Pi |
| [discord.md](docs/discord.md) | optional Discord bot CLI and the shared discord skill: setup, intents, permissions |
| [posting.md](docs/posting.md) | optional Posting API client (requests as YAML files): install, collections, curl/Postman/OpenAPI import, key bindings |
| [lazydocker-harlequin.md](docs/lazydocker-harlequin.md) | optional lazydocker container TUI and Harlequin SQL TUI (PostgreSQL adapter) for the Docker-only databases on 127.0.0.1: install, connect, adapters, key bindings |
| [tools/gpu/catalog/README.md](tools/gpu/catalog/README.md) | model catalog shared by the Colab, Vast and Azure kits |
| [tools/mux/README.md](tools/mux/README.md) | where `lane`, `lane-heavy`, `mux-job`, `mux-service` and `mux` live in `tools/mux` (launchers, modules, Herdr plugins, tests) |
| [nvim-treesitter-bootstrap-notes.md](docs/nvim-treesitter-bootstrap-notes.md) | editor |
| [backlog.md](docs/backlog.md) | initiatives to evaluate (harness weight, worktree dependencies), not decisions |
| [codex-storage-portability-todo.md](docs/codex-storage-portability-todo.md) | deferred TODO, not current state |

## Contributing, security and licence

Issues are welcome; pull requests are not accepted for now
([CONTRIBUTING](CONTRIBUTING.md)). Report vulnerabilities privately
([SECURITY](SECURITY.md)). Loomatic's own code and documentation are under the
[MIT licence](LICENSE); third-party material keeps its upstream licence
([THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES.md)).

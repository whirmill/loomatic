# Loomatic

*Loomatic* combines **"loom" + "automatic"**: the workshop that builds the looms
on which many agents' threads are woven into one piece of work.

Loomatic is three things:

- **an installer** (`installer/`, its one entry point `installer/sync`, run from the checkout, not from PATH: the Go
  installer `tools/installer`, built with a pinned Go) that syncs versioned sources into `$HOME` as real files and builds
  its Go commands;
- **a suite of products**, each a Go unit under `tools/`: [loomux](tools/loomux/README.md) (the multiplexer layer:
  lanes, jobs and services on Rex and Herdr), `loomem` (one shared Engram memory per repository, `tools/engram`),
  `forge-task` (the issue, pull request and finish workflow, `tools/forge`), `loomcord` (the Discord bot CLI,
  `tools/discord`), the GPU kits (Colab, Vast.ai and Azure serving models for Pi, `tools/gpu`) and the helpers
  (`tools/helpers`: `via-egress`, `wt-hydrate`, `wt-env`, `browser-session`, `focused-checks`, ...);
- **configuration**: shell, editor, terminal and Git, plus a managed baseline for the Pi, Claude Code, Codex and
  Antigravity CLIs, one root contract rendered for each, and shared skills.

*Loomatic* names the whole suite (`loomux`, `loomem`, `loomgpu`, `loomcord`, `lane`, `forge-task`, helpers); no command claims `loomatic`.

Together they orchestrate AI coding agents as separate root sessions across harnesses. loomux runs on the Rex and Herdr
terminal multiplexers:

- **`lane`**: start, wait on, message and close delegated root sessions ("lanes"), each in its own pane and Worktrunk
  worktree, with a written brief, scoped authority, checkpoints and a result file;
- **`loomux-job`**: one-shot background jobs with a log, a result file and an end notification;
- **`loomux-service`**: persistent services in their own pane, with readiness, down/up notifications and optional respawn;
- helpers: `lane start --role` (a routed harness and model per role), `lane-heavy` (a slot limit for heavy commands)
  and `loomux notify` (forward a root session's questions to ntfy).

Native subagents stay off in every harness ([orchestration](docs/orchestration.md), [loomux](docs/loomux.md)).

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
  `loomux backend set rex|herdr` and installs only that one, the other opt-in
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

Windows is not supported. CI runs the hermetic gate on Linux for ready pull requests into main, and on macOS
and Linux when a maintainer dispatches it ([validation](#validation)).

## Quick start

Requirements: Git and a POSIX shell; on macOS Homebrew, on Linux the distribution's mise package
([bootstrap order](docs/package-sources.md#bootstrap-order)). `installer/bootstrap` installs mise and the pinned Go
(`installer/mise.toml`), then runs the explicit install with its arguments; afterwards `installer/sync` builds the
installer offline from the module cache. The `access-only` profile needs neither: its bootstrap is pure shell.

```sh
git clone https://github.com/whirmill/loomatic.git ~/Sources/loomatic
cd ~/Sources/loomatic
installer/bootstrap --yes                 # first install: mise, the pinned Go, then the platform defaults
installer/sync preview                    # what would be installed, without touching anything
installer/sync                            # interactive selector in a terminal
installer/sync install --yes              # non-interactive, platform defaults
installer/sync install --yes --skip-dependency-install   # files only, no packages
```

Choose components with `--components` (`none` skips them). Conflicting files are backed up under
`~/.local/state/loomatic/backups/` before they are replaced ([cleanup](docs/cleanup.md): what an old home may still
hold). The bootstrap never logs in, buys usage or runs paid prompts. The [bootstrap reference](docs/bootstrap.md) has the
components, install behaviour and pins; the platform runbooks ([macOS](docs/macos-bootstrap-runbook.md),
[Linux](docs/linux-bootstrap-runbook.md)) walk through a first install.

## Local overlays

Machine-specific and secret settings live in local files that are never committed. The bootstrap seeds three from
their examples when missing (with the `zsh`, `git` and `ssh` components) and never overwrites them:
`~/.config/zsh/secrets.zsh` (0600: shell secrets and API keys), `~/.gitconfig.local` and `~/.ssh/config.local`. The
others exist only once you copy them from their examples or install them with `--overlay`: `~/.codex/config.local.toml`
(from `~/.codex/config.local.example.toml`) and, optional, `~/.config/loomatic/profile.toml` and
`~/.config/loomux/routing.toml` (below). Auth, sessions, logs, caches and runtime state stay local too. To keep them in a
private repository of your own (never secrets or logins):
[Overlay](docs/bootstrap.md#overlay-your-machine-local-files-from-a-repository-of-your-own). Signing and GitHub SSH:
[GitHub keys](docs/github-keys.md).

## The author's defaults

The root contracts (the instructions every harness loads: `CLAUDE.md`, Codex and Pi `AGENTS.md`, `GEMINI.md`) are
rendered from `contracts/`. The tracked copies are the neutral default render: sessions and lane traffic in English, and
each contract points to its harness's own settings for the model and effort. Personal values come from machine-local
files: `~/.config/loomatic/profile.toml` (`contracts/profile.example.toml`: the reply and lane languages and each
contract's account/model phrase, rendered into the installed contracts) and `~/.config/loomux/routing.toml`
(`tools/loomux/routing.example.toml`: the harness, model and effort of each `lane start --role` role). To change the shared
contract text, edit `contracts/` and run `installer/sync render-contracts --write` (never edit the rendered
files).

### Default models

The harness settings carry the author's choices, which need the author's plans
(Claude subscription, ChatGPT account, Google AI Ultra): a sync resets each
harness's managed model keys to these values.

| Harness | Default model | Effort | Set in | Local override without editing the checkout |
|---|---|---|---|---|
| Claude Code | `claude-opus-5-5` | high | `dotfiles/claude/.claude/settings.json` (`model`, `effortLevel`) | `ANTHROPIC_MODEL` in the machine's shell environment, or `claude --model` for one session |
| Codex | `gpt-6.1-terra` (also `/review`) | high, Plan mode high | `dotfiles/codex/.codex/config.toml` | `model` and the effort keys in `~/.codex/config.local.toml`, applied last on every render |
| Pi | `google-ai-ultra/gemini-4-neon` | high | `dotfiles/pi/.pi/agent/settings.json` (`defaultProvider`, `defaultModel`, `defaultThinkingLevel`) | none that survives a sync: `pi --model <provider>/<id>` (and `--thinking`) for one session |
| Antigravity | `Gemini 4 Hydrogen (Medium)` | medium (part of the model name) | `dotfiles/antigravity/.gemini/antigravity-cli/settings.json` (`model`) | none that survives a sync: `agy --model` (and `--effort`) for one session |

Otherwise change a default in the file named above in your checkout.

## Validation

The commands (unit and repository tests, `installer/sync verify --changed`) are in
[AGENTS.md](AGENTS.md#commands) and [CONTRIBUTING](CONTRIBUTING.md#running-the-gate); the tests never install
dependencies, log in or run model inference. How pull requests and CI gate a change:
[the develop flow](docs/orchestration.md#gating-pull-requests-the-develop-flow), [validation](docs/bootstrap.md#validation).

## Documentation

| Document | Scope |
|---|---|
| [principles.md](docs/principles.md) | the principles: what, why, what was rejected, where each is enforced |
| [bootstrap.md](docs/bootstrap.md) | the bootstrap reference: commands, components, overlay, Git and SSH |
| [package-sources.md](docs/package-sources.md) | package lists, pins, inventory and bootstrap order |
| [shell-and-editor.md](docs/shell-and-editor.md) | zsh startup, the agent tool shell, direnv, mise activation, Neovim |
| [repository-map.md](docs/repository-map.md) | layout, bootstrap flow, where each concern lives |
| [cleanup.md](docs/cleanup.md) | what an earlier sync or a retired component may have left in a home, and its removal |
| [macos-bootstrap-runbook.md](docs/macos-bootstrap-runbook.md), [linux-bootstrap-runbook.md](docs/linux-bootstrap-runbook.md) | platform setup and checks |
| [pi-harness.md](docs/pi-harness.md), [claude-code.md](docs/claude-code.md), [codex.md](docs/codex.md), [antigravity.md](docs/antigravity.md) | harness runbooks |
| [orchestration.md](docs/orchestration.md) | root-only delegation on Rex or Herdr, in one document |
| [herdr.md](docs/herdr.md) | Herdr preferences, plugins, services and the optional desktop app |
| [loomux.md](docs/loomux.md) | multiplexer tools reference: Rex/Herdr parity, backend choice, `loomux-service`, `loomux-job` |
| [notify.md](docs/notify.md) | forward a root session's questions to ntfy (`loomux notify`) |
| [rex.md](docs/rex.md) | Rex terminal: app, managed config, CLI shim, agent status |
| [pi-engram-memory.md](docs/pi-engram-memory.md) | shared Engram memory |
| [pi-agy-acp.md](docs/pi-agy-acp.md) | Antigravity driven from Pi through ACP (`agy-acp/*`, in pilot) |
| [github-keys.md](docs/github-keys.md) | commit signing and GitHub SSH authentication |
| [codex-mcp-startup-latency.md](docs/codex-mcp-startup-latency.md) | Codex MCP startup troubleshooting |
| [browser-tools-and-process-lifecycle.md](docs/browser-tools-and-process-lifecycle.md) | browser routing and owned processes |
| [colab-llm.md](docs/colab-llm.md), [vast-llm.md](docs/vast-llm.md), [azure-llm.md](docs/azure-llm.md) | optional GPU kits (Colab, Vast.ai, Azure) serving models for Pi |
| [discord.md](docs/discord.md) | optional Discord bot CLI and skill |
| [posting.md](docs/posting.md) | optional Posting API client |
| [lazydocker-harlequin.md](docs/lazydocker-harlequin.md) | optional container and SQL TUIs for the Docker-only databases |
| [tools/gpu/catalog/README.md](tools/gpu/catalog/README.md) | model catalog of the GPU kits |
| [tools/loomux/README.md](tools/loomux/README.md) | where the loomux commands live in `tools/loomux` |
| [nvim-treesitter-bootstrap-notes.md](docs/nvim-treesitter-bootstrap-notes.md) | Neovim parser pins |
| [backlog.md](docs/backlog.md) | initiatives to evaluate, not decisions |
| [codex-storage-portability-todo.md](docs/codex-storage-portability-todo.md) | deferred TODO, not current state |

## Contributing, security and licence

Issues are welcome; pull requests are not accepted for now
([CONTRIBUTING](CONTRIBUTING.md)). Report vulnerabilities privately
([SECURITY](SECURITY.md)). Loomatic's own code and documentation are under the
[MIT licence](LICENSE); third-party material keeps its upstream licence
([THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES.md)).

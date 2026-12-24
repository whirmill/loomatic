# Repository Guidelines

## Layout

Loomatic is an installer, a suite of products and configuration. The installer: a Go unit (`tools/installer`, built and run by
`installer/sync`) that syncs the configuration into `$HOME` and builds the products; the products: Go units under `tools/`
(`loomux`, the multiplexer layer: `lane`, `loomux-job`, `loomux-service`; `engram`: `loomem`; `forge`:
`forge-task`; `discord`: `loomcord`; `gpu`: the GPU kits; `helpers`); the configuration: trees in
`dotfiles/<tool>/`. `docs/repository-map.md` maps every directory and concern. Shared method skills: `skills/` (selected for every
harness by `skills/selection.toml`). Root contracts: edit `contracts/`, then
`installer/sync render-contracts --write`; never edit the rendered `CLAUDE.md`, `AGENTS.md` or `GEMINI.md`
copies. Installer: `installer/` (entry point `installer/sync`, a shell wrapper that builds the Go installer with the
pinned Go; `installer/bootstrap` for a new machine; manifest `installer/manifest.toml`; the Node probes
`installer/checks`), its code `tools/installer` (the runtime probes in `internal/checks`); repository tests and gate scripts: `tests/repo/`; runbooks: `docs/`.
Go (the port, #303): one module at the root (`go.mod`, `go.sum`; no `vendor/`), shared packages in `internal/` (`cli`,
`jsonout`, `jsonvalue`, `clones`, `placement`, `envfiles`); a
unit's commands in `tools/<unit>/cmd/<binary>/`, its packages in `tools/<unit>/internal/`, its CI closure in
`tools/<unit>/unit.toml`; the Go test kit `tests/gokit`; the staged-homes comparison `tests/stagedhomes`.
The Codex runtime is not vendored.

## Principles

Keep these intact when you change the repository (reasons, rejected options and enforcement:
`docs/principles.md`). A change that would weaken one says so explicitly and asks the owner first; a change
to one updates `docs/principles.md`, the contract source and the enforcing test (where one exists) together.
A principle marked as a goal there is not fully true in the code yet: do not describe it as done.

1. One contract for every harness: shared rules in `contracts/common/`, harness-only rules in that harness's
   template in `contracts/`, rendered; never edit a rendered copy by hand.
2. Lean tools: shell first with bounded output; no extra tool, skill, MCP server, plugin or hook without an
   identified gap and the owner's decision; plain CLIs with JSON or noninteractive flags over MCP servers and plugins.
   Loomatic's code is Go, standard library first; its modules only the owner's approved ones (BurntSushi/toml,
   modernc.org/sqlite, golang.org/x/sys, x/term), pinned in `go.sum` and downloaded once into the module cache (goal,
   #303: Loomatic's units and tests are Go since #312; tools/gpu's remote scripts stay Python).
3. Root sessions only, Rex and Herdr as peers. No native subagents, agent teams, custom schedulers or API bridges;
   delegation never broadens authority and nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1,
   one level below the root: a sub-coordinator lane); the coordinator owns authority and acceptance;
   an advisor root or lane (`--role advisor`) advises and relays the owner's decisions, and a message only on their
   explicit request (#504, owner), holds no authority and is no reviewer, and the user may be expected in two panes
   they chose (an advisor's, an owner-facing coordinator lane's: #470, owner). Rex and Herdr
   are peers in code, not in installs (goal, #141; no built-in default backend): core orchestration changes land on
   both through the provider interface, tested on both fakes; a native extra goes in `docs/loomux.md`'s capability
   table, and a command needing it on the other backend exits 69 naming the gap (in code for `loomux-service closed`;
   the capability flags are in `tools/loomux/internal/shared/backends.go`), never a poor emulation. Each machine installs and runs one
   backend, its choice (a profile may name it), the other opt-in; one a machine has is never uninstalled.
4. No paid usage, `xhigh`/`max` effort or automatic model/provider fallback without the user's decision; the
   one exception is a fallback route the user declared for `lane start --role` (an entry of the role's route
   chain, metered only when listed in `[billing]`), always reported, never moving a running lane.
5. Secrets and machine-local data never enter the repository, and secrets never enter an overlay; the committed
   contracts stay neutral (no personal language, model or account), and new defaults embed no personal host,
   account or key; the shipped model defaults are the author's and documented as such.
6. Fail closed where a mistake is costly (billing settings, secrets, irreversible forge actions: server-enforced
   where available, the owner's approval elsewhere): never loosen a refusal (routing, overlay, profile, hook Python)
   to make something pass.
7. One writer per worktree, Worktrunk only; no `&` backgrounding (use `loomux-job`/`loomux-service`); Engram is
   the one memory, native memories stay off.
8. Tested changes and cross-vendor review: every behavioral change ships a test that fails without it, named in
   the PR's `Test:` line (removing a retired feature needs only a check that no kept behavior lost its test);
   replaced or merged tests of a kept behavior get one recorded mutation per behavior. Behavioral or risky
   changes get one read-only reviewer of another vendor; pure deletions and mechanical moves, the coordinator.
   Implementers may write their own tests, never weaken, skip or delete one to make a change pass; disputes go
   to the coordinator. Narrow exception (#415, owner): a review route flagged `same_vendor_fallback` may be of the
   authors' vendor only when no cross-vendor subscription route is left, before any metered one (docs/principles.md).
   Go port derogation (#303, owner): its one-to-one rewritten tests need recorded mutations
   only on a sample, at least one per ported test file plus one per security, billing, fail-closed or
   irreversible-action guard, with an old -> new test mapping in each PR.
   Lane test layering derogation (#458, owner; ended 2026-12-24 with #469, applies only to PRs #464-#486): the lane tests its plan moved (to virtual time or from a process
   fixture to the in-process engine), and only those, need recorded mutations only on a sample, at least one per
   converted test file plus one per security, billing, fail-closed or irreversible-action guard, with an old -> new
   test mapping in each PR; a lane test put on virtual time counts as converted, each converted file's mutations
   include one its converted tests kill on virtual time plus one per timing pattern they prove (hold or guard window,
   send ordering, timeout expiry, latency bound, backstop), and for every recorded mutation no converted test that
   fails in real time may pass on virtual time.

## Commands

- `installer/sync install --yes [--skip-dependency-install]` (`installer/bootstrap --yes` the first time: mise and
  the pinned Go): install or refresh into `$HOME`;
  `--skip-dependency-install` is the configuration-only sync of the machine's recorded selection (no package
  effect), the one the post-merge runs.
- `go test ./tests/repo/... ./tests/dotfiles/... ./tests/pi-testkit/...` (the Go environment below): the
  repository-level tests and the configuration tests (Go since #312); `node --test pi-packages/<name>/test/test_*.mjs`
  for a Pi package's. Loomatic runs no Python of its own (#312): no pytest, uv workspace or ruff configuration.
- `installer/sync verify [--changed [REF]] [--live]`: the installed-runtime probes (`tools/installer/internal/checks`
  and the Node `installer/checks`; with
  `--changed`, only those the changes since REF call for); `--live` adds the probes that contact real servers and
  CLIs (provider write smokes, harness auth status, Codex diagnostics), never in CI.
- `installer/sync render-contracts [--write]`: check or regenerate the root contracts.
- Go (`GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOWORK=off CGO_ENABLED=0`, the installer's pinned Go): `go mod
  download` once, then `go build ./... && go vet ./... && go test ./...` and `gofmt -l` on the changed packages (no
  output); `go mod tidy` and `go mod verify` after a `go.mod` change (an approved module only).
- `semgrep scan --config .semgrep --metrics off --disable-version-check [PATH...]` (where semgrep is installed): the
  repository's own rules on the changed files (the implementation skill's focused checks run it), the whole tree
  without PATH; it finds nothing, a deliberate site carries a justified `nosemgrep`. Its Python rules guard only the
  GPU kits' remote scripts (`paths.include`). After a rule change, `semgrep --test --config .semgrep/loomatic.yml
  .semgrep/loomatic.py` (the Python rules' fixture; `--test` applies no paths filter), and the same for
  `.semgrep/loomatic.sh` and `.semgrep/loomatic.go`.

Flags are in each command's `--help`; components, overlays and validation in `docs/bootstrap.md`.

## Coding style and tests

Go (the port's units): standard library first, then only the approved modules (pinned in `go.sum`, downloaded once into
the module cache, never vendored: sqlite's libc would add ~141 MB); the shared `internal/cli` (argparse-compatible
parsing, exit 2 on a usage error), `internal/jsonout` (json.dumps-compatible output) and `internal/jsonvalue` (JSON
values as json.loads returns them, with Python's str()/repr()); an explicit `main` per command under `cmd/`, the logic in `internal/` packages; table tests beside their package (`*_test.go`: a unit's directory,
`internal/`, `tests/gokit`, `tests/stagedhomes` or the repository tests `tests/repo`, `tests/dotfiles` and
`tests/pi-testkit`), run by `go test` (`_go-unit.yml`) and hermetic through `tests/gokit` (`TestMain` calling
`gokit.Main`: a temporary home and the scrubbed environment; `gokit.Env`, `gokit.SystemPath` for what a test starts);
`gofmt`- and `go vet`-clean. `test_*.mjs` (Pi packages and `tests/pi-testkit`) run with `node --test`, in a clean
environment (CI's: a pane's multiplexer variables leak into them). Keep them hermetic: temporary homes, never real
user state; a PATH with system directories comes from `gokit.SystemPath`. Python is only the GPU kits' remote scripts
(`tools/gpu/remote`, `tools/gpu/providers/*/remote`: standard library, run by the rented machine's python3, 3.11 at
least), guarded by the Semgrep Python rules; Python and ruff are otherwise the user's tools (`installer/uv-tools.toml`,
the nvim and agent-shell components).

The gate is split (`docs/orchestration.md`, the develop flow): a lane runs only the focused tests of its area. Feature
pull requests target `develop` and run no CI: before their merge, the lane's focused tests, the tests of every unit the
change reaches (its `unit-<name>.yml` paths) and `go test ./tests/repo/... ./tests/dotfiles/... ./tests/pi-testkit/...`
on the workstation, and the review. Each plan stage reaches main with one `develop -> main`
promotion pull request, which needs `installer/sync verify --changed` on the workstation plus CI green on its head
commit: `pr-gate` (always, Go and Node only: the lock check, the test kits, the Go module's shared packages and the
repository tests) and every unit workflow the change reaches (Ubuntu;
`.agents/forge.toml`'s `[[expected_jobs]]`). No workflow is scheduled: `on-demand` runs only when dispatched (`scope`
`macos`, `linux` or `full`, the develop flow says when; macOS on the free `macos-latest` only, never a larger runner).
`installer/sync verify --changed` runs on main after a promotion. Pending, skipped or failed CI is never passing; report
a failed Linux job too. Fix Linux issues when observed.

## Commits and pull requests

Scoped Conventional Commits (`chore(codex): ...`), one specific line. PRs name the component, list validation
commands, mention `$HOME` sync implications and add screenshots only for visual changes. `origin`
(whirmill/loomatic) owns issues, PRs and the Project and is the only push remote. After a merge, `forge-task finish`
(forge-pr-workflow skill) runs the `[post_merge]` command of `.agents/forge.toml` here and on every saved Rex host and Herdr machine.

## Security

Never commit secrets, keys, auth stores, sessions, logs or machine-local overlays. Machine-local only:
`~/.config/zsh/secrets.zsh`, `~/.gitconfig.local`, `~/.ssh/config.local`, `~/.codex/config.local.toml`, Claude
auth, `~/.claude.json`, native memory and sessions. Signing and GitHub keys live only in `~/.ssh`
(`docs/github-keys.md`).

## Further reading

`README.md` (documentation index), `docs/bootstrap.md`, `docs/repository-map.md`, the harness runbooks,
`docs/orchestration.md`, `docs/linux-bootstrap-runbook.md`, and `docs/nvim-treesitter-bootstrap-notes.md` before
changing parser pins.

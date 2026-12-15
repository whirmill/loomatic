# Repository Guidelines

## Layout

Dotfiles managed by a Python bootstrap engine; configuration trees sit in `dotfiles/<tool>/` and
`docs/repository-map.md` maps every directory and concern. Shared method skills: `skills/` (selected for every
harness by `skills/selection.toml`). Root contracts: edit `contracts/`, then
`python3 installer/sync.py render-contracts --write`; never edit the rendered `CLAUDE.md`, `AGENTS.md` or `GEMINI.md`
copies. Installer: `installer/` (entry point `installer/sync.py`, engine `installer/lib/loomatic_installer`,
manifest `installer/manifest.toml`, runtime probes `installer/checks`); gate scripts: `scripts/`; runbooks: `docs/`.
The Codex runtime is not vendored.

## Principles

Keep these intact when you change the repository (reasons, rejected options and enforcement:
`docs/principles.md`). A change that would weaken one says so explicitly and asks the owner first; a change
to one updates `docs/principles.md`, the contract source and the enforcing test (where one exists) together.
A principle marked as a goal there is not fully true in the code yet: do not describe it as done.

- One contract for every harness: shared rules in `contracts/common/`, harness-only rules in that harness's
  template in `contracts/`, rendered; never edit a rendered copy by hand.
- Shell first with bounded output; no extra tool, skill, MCP server, plugin or hook without an identified gap
  and the owner's decision; plain CLIs with JSON or noninteractive flags over MCP servers and plugins.
- Root-only orchestration: no native subagents, agent teams, custom schedulers or API bridges; delegation
  never broadens authority and nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1, one
  level below the root: a sub-coordinator lane); the coordinator owns authority and acceptance.
- Fail closed where a mistake is costly (billing settings, secrets, irreversible forge actions: server-enforced
  where available, the owner's approval elsewhere): never loosen a refusal (routing, overlay, profile, hook Python)
  to make something pass.
- No paid usage, `xhigh`/`max` effort or automatic model/provider fallback without the user's decision; the
  one exception is a subscription fallback the user declared for `lane start --role`, always reported, never
  moving a running lane.
- Rex and Herdr are peers (goal, #141; no built-in default backend): core orchestration
  changes land on both; a native extra goes in `docs/mux.md`'s capability table, and a command needing it on
  the other backend exits 69 naming the gap (in code for `mux-service closed`; the capability flags are in
  `mux_shared.py`), never a poor emulation.
- One writer per worktree, Worktrunk only; no `&` backgrounding (use `mux-job`/`mux-service`); Engram is
  the one memory, native memories stay off.
- Tested changes and cross-vendor review: every behavioral change ships a test that fails without it, named in
  the PR's `Test:` line (removing a retired feature needs only a check that no kept behavior lost its test);
  replaced or merged tests of a kept behavior get one recorded mutation per behavior. Behavioral or risky
  changes get one read-only reviewer of another vendor; pure deletions and mechanical moves, the coordinator.
  Implementers may write their own tests, never weaken, skip or delete one to make a change pass; disputes go
  to the coordinator.
- Secrets and machine-local data never enter the repository, and secrets never enter an overlay; the committed
  contracts stay neutral (no personal language, model or account), and new defaults embed no personal host,
  account or key; the shipped model defaults are the author's and documented as such.

## Commands

- `python3 installer/sync.py install --yes [--skip-dependency-install]`: install or refresh into `$HOME`.
- `python3 installer/sync.py install --yes --changed-since installed`: sync only what changed since the last
  full install.
- `python3 scripts/check_all.py`: the local gate, pytest around (`--changed`, `--runtime-only`, `--jobs`,
  `-- PYTEST-ARGS`); `uv run pytest installer/tests/test_<area>.py` (or the unit's tests) for focused tests;
  `uv run ruff check` to lint.
- `python3 installer/sync.py render-contracts [--write]`: check or regenerate the root contracts.

Flags are in each command's `--help`; components, overlays and validation in `docs/bootstrap.md`.

## Coding style and tests

Typed, standard-library-first Python: `from __future__ import annotations`, `Path`, dataclasses where useful,
explicit `main()`, `tomllib`/`json` over ad hoc parsing, snake_case, executable command scripts. Tests run under
pytest (root `pyproject.toml`, a uv workspace whose `uv sync --locked` installs the test kit `tests/testkit` and its
plugin; the mux suites' `tools/mux/tests/conftest.py`): `scripts/test_*.py` and the stage 7 test locations
(regressions, unittest or pytest style), and through `scripts/test_script_checks.py` the `check_*.py` gates, `test_*.mjs` (Pi packages and
`tests/pi-testkit`, run with `node`) and the suites that need a process of their own. Keep them hermetic: temporary
homes, never real user state; a PATH with system directories comes from `gate_python.system_path()` (the test kit).

The gate is split (`docs/orchestration.md`, the develop flow): a lane runs only the focused tests of its area. Feature
pull requests target `develop` and run no CI: before their merge, the lane's focused tests, `python3
scripts/check_all.py --changed` on the workstation and the review. Each plan stage reaches main with one `develop ->
main` promotion pull request, which needs `check_all.py --changed --runtime-only` on the workstation plus CI's
`pr-gate` (Ubuntu: ruff and the full suite) green on its head commit; `full-gate` runs the full suite on macOS and
Linux nightly; `check_all.py --changed` runs on main after a promotion.
Pending, skipped or failed CI is never passing; report a failed Linux job too. Fix Linux issues when observed.

## Commits and pull requests

Scoped Conventional Commits (`chore(codex): ...`), one specific line. PRs name the component, list validation
commands, mention `$HOME` sync implications and add screenshots only for visual changes. `origin`
(whirmill/loomatic) owns issues, PRs and the Project and is the only push remote. After a merge, `forge_task.py finish`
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

# tools/mux

The orchestration tools on Rex and Herdr (workspace member `loomatic-mux`, standard library only). How they behave:
[mux](../../docs/mux.md), [orchestration](../../docs/orchestration.md), [lane commands](../../docs/orchestration-coordination.md),
[routing](../../docs/orchestration-routing.md), [notify](../../docs/notify.md).

| Command | Source | Installed as (component) |
|---|---|---|
| `lane` | `bin/lane` over `lib/mux_lane` | `~/.local/bin/lane` (mux) |
| `lane-heavy` | `bin/lane-heavy` over `lib/mux_heavy.py` | `~/.local/bin/lane-heavy` (mux) |
| `mux-job` | `bin/mux-job` over `lib/mux_job`, `lib/mux_rex/job.py`, `lib/mux_herdr/job.py` and the providers | `~/.local/bin/mux-job` (mux) |
| `mux-service` | `bin/mux-service` over `lib/mux_service` (core and runner, over the provider), `lib/mux_rex/service.py` | `~/.local/bin/mux-service` (mux) |
| `mux-layout` | `bin/mux-layout` over `lib/mux_layout_plan.py`, `lib/mux_layout_presets.py`, the providers' layouts `lib/mux_rex/layout.py` and `lib/mux_herdr/layout.py` | `~/.local/bin/mux-layout` (mux) |
| `mux` | `bin/mux` (`mux backend`, `mux hosts` over `lib/mux_dispatch/hosts.py` and the providers' `list_hosts`, `mux notify` over `lib/mux_notify.py`) | `~/.local/bin/mux` (mux) |
| `herdr-job`, `herdr-layout`, `herdr-service` | `bin/herdr-*`, the Herdr backends the `mux-*` commands exec | `~/.local/bin/` (herdr) |
| `git-ff-default` | `bin/git-ff-default` | `~/.local/bin/git-ff-default` (git) |

The provider interface (`lib/mux_provider.py`, the `Provider` Protocol) has two providers, `lib/mux_rex/provider.py`
and `lib/mux_herdr/provider.py` (docs/mux.md, Providers); `mux-job`, `lane-heavy`'s status and the notifier call it.
The six `mux` launchers dispatch through `lib/mux_dispatch` to the backend of the session (`MUX_BACKEND`, the current
Herdr pane or Rex terminal, else `~/.config/mux/config.toml`). Every module of `lib/` is installed into
`~/.local/lib/mux` by the mux component, the lane session hook (`lib/lane_session.py`) and the Herdr library
(`lib/herdr_shared.py`, `lib/herdr_events.py`) included. The herdr component copies the plugins of `herdr-plugins/`
(`autoname`, `laneguard`) into `~/.local/share/herdr/plugins/` and links them with `herdr plugin link`.
`routing.example.toml` documents the machine-local `~/.config/mux/routing.toml` that `lane start --role` reads. The orchestration skill lives in
[`skills/orchestration`](../../skills/orchestration/SKILL.md) (the orchestration component).

## Tests

`tests/lane` (the lane engine) and `tests/tools` (the other tools' generic suites, the provider contract suite and each
provider's own suite) are the two
shards; `tests/fakes` holds the fake Rex and Herdr CLIs and their process hygiene, the in-memory fake provider
(`fake_provider.py`, and `fake_running_provider.py`, whose panes run their command), the layout adapters' fakes
(`fake_layouts.py`), `tests/conftest.py` the fake-rex run
id and the orphan check that fails a run leaving a fake behind, and `tests/check_lane_types.py` the basedpyright gate
of the lane engine's and the provider interface's types. From the repository root:

```sh
lane-heavy uv run --locked pytest tools/mux/tests/lane -n auto
lane-heavy uv run --locked pytest tools/mux/tests/tools -n auto
```

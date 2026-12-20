# tools/loomux

loomux, the multiplexer layer on Rex and Herdr, a Go unit of the port ([#303](https://github.com/whirmill/loomatic/issues/303),
[#310](https://github.com/whirmill/loomatic/issues/310); named mux until #310, its former names read until v0.2.0:
[renamed from mux](../../docs/loomux.md#renamed-from-mux)). How it behaves: [orchestration](../../docs/orchestration.md)
(lanes, routing, settings), [loomux](../../docs/loomux.md) (the multiplexer tools), [notify](../../docs/notify.md).

One binary, `cmd/loomux`, built once with the pinned Go into `~/.local/bin/loomux`; every command name is a link to it,
and the binary runs the command its name says:

| Command | Packages | Installed as (component) |
|---|---|---|
| `lane` | `internal/lane` | `~/.local/bin/lane` (mux) |
| `lane-heavy` | `internal/heavy` | `~/.local/bin/lane-heavy` (mux) |
| `loomux-job` | `internal/job`, its runners in `internal/entries`, the providers | `~/.local/bin/loomux-job` (mux) |
| `loomux-service` | `internal/service` (core and runner, over the provider), its runners in `internal/entries` | `~/.local/bin/loomux-service` (mux) |
| `loomux` | `internal/dispatch` (`loomux backend`, `loomux hosts` over the providers' `ListHosts`), `internal/notify` (`loomux notify`) | `~/.local/bin/loomux` (mux: the binary itself) |
| `mux-service` | #310's former name, for one more release: it runs `loomux-service` (a v0.2.0 coordinator's `--machine` call runs it; `mux` and `mux-job` are no longer run) | `~/.local/bin/` (mux) |
| `herdr-job`, `herdr-service` | the former names, for one release (#334): the Herdr entries (`internal/entries`) that `loomux-job` and `loomux-service` run in-process on Herdr; kept for panes an older release started | `~/.local/bin/` (herdr) |
| `git-ff-default` | `internal/gitff` | `~/.local/bin/git-ff-default` (git) |

Internal entries come as a first argument `--as=<entry>` (the runners, the hooks, the Herdr plugins' handlers and the
provider smoke): `cmd/loomux/main.go` lists them. The provider interface (`internal/provider`, `Provider`) has two
providers, `rex.go` and `herdr.go` ([Providers](../../docs/loomux.md#providers)); `loomux-job`, `lane-heavy`'s status
and the notifier call it. `internal/dispatch` picks the backend of the session (`LOOMUX_BACKEND`, the current Herdr pane
or Rex terminal, else `~/.config/loomux/config.toml`). The herdr component copies the plugins' manifests of
`herdr-plugins/` (`autoname`, `laneguard`: each event runs the binary's entry, or nothing without it) into
`~/.local/share/herdr/plugins/` and links them with `herdr plugin link`. `routing.example.toml` documents the
machine-local `~/.config/loomux/routing.toml` that `lane start --role` reads. The orchestration skill lives in
[`skills/orchestration`](../../skills/orchestration/SKILL.md) (the orchestration component). `unit.toml` declares the
unit's CI closure.

## Tests

Each package's `*_test.go`, hermetic through `tests/gokit`; `internal/fakes` is the in-memory fake provider (and its
running panes), `internal/fakecli` the fake Rex and Herdr CLIs. The CI (`unit-loomux.yml`) runs the lane package in one
job and the others in another; nightly also runs the lane package under the race detector. From the repository root,
with the Go environment of AGENTS.md:

```sh
lane-heavy go test ./tools/loomux/internal/lane
lane-heavy go test ./tools/loomux/...
```

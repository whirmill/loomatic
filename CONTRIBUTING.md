# Contributing to Loomatic

Thank you for your interest. Loomatic is a personal project developed by one
maintainer, published so that others can use it or learn from it.

## Issues

Issues are welcome: bug reports, Linux or macOS breakage, unclear documentation
and ideas. A useful report says:

- the platform (macOS or Linux distribution and version) and the Python version;
- the command you ran (for example `installer/sync install --yes`)
  and what you expected;
- the relevant output, with secrets, tokens, host names and paths you consider
  private removed.

Report security problems privately instead, as described in
[SECURITY.md](SECURITY.md); never in a public issue.

## Pull requests

Unsolicited pull requests are not accepted for now: they will be closed without
review. If you have a fix, open an issue describing it; the maintainer may ask
for a pull request or make the change.

## Running the gate

The installer, the products and the repository-level tests are Go (`go test`, the pinned Go of `installer/mise.toml`);
the remaining Python tests (the Python test kit's) run under pytest (`pyproject.toml`'s `dev` group, `uv.lock`). They pin behaviour of newer releases: run them on
Python 3.15 (`.python-version`) with a recent SQLite (uv's managed CPython has both, as in CI), with Node 24, a current Git and zsh
installed:

```sh
go test ./tools/<unit>/...                    # a Go unit's tests (installer, loomux ...), in temporary homes
go test ./tests/repo/... ./tests/dotfiles/... ./tests/pi-testkit/...  # the repository-level and configuration tests
go test -run 'TestName' ./tests/repo          # one focused test (-run takes a regular expression)
uv run pytest                                 # the Python tests left (tests/repo, tests/testkit)
node --test pi-packages/<name>/test/test_*.mjs  # a Pi package's hermetic tests
uv run ruff check                             # lint (pyproject.toml [tool.ruff])
installer/sync verify --changed    # on an installed workstation: the runtime probes your change needs
```

The tests never install dependencies, log in or call a model. New tests go in their unit (`*_test.go` beside a Go
unit's package, `pi-packages/<name>/test` for a Pi package's `test_*.mjs`) or under `tests/` (`tests/repo` for a
repository-level check, `tests/dotfiles` for a configuration behavior test: Go, through `tests/gokit`), hermetic (a
temporary home, never your real one).
Feature pull requests target `develop` and run no CI: the focused tests, the tests of each unit the change reaches,
`tests/repo` and the review gate them. A `develop -> main` promotion pull request (one per plan stage) runs `pr-gate`
(Ubuntu: ruff, the lock checks and the repository tests) and each unit workflow its change reaches once it is ready
for review; a draft runs no CI. Every unit also runs nightly on macOS and Linux (`nightly`)
([validation](docs/bootstrap.md#validation)). Repository conventions (layout,
commit messages, where changes go) are in [AGENTS.md](AGENTS.md) and
[docs/repository-map.md](docs/repository-map.md).

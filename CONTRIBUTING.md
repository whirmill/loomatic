# Contributing to Loomatic

Thank you for your interest. Loomatic is a personal project developed by one
maintainer, published so that others can use it or learn from it.

## Issues

Issues are welcome: bug reports, Linux or macOS breakage, unclear documentation
and ideas. A useful report says:

- the platform (macOS or Linux distribution and version) and the Python version;
- the command you ran (for example `python3 scripts/bootstrap.py install --yes`)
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

The scripts are standard-library Python; the tests run under pytest (`pyproject.toml`'s `dev` group, `uv.lock`).
The bootstrap runs on Python 3.11+, but the tests pin behaviour of newer
releases: run them on Python 3.14 with a recent SQLite (uv's managed CPython
has both, as in CI), with Node 24, a current Git and zsh installed:

```sh
python3 scripts/check_all.py                  # every source check and hermetic test (pytest -n auto), in temporary homes
uv run pytest scripts/<test_file>.py          # one focused test file (-k, ::Class::test as usual)
uv run ruff check                             # lint (pyproject.toml [tool.ruff])
python3 scripts/check_all.py --changed        # on an installed workstation: adds the runtime checks your change needs
python3 scripts/check_all.py --changed --runtime-only  # a pull request's local part: only those runtime checks
python3 scripts/check_all.py --impacted      # only the tests the changes since origin/main select (CI's pr-gate)
```

The gate never installs dependencies, logs in or calls a model. New tests are
`scripts/test_*.py` (or `scripts/test_*.mjs` for a Pi package), hermetic (a
temporary home, never your real one): pytest collects a `scripts/test_*.py` by itself (unittest or pytest style),
and `scripts/test_script_checks.py` runs the `.mjs` tests.
CI gates every pull request once it is ready for review with `pr-gate` (Ubuntu: ruff and `check_all.py --impacted`,
the tests the changed paths select, the full suite when a path is not covered by `scripts/impacted_tests.toml`);
a draft runs no CI. The full suite runs on every push to main (`main-gate`, Ubuntu) and nightly on macOS and Linux
(`full-gate`) ([validation](docs/bootstrap.md#validation)). Repository conventions (layout,
commit messages, where changes go) are in [AGENTS.md](AGENTS.md) and
[docs/repository-map.md](docs/repository-map.md).

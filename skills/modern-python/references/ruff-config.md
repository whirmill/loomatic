# Ruff configuration

Use existing project rules and runner. Changing tooling or broadening lint policy
is separate from fixing a bounded defect. Inspect the installed version before
using new rules. [Official rule selection and fix semantics](https://docs.astral.sh/ruff/linter/).

`select = ["E", "F"]` selects those prefixes, not every rule. `ALL` enables the
full set and may add checks on upgrade; do not introduce it incidentally.
Preserve configured Python support, formatting and targeted ignores.

```sh
ruff check path/to/changed.py
ruff format --check path/to/changed.py
```

Prefix them with the project's runner (in a uv project `uv run --locked`).

For an authorized fix, review the diff from `ruff check --fix`. Unsafe fixes may
alter runtime behavior; use them only for understood changes with appropriate
verification. Do not blanket-ignore migrations or unused imports in package
initializers to silence findings.

Ruff does not replace type checking. Keep the project's checker; choosing ty,
mypy or Pyright is not a prerequisite for a lint change. Tool replacement requires
checking used plugins, configurations and consumers before removing anything.

For requested hook setup, verify IDs against the pinned revision of
[ruff-pre-commit](https://github.com/astral-sh/ruff-pre-commit); current examples use
`ruff-check` and `ruff-format`. Preserve project hook behavior.

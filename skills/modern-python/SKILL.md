---
name: modern-python
description: Python implementation, new Python projects, standalone scripts or a requested tooling migration. Preserves existing project tooling and compatibility by default.
---

# Python

Inspect the runtime, entry points and test command relevant to the edit. Existing
conventions win: keep pip, Poetry, mypy, Black, setuptools, requirements files and
supported Python versions unless their migration is requested. A small script or
bug fix does not authorize a project conversion.

- uv projects: `uv run --locked ...`; change dependencies with `uv add`/`uv remove`
  only when the task needs it, never by implicit lock updates.
- New projects or requested migrations: prefer uv, Ruff for lint/format and ty for
  types, matching the supported Python version and build requirements.
- Standalone scripts: standard library when it suffices; otherwise PEP 723 inline
  metadata (`uv run --script`) when the execution environment supports it.
- Do not add hooks, scanners, coverage thresholds or broad rule sets as incidental
  work, and do not install tools globally just to run a check.

## Requested migration

Inventory every consumer first: requirements/setup files, MANIFEST.in, lockfiles,
CI, Docker, deployment, entry points, extras, package data and documentation
commands. Import every constraint explicitly; stop on an import failure. Verify
equivalent resolution, tests and wheel/sdist contents before removing a replaced
file. Keep files still used by deployments or users; report unverified consumers.
Follow [the migration checklist](references/migration-checklist.md).

## Verification

Run the focused existing tests and configured lint/type checks; broaden only for
affected contracts, failures or remaining uncertainty. Report actual results and
environment limits.

References (read only the one needed): [uv commands](references/uv-commands.md),
[pyproject examples](references/pyproject.md), [Ruff](references/ruff-config.md),
[testing](references/testing.md), [script metadata](references/pep723-scripts.md).
New-project examples are starting points, not universal gates.

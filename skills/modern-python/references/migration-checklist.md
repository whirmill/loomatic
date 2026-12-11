# Requested Python migration

Inventory current Python support, resolver and lock semantics, entrypoints,
extras, build backend, package data, wheel/sdist contents, hooks, CI, Docker,
deployment and downstream documentation commands before changing tooling.

Import every dependency constraint explicitly. Stop on an import failure; do not
silently continue with a partial environment. Compare resolution and execute the
existing focused tests and packaging checks with the replacement.

Remove requirements files, setup.py/setup.cfg, MANIFEST.in or old lockfiles only
after all consumers are migrated and equivalent artifacts and commands are verified.
Keep consumers still relying on them. Preserve scheduled CI, hooks, Python versions
and unrelated security tooling unless their change was requested.

Report migrated consumers, parity evidence and anything not yet validated.

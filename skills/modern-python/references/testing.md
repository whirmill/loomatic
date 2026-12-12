# Focused Python verification

Use the repository's existing runner and conventions. A standalone standard-library
script can use its existing smoke check or unittest; pytest is not a prerequisite.
Do not install coverage, Hypothesis, async plugins or a security scanner merely
because this reference was loaded.

For a project already using pytest, select the affected test or behavior:

```sh
python -m pytest tests/test_module.py
python -m pytest tests/test_module.py::test_regression
python -m pytest -k relevant_behavior
```

Use the configured runner prefix when appropriate (for example `uv run --locked pytest`
or `poetry run pytest`). Match the project's installed version and CI commands.

A useful regression test observes the faulty behavior and the corrected result.
Prefer isolated fixtures and deterministic assertions; add parametrization,
property-based tests or integration coverage only when they address a concrete
risk. Preserve existing coverage, warning and marker policies. Do not turn on
warnings-as-errors, coverage enforcement or additional CI jobs as incidental work.

Run the focused check, then broaden when affected contracts, a failure or remaining
uncertainty justify it. Report actual results and material environment limits.
An unavailable integration service can leave that check unverified without
preventing independent code and local verification work.

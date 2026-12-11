---
name: implementation
description: Implement scoped code changes, fixes and refactors with appropriate executable checks. Use for an authorized writing task.
---

# Implementation

Write code that lands in the repository as is, following existing patterns.

## Method

1. Explore before writing: entry points, existing tests, conventions of the module.
2. Prefer the smallest complete change that satisfies the requirements; reuse what
   exists.
3. Add or update hermetic tests when they verify changed behavior; do not impose
   new tests on low-impact reversible edits.
4. Validate with the repository's real commands (build, lint, tests, including new
   ones) and review the diff for scope and unsafe defaults. A plausible patch or
   two smoke runs are not enough.
5. Do not invent unspecified product or design decisions: implement the obvious
   part and ask the precise question.

Pair with a domain skill when relevant (modern-python, database-workflow,
frontend-design, browser-debug); skills do not load each other automatically.

## Focused checks

`python3 <skill-dir>/scripts/focused_checks.py` runs the generic checks of the
changed files (shell, YAML, TOML, workflows; `--help`) and lists passed, failed
and not run. Add the project's own: Python's uv workflow (`uv run --locked ...`
when uv.lock exists, no implicit dependency updates), the consumer's validation
of a config, build and tests. A repeated structural edit: list the sites with `ast-grep run -p '<pattern>' -l <lang>
--files-with-matches`, preview with `-r '<fix>'`, apply with `-U`, then review
the diff. Optional Semgrep only with local rules, explicit scope and `--json
--metrics off --disable-version-check`; never `--config auto`, uploads or
autonomous tool installation. Do not install extra scanners, dependencies or
paid services just to polish a patch.

## API probes

When a successful API call (curl, a script) is worth repeating, save or update it
as a Posting request file in the project's collection
(`api/<area>/<operation>.posting.yaml` unless the project keeps one elsewhere): same
method, path, headers and body, with secrets and environment-specific values as
`${VARIABLE}`. Add new variable names to `api/.env.example` with no secret values
and tell the user which to set in the ignored `api/.env`. Never write a
secret value into a collection, `.env.example`, `.env`, a commit or a PR; check
`git check-ignore -q api/.env` first and add the ignore rule when it fails.

## Output

What changed and why (per file), verification commands with actual results,
risks and uncovered edge cases, incomplete work and decisions that need a human.
Exit zero or truncated output does not prove a check ran: read the full
diagnostics. Never report a negative result ("none", "not found", "no
leftovers") from a command without confirming its exit status: a failed glob or
syntax error can abort a check with empty output without proving absence.
Report passed, failed and not-run checks separately; pending, skipped or not-run
checks are never passing.

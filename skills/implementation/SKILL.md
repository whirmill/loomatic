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
3. A behavioral change's tests come from a separate test-author lane of another
   vendor (orchestration's "Test authoring"): as its implementer write none,
   except declared mechanical re-pins or spec-change edits in test-only commits,
   and never weaken, skip or delete its tests (disputes go to the coordinator).
   As the test author, or a lone root that says so in the PR (a root session
   that cannot start a lane: no `REX_BLOCK`, no `HERDR_ENV=1`; never a
   coordinator that could delegate), write hermetic
   tests from the spec and kill-check them: each fails by assertion (not an
   import or collection error) on the base or a named mutation and passes on
   the head. Exemptions are closed and declared in the PR (forge-pr-workflow).
4. Validate with the repository's real commands (build, lint, tests, including new
   ones) and review the diff for scope and unsafe defaults. A plausible patch or
   two smoke runs are not enough.
5. Do not invent unspecified product or design decisions: implement the obvious
   part and ask the precise question.

Pair with a domain skill when relevant (modern-python, database-workflow,
frontend-design); skills do not load each other automatically.

## Focused checks

`python3 <skill-dir>/scripts/focused_checks.py` runs the generic checks of the
changed files (shell, YAML, TOML, workflows; `--help`) and lists passed, failed
and not run. Add the project's own: Python's uv workflow (`uv run --locked ...`
when uv.lock exists, no implicit dependency updates), the consumer's validation
of a config, build and tests. A repeated structural edit: list the sites with `ast-grep run -p '<pattern>' -l <lang>
--files-with-matches`, then without that flag (it cannot be combined with
`-U`) preview with `-r '<fix>'` and apply with `-r '<fix>' -U`; review the
diff. Do not install extra scanners, dependencies or paid services just to
polish a patch.

## Output

What changed and why (per file), verification commands with actual results,
risks and uncovered edge cases, incomplete work and decisions that need a human.
Exit zero or truncated output does not prove a check ran: read the full
diagnostics. Never report a negative result ("none", "not found", "no
leftovers") from a command without confirming its exit status: a failed glob or
syntax error can abort a check with empty output without proving absence.
Report passed, failed and not-run checks separately; pending, skipped or not-run
checks are never passing.

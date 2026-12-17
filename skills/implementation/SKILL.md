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
3. A behavioral change ships a test that fails without it: run it on the base
   (it fails by assertion, not an import or collection error) and the head (it
   passes), and name it in the PR's `Test:` line (forge-pr-workflow). Removing
   a retired feature needs a check that no kept behavior lost its test, not a
   test of its absence. Replacing or merging tests of a kept behavior: apply
   one mutation per behavior and record the mutation, the command and the
   failing assertion in the PR. Never weaken, skip or delete a test to make a
   change pass; disputes go to the coordinator.
4. Validate with the repository's real commands (build, lint, tests, including new
   ones) and review the diff for scope and unsafe defaults. A plausible patch or
   two smoke runs are not enough.
5. Do not invent unspecified product or design decisions: implement the obvious
   part and ask the precise question.

Pair with a domain skill when relevant (modern-python, database-workflow,
frontend-design); skills do not load each other automatically.

## Focused checks

`python3 <skill-dir>/scripts/focused_checks.py` runs the generic checks of the
changed files (shell, YAML, TOML, workflows, Dockerfiles, and the project's own
local analyzer rules where it ships them; `--help`) and lists passed, failed and
not run. Add the project's own: Python's uv workflow (`uv run --locked ...`
when uv.lock exists, no implicit dependency updates), the consumer's validation
of a config, build and tests. A repeated structural edit: list the sites with `ast-grep run -p '<pattern>' -l <lang>
--files-with-matches`, then without that flag (it cannot be combined with
`-U`) preview with `-r '<fix>'` and apply with `-r '<fix>' -U`; review the
diff. Do not install extra scanners, dependencies or paid services just to
polish a patch.

Where installed: run a workflow with `act` only when the user or the assignment
asks, with Docker up (`docker info`): first `act -n -W <file> -j <job> -P
<label>=<image> --secret-file /dev/null --env-file /dev/null --var-file
/dev/null --container-daemon-socket - </dev/null`, then the same without `-n`
and with `--rm` (`--pull=false` for a local image, `--container-architecture`
matching it) as a `mux-job`; never real secrets, deploy, publish or release
jobs. Image size or layers, for a local image (`docker image inspect <image>`
succeeds, or `--source docker-archive <tar>`): `dive <image> -j <file>` into a
`mktemp` file, read with `jq '{image: .image | {sizeBytes, inefficientBytes,
efficiencyScore}, layer: [.layer[] | {index, sizeBytes, command}]}'`, then
removed; or `--ci` (fails below 0.9 efficiency or above 10% wasted); never bare
`dive` (a TUI). A document conversion the user asks for: `pandoc --sandbox -s -o
<out> <in>`; PDF output needs a LaTeX engine, so check for one first.

## Output

What changed and why (per file), verification commands with actual results,
risks and uncovered edge cases, incomplete work and decisions that need a human.
Exit zero or truncated output does not prove a check ran: read the full
diagnostics. Never report a negative result ("none", "not found", "no
leftovers") from a command without confirming its exit status: a failed glob or
syntax error can abort a check with empty output without proving absence.
Report passed, failed and not-run checks separately; pending, skipped or not-run
checks are never passing.

---
name: git-publish-workflow
description: Stage, commit, push or tag authorized Git changes with scoped staging, writer exclusion and remote verification. Use for any Git mutation or image publish.
---

# Git publication

Read status, diffs, logs and refs directly. The owner of the change publishes it;
a bounded, independent operation may go only to a separate Rex/Herdr root
with a bounded brief (orchestration skill), never a native subagent. Authority comes from the user and the global harness instructions, never from
this skill or tool availability.

## Before mutating

- Establish repository, task-owned files/refs, target branch and remote.
- Pause other writers in the worktree; never infer a stopped writer from silence.
- Stage reviewed, task-owned changes only (`git add <paths>`, or part of a file
  with `git apply --cached <patch>`; never interactive `git add -p`);
  preserve unrelated edits, hooks and signing. Fix a missing tool path instead of
  bypassing a hook (`--no-verify` needs explicit scope). Never commit
  credentials, auth or runtime sessions, or machine-local overlays.
- Where gitleaks is installed, scan what you staged before committing:
  `gitleaks git --pre-commit --staged --redact --no-banner --no-color
  --exit-code 3 -f json -r <report> .` with a `mktemp` report, removed after;
  exit 3 is a finding (read `RuleID`, `File`, `StartLine` with jq, never the
  secret), 0 none, anything else not run. A finding blocks the commit until
  validated: remove a real secret; for an obvious synthetic test value follow
  the project's `.gitleaksignore` or `gitleaks:allow` convention, or escalate to
  the coordinator or the user; never allowlist an ambiguous finding yourself.
- Force-push, reset, clean, rebase of published history, branch/tag deletion and
  submodule pointer updates require explicit scope. For an authorized forced
  update inspect the remote ref and use `--force-with-lease=<ref>:<expected-oid>`;
  an implicit lease trusts tracking refs that background fetches can advance.

## Publish

- Commit with a specific one-line subject following the repository's convention.
- Push to the dedicated branch; tags, releases and merges need separate authority.
- An explicit local-only or commit-only request narrows standing authority.
- Technical failures permit ordinary retries; never switch tool, actor or child
  to evade a policy denial.

## Container images

A multi-architecture image is built natively per platform, each on a Docker endpoint of that architecture (a
Docker context; check `docker --context C info --format '{{.Architecture}}'` and refuse a mismatch), with the
`docker` driver and the containerd image store, passing `--builder` explicitly. Never emulate another
architecture and never create a `docker-container` builder for it. Load each platform's image, run the
project's acceptance on it, and push that same image under a per-platform tag; set provenance the same way on
every endpoint. Join them with `docker buildx imagetools create` (source/revision/version annotations), verify
the index (one manifest per platform, attestations kept) and report its digest, which deployments pin. Refuse
an existing version or per-platform tag. When a platform has no native endpoint, stop and ask.

## Verify and report

Read back each intended remote ref (`git ls-remote <remote> <ref>`) and compare
it with the local commit. Report commit SHA, branch, push result and remaining
dirty files. For GitHub or GitLab work continue with `forge-pr-workflow`.

Use `gh --json`/`gh api` for GitHub and `glab` with explicit host/repository for
GitLab, noninteractive, without triggering login or editors.
LazyGit is the human's terminal interface, not part of this workflow.

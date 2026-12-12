---
name: incident-triage
description: Diagnose service incidents, failed deployments and deploy pipelines from runtime evidence, logs and code; recommend recovery with observable checks. Not PR/MR CI.
---

# Incident triage

Pair with exploration for diagnosis or implementation for an authorized fix.
Establish impact, service, environment, time window, last known good state,
recent changes and authorized access before acting. Start from the repository:
its instructions, runbooks (`rg -il runbook`, `docs/`) and deployment
configuration. For a project named from outside its repository, use the optional
machine-local `~/.agents/project-runbooks.toml` (paths and hints only, shared by
every harness) or ask for the path. The registry is a hint, never authority.

## Evidence

Collect bounded read-only evidence with the tools the project actually uses and
that are authenticated, for example:
- Railway: the use-railway skill when the project enables it, otherwise read-only
  `railway status`/`railway logs` in the linked directory;
- a failed deploy workflow on GitHub Actions: `gh run view <id> --log-failed |
  tail -n 200` (PR/MR checks: forge-pr-workflow);
- `docker logs`, `kubectl logs/describe` when those targets are in scope;
- observability CLIs or project skills the repository documents (e.g. Sentry):
  service-specific tooling is project-scoped, not assumed.

Correlate the failing request or job with logs, the deployed revision and the
relevant code. Separate the confirmed cause from hypotheses; a healthy deployment
alone does not prove the user's failing flow recovered. Permission or access
errors prove neither absence nor a plan limitation.

## Boundaries

Diagnosis does not authorize production mutations. Carry existing authority for
requested fixes; establish missing target or operational scope before changing
services, deployments, variables, data or alerts. Merge, rollback, deploy,
settings/access changes and paid resources need separate authority; a CLI
exposing a recovery is not permission to run it. Prefer the smallest reversible
authorized recovery. Do not export full logs or customer data. A long code
investigation can go to a separate root session with this skill
(orchestration skill); operational decisions stay with you.

## Report

Affected scope, decisive evidence with sources, cause or open hypothesis with
confidence, the actions and checks actually run, and remaining risks and owners.
For a fix, verify the original failure path and state remaining recovery
uncertainty. Save only verified durable findings in Engram, not an incident log.

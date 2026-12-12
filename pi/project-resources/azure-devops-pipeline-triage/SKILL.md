---
name: azure-devops-pipeline-triage
description: Diagnose failed Azure DevOps pipeline runs (dev.azure.com builds, azure-pipelines*.yml, deployment and database restore jobs) by correlating run timelines and logs with the repository YAML.
---

# Azure DevOps pipeline triage

## Workflow

1. Start from the run/log evidence you have and its source revision. From an
   Azure DevOps URL extract organization, project, `buildId`, job id `j` and
   task/timeline record id `t`.
2. Fill material gaps with the authenticated Azure CLI (`azure-devops` extension).
   Always pass the organization explicitly (`--org https://dev.azure.com/<org>`)
   and never set global `az devops configure --defaults`. `az pipelines` takes
   `--project`; `az devops invoke` takes the project only in `--route-parameters`.
   Use `-o json` and `--query` to keep output small:
   - `az pipelines runs show --id <buildId> --org <org-url> --project <project> -o json`
   - `az devops invoke --org <org-url> --area build --resource timeline --route-parameters project=<project> buildId=<buildId> --api-version 7.1 -o json`
   - for a failing record with `log.id`: `az devops invoke --org <org-url> --area build --resource logs --route-parameters project=<project> buildId=<buildId> logId=<logId> --api-version 7.1 -o json`
3. If the CLI is not authenticated, report it; do not run interactive login or
   put tokens in commands or the transcript.
4. Identify the failing stage/task, source revision and first decisive error.
   For retried tasks include `previousAttempts` and their logs.
5. Correlate with the matching pipeline YAML, templates and scripts. Missing
   remote access need not block an authorized local fix supported by evidence;
   state what remains unverified.

This is a project skill: a delegated root does not get it unless its project
installs it. For a long log investigation delegate only to a separate read-only
Rex/Herdr root (orchestration skill) whose brief carries the extracted logs,
YAML paths and question; you keep decisions about pipeline runs and target
environments.

## Database restore checks (PostgreSQL)

- Without `--exit-on-error`, `pg_restore` continues after SQL errors and reports
  their count at the end; keep the restore log and exit status.
- `pg_restore --clean` does not prove a clean target: drops can fail on
  dependencies. Look for `cannot drop constraint`, `cannot drop table`,
  `relation already exists`, `duplicate key value`, `multiple primary keys`.
- Check whether the pipeline resets the target (`DROP SCHEMA public CASCADE`,
  `DROP DATABASE`/`createdb`, a cleanup stage or job template) and whether that
  cleanup is actually wired into the pipeline that ran, not only a manual one.
- A failed restore may have applied earlier commands: establish the actual target
  state before replay or cleanup. Reset only a target confirmed disposable, with
  explicit authorization; on shared or production targets inspect dependencies
  and restore scope instead. Editing pipeline files does not authorize running
  cleanup.

## Output

Lead with confirmed run/log evidence and its source, then the repository wiring
that explains it, the likely fix or next action, and unverified hypotheses. Keep
run IDs, log IDs, file paths and line numbers concrete. Running, retrying or
cancelling pipelines needs explicit authority.

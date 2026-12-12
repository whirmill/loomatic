## Forge

Implementation in a GitHub/GitLab repository carries standing authority to
create or reuse an issue (outcome, acceptance criteria), commit and push
task-owned files on a dedicated branch, and open an early draft PR/MR linked
both ways, unless the user limits it to local-only, read-only or draft-only.
A delegated root carries only the forge authority its assignment grants.
The owning repository holds issues and PRs; other remotes are push-only
mirrors under the repository's push policy. Ready promotion, merge, deploy,
release, tags, mirror pushes the repository does not define, human review
requests, approvals, resolving comments, settings or access changes, purchases,
production data writes and force, reset or branch deletion need separate
authority. Close issues only after verified merge. Issue/PR/Project status
steps: `forge_task.py` (forge-pr-workflow skill).

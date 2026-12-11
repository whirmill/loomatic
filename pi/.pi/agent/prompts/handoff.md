---
description: Write or update a resumable handoff for the current work
argument-hint: "[slug]"
---
Write or update `docs/work/${1:-<short-slug>}.md` in the current repository with a
short "Current checkpoint" section, then older evidence below it:

- outcome, acceptance criteria and non-goals;
- issue/PR links (they stay the shared truth; do not copy their content);
- authority and side-effect limits granted so far;
- working directory, branch and worktree;
- active writers, Rex or Herdr lanes (root sessions) or other processes, with owners;
- verification evidence and unresolved findings;
- blockers and the next concrete action.

Never include secrets or sensitive payloads. Do not commit or publish the file
unless the user asks.

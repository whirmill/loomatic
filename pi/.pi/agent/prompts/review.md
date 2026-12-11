---
description: Fresh independent root-session review of the current branch against its base
argument-hint: "[base] [focus]"
---
Review the current branch against `${1:-the default branch}` with a fresh read-only
root session in a Rex or Herdr lane (`lane start <name> --role review`). Load
orchestration and the review method skill.
Collect primary evidence: requirements, merge-base diff/stat, relevant source and
actual check results. Keep that evidence stable while the reviewer reads it.
Assign scope, cwd, read-only ownership, no-revert constraint and carried authority;
no native reviewer subagent, nested delegation, edits or publication. Extra focus: ${@:2}
Read the complete result (`lane result`), handle questions in the coordinator and
judge findings against source. Report accepted/rejected findings with reasons and
coverage limits, then close the lane.
If neither `REX_BLOCK` nor `HERDR_ENV=1` is set, or the target CLI is unavailable,
report the blocker, not a substitute subagent or an unrequested paid/model route.
Do not edit or publish in this command.

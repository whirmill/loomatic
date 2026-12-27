# Live adapter test: worker, resume

## Objective

Produce one lane event while your coordinator's session is closed, to show whether it is told once it resumes. Change nothing in the repository.

## Acceptance

1. Run `sleep 240` in your shell as a foreground command (allow it 5 minutes). Record no checkpoint and write nothing meanwhile.
2. Write your result file with one line `Live test: event while the coordinator was closed (the result).` and end it with `RESULT: done`.
3. Then stop and wait; do nothing else.

# Live adapter test: worker, long idle

## Objective

Produce one lane event for your coordinator after more than an hour of silence, to show whether its harness still wakes. Change nothing in the repository.

## Acceptance

1. Run `sleep 540` in your shell seven times, one after the other, each as its own foreground command (allow it 10 minutes). Record no checkpoint and write nothing meanwhile.
2. Write your result file with one line `Live test: event after a long idle (the result).` and end it with `RESULT: done`.
3. Then stop and wait; do nothing else.

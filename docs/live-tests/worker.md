# Live adapter test: worker

## Objective

Produce two lane events for your coordinator, spaced in time, to show whether its harness receives them without any wait armed. Change nothing in the repository.

## Acceptance

1. Run exactly: `lane checkpoint --kind question "Live test: first event (a checkpoint). No answer is needed; keep going."`
2. Run `sleep 60` in your shell and wait for its end. If your harness moves it to the background, do nothing until it tells you that the command ended. Never write the result before.
3. Write your result file with one line `Live test: second event (the result).` and end it with `RESULT: done`.
4. Then stop and wait; do nothing else. A message from your coordinator meanwhile needs no answer: carry on.

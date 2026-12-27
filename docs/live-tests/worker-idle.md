# Live adapter test: worker, long idle

## Objective

Produce one lane event for your coordinator after more than an hour of silence, to show whether its harness still wakes. Change nothing in the repository.

## Acceptance

1. Run `sleep 240` in your shell sixteen times, one after the other, each as its own foreground command (allow it 5 minutes): start the next only once the one before has ended. If your harness moves it to the background, do nothing until it tells you that the command ended. Record no checkpoint and write nothing meanwhile, and count the sleeps.
2. Write your result file with one line `Live test: event after a long idle (the result).` and end it with `RESULT: done`.
3. Then stop and wait; do nothing else.

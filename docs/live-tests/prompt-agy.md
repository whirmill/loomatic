# Live test: Antigravity

Live test of the Loomatic lane event adapter for this harness, requested by the user. You are a root coordinator in Rex or Herdr; load the orchestration skill. Work in this checkout of the Loomatic repository and change no file of it.

1. `lane start live-agy-w --role editor --cwd "$PWD" --local`
2. `lane brief live-agy-w --task docs/live-tests/worker.md --read-only`
3. Copy into your report the `agy listener:` line that `lane start` printed (started, alive, or none and why), and start no listener yourself. Then send with `lane send live-agy-w --brief --no-wait`.
4. Then end your turn and arm nothing: no `lane wait`, no `lane watch`. The two events (a checkpoint, then the result about a minute later) must reach you by themselves.
5. When the checkpoint event arrives, stay busy in the same turn until the result arrives: run `sleep 8` with `run_command` again and again, one call after the other, each waited for in the foreground (`WaitMsBeforeAsync` 10000), about ten calls, fifteen at most. One long sleep does not do: agy moves a command to the background after 10 seconds at most, and the result would then reach an idle session. The result must come between two of these calls; stop them when it does. If the fifteenth ends without it, note that and end your turn.
6. When the result arrives: `lane result live-agy-w`, then `lane close live-agy-w --wait`.
7. Write `~/.local/state/loomatic/live-tests/report-agy.md` (create the directory), beginning with this harness's version and the date: for each event, when and how it reached you (time, the first words of the message, whether it woke you while idle or came in mid-turn), whether you had to arm anything, anything unexpected or any error. End the file with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then tell the user that the report is written.

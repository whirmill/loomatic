# Live test: Codex

Live test of the Loomatic lane event adapter for this harness, requested by the user. You are a root coordinator in Rex or Herdr; load the orchestration skill. Work in this checkout of the Loomatic repository and change no file of it.

1. `lane start live-codex-w --role editor --cwd "$PWD" --local`
2. `lane brief live-codex-w --task docs/live-tests/worker.md --read-only`
3. Copy into your report the `codex listener:` line that `lane start` printed (started, alive, or none and why). Then send with `lane send live-codex-w --brief --no-wait`.
4. Then end your turn and arm nothing: no `lane wait`, no `lane watch`. The two events (a checkpoint, then the result about a minute later) must reach you by themselves.
5. When the checkpoint event arrives, run `sleep 90` in your shell and wait for its end in the same turn, so that the result arrives while you are busy.
6. When the result arrives: `lane result live-codex-w`, then `lane close live-codex-w --wait`. No notice that arrives after `lane close` may name a command that fails on the closed lane (#604): run the command any such notice names (`lane status live-codex-w` works on a closed lane; `lane read` does not) and note whether it worked.
7. Write `~/.local/state/loomatic/live-tests/report-codex.md` (create the directory), beginning with this harness's version and the date: for each event, when and how it reached you (time, the first words of the message, whether it woke you while idle or came in mid-turn), whether you had to arm anything, any notice after the close and whether the command it named worked, anything unexpected or any error. End the file with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then tell the user that the report is written.

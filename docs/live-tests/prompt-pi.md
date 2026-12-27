# Live test: Pi

Live test of the Loomatic lane event adapter for this harness, requested by the user. You are a root coordinator in Rex or Herdr; load the orchestration skill. Work in this checkout of the Loomatic repository and change no file of it.

1. `lane start live-pi-w --role editor --cwd "$PWD" --local`
2. `lane brief live-pi-w --task docs/live-tests/worker.md --read-only`
3. Send the brief with the `lane_wait` tool (lane live-pi-w, brief: true): the tool should answer that no wait is needed because your listener follows the lane.
4. Then end your turn and arm nothing: no `lane wait`, no `lane watch`. The two events (a checkpoint, then the result about a minute later) must reach you by themselves.
5. When the checkpoint event arrives, run `sleep 90` in your shell, so that the result arrives while you are busy.
6. When the result arrives: `lane result live-pi-w`, then `lane close live-pi-w --wait`.
7. Write `~/.local/state/loomatic/live-tests/report-pi.md` (create the directory), beginning with this harness's version and the date: for each event, when and how it reached you (time, the first words of the message, whether it woke you while idle or came in mid-turn), whether you had to arm anything, anything unexpected or any error. End the file with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then tell the user that the report is written.

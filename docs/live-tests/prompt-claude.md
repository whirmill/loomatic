# Live test: Claude Code

Live test of the Loomatic lane event hook for this harness, requested by the user. You are a root coordinator in Rex or Herdr; load the orchestration skill. Work in this checkout of the Loomatic repository and change no file of it.

Arm nothing in the whole test: no `lane wait`, no `lane watch`, no background command. Every event must reach you by itself, through the managed hook. If a line of `lane` or of a hook tells you to arm a wait, do not: copy it into your report, and go on. If an event has not come when you are next prompted, that is a failure to report, not to work around.

Keep notes for the report as you go, in `~/.local/state/loomatic/live-tests/report-claude.md` (create the directory; begin it with `claude --version` and the date). For each event: the time (`date`), the first words of the message, and whether it woke you while idle or came in mid-turn.

**Idle and busy**

1. `lane start live-claude-w --role editor --cwd "$PWD" --local`
2. `lane brief live-claude-w --task docs/live-tests/worker.md --read-only`
3. `lane send live-claude-w --brief --no-wait`, then end your turn. The checkpoint must wake you while idle.
4. When it arrives, run `lane send live-claude-w "Received; carry on." --no-wait`, then `sleep 90` as a foreground command, so that the result arrives while you are busy. Note whether it came in the same turn once the sleep ended (the hook armed by that send) or as a new turn right after this one (the hook armed at the turn's end). If it did not come in the same turn, end the turn.
5. When the result arrives, run `lane result live-claude-w`.

**A long idle**

6. `lane brief live-claude-w --task docs/live-tests/worker-idle.md --read-only`, then `lane send live-claude-w --brief --no-wait`, and end your turn. The result comes after a little over 64 minutes and must wake you.
7. When it arrives, note how long you were idle and run `lane result live-claude-w`.

**Resume**

8. `lane brief live-claude-w --task docs/live-tests/worker-resume.md --read-only`, then `lane send live-claude-w --brief --no-wait`.
9. In the same turn, ask the user (as plain text, not with your question tool) to do this now: leave this session with `/exit`, wait five minutes, start it again in the same pane with `claude --resume` and this session, and type nothing. Then end your turn. The worker writes its result after four minutes: if it wakes you before the user has left, note it and repeat step 8 and this one.
10. The result was written while you were closed. After the resume it must wake you with no prompt from the user. Note how long after the resume it came, then run `lane result live-claude-w`.

**End**

11. `lane close live-claude-w --wait`.
12. Finish the report: each event as above, every line that told you to arm a wait, any event that was missing or told twice, anything unexpected or any error. End the file with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then tell the user that the report is written.

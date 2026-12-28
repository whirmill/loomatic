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

**A killed waiter**

The user stops the hook's process while you are idle, not you. This part shows what brings you back once nothing waits for your lanes.

8. Run `lane status` and note your pane's id (`own pane: <id>`). Then `lane brief live-claude-w --task docs/live-tests/worker-resume.md --read-only` and `lane send live-claude-w --brief --no-wait`: the result comes after about four minutes.
9. In the same turn, ask the user (as plain text, not with your question tool) to do this, with your pane's id filled in, and then end your turn:
   - within three minutes, in another pane on this machine: `lane status --all`, and take the pid from the line `listener of <your pane's id>: alive (pid N, ...)`;
   - `ps -p N -o pid=,command=` must show `rewake --claude`; if it does not, stop here and tell you so. Then `kill N`: that one pid, never a kill by name, which would end the waits of other sessions too;
   - `lane status --all` again: that line must be gone;
   - type nothing here for ten minutes, and note any notification that comes meanwhile, with its time and text;
   - then type here `The ten minutes are over`, with the time of the kill and what was seen.
   If the result wakes you before the user's message, note the time and whether the kill came first. If it did not, repeat steps 8 and 9.
10. At the user's message, run no `lane` command, and name none in what you write or print (a shell call that names `lane start` or `lane send`, in the call or its output, starts the hook too): write into the report the times, the notifications, and whether anything woke you between the kill and that message. Then end your turn.
11. That turn's end must start the hook again, and the result, written long before, must wake you at once. Note how long after the turn's end it came, then run `lane result live-claude-w`.
12. Write into the report what brought you back, one line each:
    - the kill itself: expected not to wake you (a stopped waiter exits 0, silently);
    - the 240-minute bound: it belongs to the killed process and ended with it, so it brings nobody back. Say so, do not wait for it;
    - the lane guard: on Herdr a notification to the user that the lane has a result nobody is waiting for, which does not wake you; on Rex none;
    - the next turn's end, here after the user's message: expected to be the one that does.

**Resume**

13. `lane brief live-claude-w --task docs/live-tests/worker-resume.md --read-only`, then `lane send live-claude-w --brief --no-wait`.
14. In the same turn, ask the user (as plain text, not with your question tool) to do this now: leave this session with `/exit`, wait five minutes, start it again in the same pane with `claude --resume` and this session, and type nothing. That needs the pane's shell: if the pane ran `claude` as its own command (no shell left after `/exit`), say so, and the user resumes it in a new pane of a shell instead. Then end your turn. The worker writes its result after four minutes: if it wakes you before the user has left, note it and repeat step 13 and this one.
15. The result was written while you were closed. After the resume it must wake you with no prompt from the user. Note how long after the resume it came, then run `lane result live-claude-w`.

**A resume in another pane**

A session resumed in a new pane, its old pane gone, is told once of the lanes it started there and adopts none (#601).

16. Run `echo "$CLAUDE_CODE_SESSION_ID"` and `lane status`, and note the session id and your pane's id. `live-claude-w` is idle and its result read: nothing of it is due.
17. In the same turn, ask the user (as plain text, not with your question tool) to do this now, with the session id filled in, and then end your turn: open a new pane on this machine with an interactive shell in this checkout (as the first one was opened); close this pane itself, not only this session (`/exit` leaves the pane, and a pane that still lives is not gone); in the new pane run `claude --resume <session id>` (never `--fork-session`, which makes another session) and type nothing.
18. After the resume, with no prompt from the user, one message must wake you: it names `live-claude-w` and the commands that work by name (`lane result`, `lane read`, `lane close`). Copy its lines into the report, with how long after the resume it came. Then run `lane status --all`: `live-claude-w` must still be bound to the old pane noted in step 16, shown `orphaned (coordinator pane <that id> gone)`; it was not adopted.
19. In the same turn, ask the user (as plain text, not with your question tool) to leave this session with `/exit`, run `claude --resume <session id>` again in the same new pane, wait two minutes, then type `Resumed again`. Then end your turn. At that message, write into the report whether anything about `live-claude-w` came between the second resume and it: expected nothing.

**End**

20. `lane close live-claude-w --wait` (by name, from the new pane).
21. Finish the report: each event as above, every line that told you to arm a wait, any event that was missing or told twice, anything unexpected or any error. End the file with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then tell the user that the report is written.

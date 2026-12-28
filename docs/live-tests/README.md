# Harness live tests

Four checks by hand, one per harness, that a coordinator gets its lanes' events with no wait armed
([who waits, per harness](../orchestration.md#4-sending-waiting-and-watching)). The repository's tests run the adapters
against fakes; these run the installed harness.

**When:** at every pin bump of a harness CLI in `installer/mise.toml`, all four, whichever harness moved: the other
tests' lanes may run in it. Also after a change to an adapter (`lane rewake`, a listener, Pi's
`listener.ts`), at least for its harness.

| Harness | Prompt | Lane it starts | What it checks |
|---|---|---|---|
| Claude Code | [prompt-claude.md](prompt-claude.md) | `live-claude-w` | the managed hook: idle, busy, a long idle, a killed waiter, `--resume`, a resume in another pane |
| Codex (shared app-server) | [prompt-codex.md](prompt-codex.md) | `live-codex-w` | the listener `lane start` ensures: idle, busy |
| Pi | [prompt-pi.md](prompt-pi.md) | `live-pi-w` | the extension's listener: idle, busy |
| Antigravity | [prompt-agy.md](prompt-agy.md) | `live-agy-w` | the listener `lane start` ensures: idle, busy |

## Procedure

You open the sessions: a harness's own session is what is tested, so no lane and no script stands in for it.

1. On the bump's branch, install it (`installer/sync install --yes`) and check the version (`claude --version`, `codex
   --version`, `pi --version`, `agy --version`). A session opened before the install still runs the old one.
2. For each harness, open a new root session in its own Rex or Herdr pane, in a checkout of this repository that holds these
   files: interactive, in no lane, with no other open lane of that pane. They can run side by side. Open the pane with an
   interactive shell and start the harness inside it (`rex run ... -- zsh -il`, then `claude`; on Herdr a new pane's
   shell), never as the pane's own command (`rex run ... -- claude`): a step that leaves the harness (Claude Code's `/exit`,
   then `claude --resume` in the same pane) needs the shell still there.
3. Paste one line, with the harness's file name:

   ```text
   Read docs/live-tests/prompt-claude.md and carry it out.
   ```

4. Leave the session alone until it tells you that its report is written: a prompt of yours starts a turn, which hides
   whether the event woke it. Claude Code's asks you for three things: to stop its waiting process from another
   pane (step 9 of its prompt), to leave and resume it (step 14), and to close its pane and resume it in a new one, twice
   (steps 17 and 19).
5. Read the reports, `~/.local/state/loomatic/live-tests/report-<harness>.md`. They stay on that machine, never in the
   repository, and the next run replaces them.
6. In the bump's pull request, write one line per harness: its version, the date, passed or failed, and what failed.

Each test starts one `editor` lane by the machine's routing table and runs [worker.md](worker.md) in it, so it uses the
quota of the harness and of that route. Codex, Pi and Antigravity take a few minutes, Claude Code under two hours:
its long idle is 64 minutes of [worker-idle.md](worker-idle.md), and [worker-resume.md](worker-resume.md) writes its result
while the session is closed.

No worker sleeps longer than 240 seconds at a time. A worker on Antigravity has each sleep moved to the background after 10
seconds, sits idle and is woken at its end: below `LANE_IDLE_GRACE_S` (300 seconds) that idle spell is no event, so the
coordinator hears nothing before its time.

## What passes

A harness passes when its report shows all of these, and ends with `RESULT: done`:

- every event of the lane reached the session once: none lost, none told twice;
- the session armed nothing: no `lane wait`, no `lane watch`, no listener started by hand;
- the events of an idle session started a turn with no prompt of yours (but for the killed waiter's);
- the event of a busy session did not interrupt the running command, and came at the latest right after that turn;
- Claude Code also: the wake after the long idle; after its waiter was killed, the event at the end of the next turn, none
  lost; the wake after `--resume` for a result written while it was closed; and, resumed in another pane after its own
  was closed, one message naming `live-claude-w` with `lane result`, `lane read` and `lane close`, the lane left
  orphaned to the old pane (not adopted), and nothing about it on the second resume.

`RESULT: done` says that the steps ran, not that they passed: compare the report with this list. After a failure the pin
does not merge: open an issue with the harness's version and the report's lines about that event (no other transcript), and
keep the old pin.

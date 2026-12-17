"""What the lane engine prints: help, the standing rules of a brief, fixed guidance.

The texts name `lane`; tool_words() renders the launcher's multiplexer (Rex, Herdr, or "Rex or Herdr" with none
chosen) into them.
"""
from __future__ import annotations


def tool_words(text: str) -> str:
    """`text` as this process prints it: the launcher's multiplexer (Rex, Herdr, or "Rex or Herdr" with none
    chosen) instead of "Herdr" in "delegated Herdr lanes" and "Herdr lane <"."""
    from .backend import launcher_label  # the backends import state, which imports nothing of texts
    label = launcher_label()
    return text.replace("delegated Herdr lanes", f"delegated {label} lanes").replace("Herdr lane <", f"{label} lane <")


def engine(its: bool = False) -> str:
    """The lane engine as a message names it on another machine (not a command to run): "the lane engine"
    ("lane engine" after "its")."""
    return "lane engine" if its else "the lane engine"


USAGE = """Start, send to, wait for, list and close delegated Herdr lanes.

Each command's flags and rules: `lane <command> --help`. What several share: `lane help <topic>`
(machines, async, result-file, checkpoints, wakers, state, usage-log). `lane help all` prints
everything, with every command's synopsis (to search it).
"""
# Every command's flags at a glance: `lane help all` only (`--help` stays a short index).
SYNOPSIS = """  lane start  <name> (--kind agy|claude|codex|pi | --role R [--route N | --no-fallback]) --cwd PATH
                    [--model M] [--effort E] [--machine M] [--wt-branch B [--base REF] [--share-cwd]]
                    [--resume SESSION] [--force]
  lane send   <lane> (<text> | --file PATH | --brief) [--timeout-min N] [--foreground | --thread ID]
                    [--new-result] [--close-on-done] [--no-wait]
  lane wait   <lane>        [--timeout-min N] [--foreground | --thread ID] [--close-on-done]
  lane watch  <lane>... [--timeout-min N] [--foreground | --thread ID]
  lane checkpoint (<text> | --file PATH)     (run by a lane, in its own pane)
  lane close  <name>... [--wait [--timeout-min N]]
  lane reroute <name> [--route N] [--reason TEXT]
  lane status [--all] [--json]
  lane read   <lane> [--lines N]
  lane result <lane> [--file PATH] [--lines N]
  lane put    <lane> <local-file> [--name NAME]
  lane brief  <lane> --task FILE (--writes WHAT... | --read-only) [--branch B] [--skill S]... [--check C]...
                    [--service RULE]... [--forge TEXT] [--result PATH]
  lane prune  [--days N] [--dry-run] [--json]
  lane quota  [list [--json] | mark ROLE|KEY [--hours N|--until TIME|--until-cleared] | clear [ROLE|KEY]]
  lane route  [ROLE] [--json]
  lane remote (pause [REASON] | resume | status [--json])
  lane help   [<topic>]
"""
READ_RESULT = "Read its result (lane result {lane}), else its pane (lane read {lane})."
# `lane <command> --help` ends with its text here; `--help` alone stays a short index.
COMMAND_HELP = {
    "start": """`start` checks the target CLI's login (Pi needs --model), opens a tab named <name> in your
workspace without focus, exports LOOMATIC_LANE=<name>, runs fresh main (`git-ff-default <cwd>`),
starts the root with full access and prints its model line: check it. Exit 3: a startup dialog
or sign-in, left untouched; read it in full. Claude, agy and Codex folder trust is answered only
for a checkout of the same origin this machine trusts.

--role writer|review|ops|coordinator takes kind, model and effort from the routing table and
walks its route chain (FALLBACK: names each skip); --route N takes entry N; --no-fallback,
explicit --model/--effort and --resume pin entry 1. [billing] is checked before the login.
--role coordinator starts a coordinator lane, as deep as LANE_MAX_DEPTH allows; only a root
or a coordinator lane starts lanes.

Lane names are unique: a recorded name or a live agent of that name is refused. The machine's
lane cap (LANE_HEAVY_LANE_BUDGET, see lane-heavy) refuses at the cap; --force lifts only it.
--wt-branch B [--base REF] starts in B's Worktrunk worktree; one writer per worktree
(--share-cwd for a read-only lane). --resume SESSION resumes that harness session.
--machine M runs it there (`lane help machines`). `start` arms no wait: then `send`.

Details: docs/orchestration.md#2-starting-a-lane, docs/orchestration.md#route-chain-and-quota-markers.""",
    "send": """`send` submits <text> (or --file PATH, a local file's text) and then waits like `wait`; a
stalled submission is reported, not resent, and still waited on. `--no-wait` only submits.
`--new-result` allocates a new result file (never given out before), names it in the prompt
and waits on it; `--brief` submits the brief once (exit 2 when its result file is already
there). Plain contact and addenda keep the assignment and its result file. A send whose pane
instance the multiplexer cannot tell is refused, nothing sent (exit 1). Use `send` for every
prompt or relayed reply and `wait` to re-arm.

Details: docs/orchestration.md#4-sending-waiting-and-watching, docs/orchestration.md#result-files.""",
    "wait": """The wait has two phases: up to 20 s for the lane to resume (skipped when the send's
submission was confirmed), then one bounded wait for idle, done or blocked. It waits on the
assignment's result file (none: it ends when the lane settles). A new wait of the same caller
(your pane, else --as NAME, else "default") on the same lane replaces the running one, which
exits 5: not an event, ignore it. Exit 4: a checkpoint or job notice, the lane still working.
A result already in your cursor is not given again; one given only to another caller is, marked "already
delivered before". --close-on-done
closes the lane at `RESULT: done` once idle (it needs a result file).

Details: docs/orchestration.md#4-sending-waiting-and-watching, docs/orchestration.md#outcomes.""",
    "watch": """`watch <lane>...` waits on several lanes in one command and ends at the first outcome
of any of them, at once (nothing is held or batched), each lane judged as `wait` does. Lanes on
other machines are watched there, one forwarded watch per machine. A closed lane is dropped.
It counts as armed for `status` and never replaces a lane's wait. Read all of the output: it
ends with `Summary (N events):`, a passive `Jobs:` line and the re-arm command. Exit 4 when
only checkpoints or job notices. Modes as for `wait`.

Details: docs/orchestration.md#watching-several-lanes, docs/orchestration.md#outcomes.""",
    "close": """`close` closes only panes that `start` recorded, verifies the pane is gone and never closes
a tab. It refuses a lane that is working or unknown; a FAILED lane (its harness's error line)
is settled and closes. --force closes either (logged `forced`). --wait first waits for it to
settle (default 10 min; Claude Code: a background command). A coordinator lane with lanes is
refused unless --cascade closes them first. A lane on another machine is closed there. Its
mux-jobs keep running: close lists them with their stop commands. The lane's directory moves
to the archive (`prune --help`).

Details: docs/orchestration.md#5-acceptance-and-cleanup.""",
    "reroute": """`reroute <lane>` restarts a lane that failed on its route's quota or credit limit on its
role's next route; nothing does it by itself. It needs a recorded quota failure (else --reason
TEXT), a --role lane and a later entry without a marker; a working lane is refused. It closes
the lane, starts the same name, role, cwd, worktree and machine from the next entry (--route N:
that entry) and resends its brief; the brief's result file must not exist yet. It arms no wait:
arm the one it prints. Exit 3 as `start`. Run it on the lane's coordinator machine.

Details: docs/orchestration.md#route-chain-and-quota-markers.""",
    "status": """`status` names your own pane ("own pane: <id> ..." or "own pane: unknown (<why>)"), then
your lanes and your workspace's orphans (--all: every record; --json), coordinator lanes' lanes
nested under them: pane, kind, state, armed wait, the result file's last line ("result unread"),
its situation, "not told yet:" and its last event, plus busy lane-heavy slots. Marks, each with
a `warning:` line naming the command to run (inside a lane: marks only):
  [WAITING FOR INPUT]  blocked on a dialog or question: read and answer it;
  [NO WAIT ARMED]      working or blocked with no wait on it;
  [IDLE, NO RESULT]    idle since its last send, no RESULT: line and no wait.

Details: docs/orchestration.md#5-acceptance-and-cleanup.""",
    "read": """`read` prints the lane's recent screen (--lines N) on the lane's machine. It is read-only and
runs inside a lane too. Prefer `lane result` for a lane's result.""",
    "result": """`result` prints the lane's result file (its assignment's, else --file PATH), read on the
lane's machine, last N lines (default 200), under a header: "complete" (a final RESULT: line),
"in progress" or "missing". A complete one is delivered to you: your next wait does not give it
again and `status` no longer calls it unread.""",
    "put": """`put` copies a local file (at most 1 MB) into the lane's directory on the lane's machine
(the source's name by default, or --name) and prints that path. `send --file` submits a local
file's text as the prompt itself.""",
    "brief": """`brief <lane>` writes the lane's assignment: your --task file (an Objective and an
Acceptance section) between the fields below and the standing rules every lane gets, with a new
result file. `lane send <lane> --brief` submits it and waits. Run it again for a follow-up task.
--writes names what the lane may change (repeat it), --read-only nothing but its result file;
--branch defaults to its --wt-branch, else its cwd's branch (a writer needs one); --forge is the
publication authority (default: local commits for a writer, none for a reader); --skill,
--check and --service are repeatable.

Details: docs/orchestration.md#3-assignment-result-file-and-checkpoints.""",
    "quota": """`quota` (or `quota list [--json]`) prints this machine's quota markers, keyed by kind and
model, each with its expiry; `start --role` skips a marked entry. A wait or watch sets one when
a lane's own harness fails it with a quota or credit error, `start` when its harness comes up on
one; it holds until the reset the message names, else LANE_QUOTA_HOURS (5) for a usage window,
24 h monthly, until cleared for credit. `quota` lists each marker's source (wait, watch, start
or mark; structured or screen) and the exact line. Recovery is `reroute <lane>`.
`quota mark <role|key> [--hours N | --until TIME | --until-cleared]` sets one by hand;
`quota clear [<role|key>]` removes one or all.

Details: docs/orchestration.md#route-chain-and-quota-markers.""",
    "route": """`route [ROLE]` shows this machine's route chains, read-only: each entry with its billing
verdict and quota marker, then the entry `start --role` would take now or why it would stop.
Logins are not checked. --json prints the same as JSON.

Details: docs/orchestration.md#the-routing-table.""",
    "prune": """`close` moves a lane's directory to <state dir>/.archive/<lane>-<generation>/ and removes
at most 20 archives older than LANE_PRUNE_DAYS. `prune [--days N]` removes every older archive
now; --dry-run (--json too) lists them. Nothing else is removed. An archive that is a link is
refused (exit 1). Per machine: run it where the archives are.

Details: docs/orchestration.md#lane-directories-and-prune.""",
    "remote": """`remote pause [REASON]` stops new remote lanes from or to this machine during a cutover
(no expiry; an unreadable marker is a pause too); commands on existing lanes and local starts
are never refused. `remote resume` lifts it, `remote status [--json]` prints it. Refused inside
a worker lane. Pause every participating machine before a cutover.

Details: docs/orchestration.md#cutover.""",
}
# What several commands share: `lane help <topic>`.
TOPICS = {
    "machines": """With --machine <label> (a saved machine of `mux hosts`) the lane runs there, in that
machine's own `lane`: each command is forwarded over SSH with one interface number (a machine
with another refuses before anything and names the machine to sync). The role is resolved here;
billing, login, --cwd (a path there) and the lane cap are checked there. This machine keeps a
pointer (<lane>/.meta/forward.json) and your cursors; the lane's records stay there. An
unreachable machine is reported, never treated as a lane result.

Details: docs/orchestration.md#9-lanes-on-other-machines, docs/orchestration.md#forwarding.""",
    "async": """Never `&`: a foreground `send`, `wait` or `watch` run as `... &` inside a compound shell
command refuses (exit 1, nothing sent): the harness wakes on the exit of the command it runs,
so such a wait wakes nobody. Run one command per lane (Claude Code: one run_in_background
command each). Not detected: `nohup`, `setsid`, interactive job control. A harness that ignores
SIGINT and SIGQUIT on every command sets LANE_ASYNC_OK=1. `send --no-wait` is not refused.

Details: docs/orchestration.md#4-sending-waiting-and-watching.""",
    "result-file": """The assignment's result file, not the lane state, ends a wait: its last non-empty line
starts with `RESULT: done` or `RESULT: BLOCKED <reason>` (Markdown marks and a closing fence
allowed). `send --new-result` allocates one, `send --brief` uses the brief's; the assignment
record keeps it, so re-armed waits wait on it too. A line already in the file at the send is no
result of it. After the line the lane gets up to 5 min to settle. A lane idle without it ends
the wait on its harness error line (failed) or after LANE_IDLE_GRACE_S (quiet), unless its own
background job runs: then after LANE_JOB_NOTICE_S a JOB NOTICE (exit 4).

Details: docs/orchestration.md#result-files, docs/orchestration.md#outcomes.""",
    "checkpoints": """Checkpoints hand a decision over mid-task without ending the lane's turn.
`lane checkpoint "<text>"` (or --file PATH), run by the lane in its own pane, records it with
--kind summary (default), question (the coordinator must decide) or alert (something broke or is
at risk); in a pane that is no lane: exit 1. Every kind wakes a wait or watch at once with
  Herdr lane <lane>: CHECKPOINT <text> (still <state>); re-arm: lane wait <lane> [...]
and exit 4 (shared only with a job notice). Act on it, then re-arm with the printed command. A
final RESULT: line wins and lists the checkpoints since the send.

Details: docs/orchestration.md#checkpoints.""",
    "wakers": """How the coordinator is woken:
  Claude Code  a run_in_background command (--foreground implied): its exit wakes the session.
  Pi           the lane_wait tool.
  Antigravity  pass --foreground: the command's exit returns its outcome.
  Codex        default: detaches and wakes the thread (--thread, default CODEX_THREAD_ID) with
               `codex queue` (shared app-server only), else a notification.
With no wait armed, Herdr's laneguard notifies instead.

Details: docs/orchestration.md#4-sending-waiting-and-watching.""",
    "state": """Each setting is read as LANE_<X>, its one name; the call bound also as MUX_CALL_S (after
LANE_CALL_S): LANE_MAX_DEPTH, LANE_CALL_S, LANE_IDLE_GRACE_S, LANE_PRUNE_DAYS, LANE_QUOTA_HOURS,
LANE_FORWARD_TIMEOUT_S, LANE_ASYNC_OK, LANE_FILE_BACKSTOP_S, LANE_JOB_NOTICE_S,
LANE_GUARD_SETTLE_S, lane-heavy's LANE_HEAVY_DIR, LANE_HEAVY_MAX and LANE_HEAVY_LANE_BUDGET;
every other bound is fixed. Every herdr call is bounded (its own --timeout
plus LANE_CALL_S, default 60 s), and so is every forwarded command.
One directory per lane, ${XDG_STATE_HOME:-~/.local/state}/lane/<lane>/: put and result files,
and in .meta/ its start record, log, checkpoints, pid markers, assignment record and cursors.

Details: docs/orchestration.md#lane-settings, docs/orchestration.md#state.""",
    "usage-log": """A machine's usage log, <state dir>/events.jsonl (rotated once to events.jsonl.1), has one
JSON line per start, send, armed wait or watch, delivered outcome and close, never a body,
prompt or brief. It is evidence for counting, never authority: the assignment record decides.
No lane command prints it: run the jq recipe on the lane's machine.

Details: docs/orchestration.md#reading-the-usage-log.""",
}
DIALOG_RULE = ("answer it only within the assignment, else it goes to the user with your question tool, quoted with "
               "its options; never a blind Enter")
# What a delegated root needs beyond its root contract, which already states English with the coordinator,
# delegation nesting only as deep as LANE_MAX_DEPTH allows, never reverting others' work, one writer, secrets handling,
# the report's content and the RESULT: line (a lane never loads the orchestration skill; a coordinator lane does,
# COORDINATOR_RULE).
STANDING_RULES = """\
- Write only what is listed above, your result file and checkpoints. Paid runs,
  model or provider changes and any step beyond the authority above need the
  coordinator's answer first.
- Run heavy local commands (pnpm/npm install, tsc or typecheck, lint, prisma
  generate, local builds when allowed) as `lane-heavy <command>`.
- Questions and blockers go in the result file, with evidence and choices, never
  through your own user-question tool.
- At a mid-task decision point run `lane checkpoint "<text>"` and carry on
  (add `--kind question` when the coordinator must decide, `--kind alert` when
  something broke or is at risk: every checkpoint wakes it at once);
  if you cannot go on without an answer, put the question in the result file, end
  it with `RESULT: BLOCKED <reason>` and end your turn.
- Result: write your whole result to {result}, with what you rejected and why. Its
  last line is `RESULT: done` or `RESULT: BLOCKED <reason>`, plain text with
  nothing after it. A result that is only in your last message is not delivered."""
# A coordinator lane's (role coordinator, orchestrate) extra rule, after the standing rules.
COORDINATOR_RULE = """- You are a coordinator lane: load the orchestration skill and run lanes of your
  own with `lane` (start, brief, send, watch, close), as deep as LANE_MAX_DEPTH
  allows (by default they never start lanes and you start no coordinator lane);
  drive only the lanes you started. Answer their questions within this assignment; send the rest up with
  `lane checkpoint --kind question`. Close your lanes before your result."""

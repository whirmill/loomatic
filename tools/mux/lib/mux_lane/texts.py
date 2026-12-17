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
(machines, async, until-file, checkpoints, wakers, state, history). `lane help all` prints
everything, with every command's synopsis (to search it).
"""
# Every command's flags at a glance: `lane help all` only (`--help` stays a short index).
SYNOPSIS = """  lane start  <name> (--kind agy|claude|codex|pi | --role R [--route N | --no-fallback]) --cwd PATH
                    [--model M] [--effort E] [--machine M] [--wt-branch B [--base REF] [--share-cwd]]
                    [--resume SESSION] [--force]
  lane send   <lane> (<text> | --file PATH | --brief) [--timeout-min N] [--foreground | --thread ID]
                    [--until-file PATH [--close-on-done] | --new-result] [--no-wait]
  lane wait   <lane>        [--timeout-min N] [--foreground | --thread ID] [--until-file PATH [--close-on-done]]
  lane watch  <lane>... [--timeout-min N] [--foreground | --thread ID]
  lane checkpoint (<text> | --file PATH)     (run by a lane, in its own pane)
  lane close  <name>... [--wait [--timeout-min N]]
  lane reroute <name> [--route N] [--reason TEXT]
  lane status [--all] [--json]
  lane read   <lane> [--lines N]
  lane result <lane> [--file PATH] [--lines N]
  lane history <lane> [--all] [--json] [--lines N]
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
    "start": """`start` checks the target CLI's login (Pi needs --model for that), creates a tab
named <name> in your own workspace without taking focus, names its pane, marks
it as a lane (below), starts the root there with full access (Claude `--permission-mode bypassPermissions`,
Codex `--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust`,
Antigravity (`agy`) `--dangerously-skip-permissions` in its Default agent mode, `--settings
'{"agentMode":""}'`, never `auto`; Pi as configured, its one-time
Radius intro marked shown by the managed settings) and prints the model line from its screen to check. A start that stops
on a dialog exits 3: read the dialog in full. A Claude lane on an Opus --model whose role is not coordinator also
gets `--autocompact 600k` (its record keeps `autocompact`); a coordinator keeps the full window.

`--role writer|review|ops|coordinator` takes the kind, model and effort from that
role's route in the machine's routing table, ${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml
(the Loomatic checkout's tools/mux/routing.example.toml documents it), and prints the
route it took, once. Explicit --model and --effort win and pin that route; an explicit
--kind must be the role's own. A missing table or entry, an unknown or nested key, a list,
a pi route without a model and an xhigh or max effort in the table are refused before
anything is created; only `--role coordinator` without [roles.coordinator] (or without a
table) starts instead on explicit --kind, --model and --effort, all three, with no chain.

Every start, with or without --role, passes the table's [billing] settings (the defaults
without a table) before its login check: an effort or Pi `:<thinking>` suffix above
max_effort (default high), a pi --model without <provider>/<model>, and a metered route (a Pi
provider billed per use) unless `metered` allows it ("deny" by default, "listed", "allow")
are refused before anything is created; with --machine they are checked there, against
that machine's settings.

`--role coordinator` starts a coordinator lane (a sub-coordinator): its record holds
orchestrate=true and its depth (a root's lane 1), so it may start lanes of its own (one deeper,
`parent` its name, its pane their coordinator). Delegation nests coordinators only as deep as LANE_MAX_DEPTH allows (default 1,
one level below the root): a coordinator lane at depth d starts lanes when d <= LANE_MAX_DEPTH
and a coordinator lane only when d + 1 <= LANE_MAX_DEPTH; a deeper start is refused before
anything is created, and a lane started without the role never starts lanes (a plain role
check: the caller's own record names role coordinator). Every other command (brief, send, wait,
watch, read, result, close, put, prune, quota) works from any lane.

A role may declare a route chain, [[roles.<role>.routes]]: entry 1 its primary, the
others its declared fallbacks, in order (at most 6, never two identical; a single
[roles.<role>] is a chain of one; the former [roles.<role>.fallback] is read for this
release as entry 2, with a deprecation warning; a role mixing both shapes is refused). A
fallback entry on a metered route must be in [[billing.listed]] for that role, else the
table is refused. `start --role` walks the chain: it skips an entry an unexpired quota
marker names (`quota --help`), whose login check answers that it is not logged in (on
--machine, there) or whose harness comes up on its own quota or credit error before any
prompt (its readiness wait or first screen: that start rolls back, leaving no pane and no
record and keeping a --wt-branch worktree, sets the route's marker and records the skip as
"startup quota error: ..."), and stops on anything else: a billing refusal, a missing cwd
or CLI, a timeout, a signal, a crash or a usage error; a pinned start (--route N,
--no-fallback, explicit flags) on such an error stops, rolled back, its marker set. Once an
entry passes, a start on any entry
but 1 prints one `FALLBACK: role R: <entry 1> -> route k/N <route>: skipped <route>
(<reason>); ...` line, then the `billing:` line of a metered route (with --machine, relayed
from there before it), and records the entry taken and every skip (`route`) in the start
record, its start event (`history`), `status` and `result`; every entry skipped stops the
start, naming each reason. --route N takes entry N as it is (no --kind, --model or
--effort; a marker on it only warned about), --no-fallback, explicit --model/--effort and
--resume pin entry 1 (no walk); --route and --no-fallback need --role, exclude each
other and are refused with --resume, which never switches harness. --fallback is retired:
use --route N. `route [ROLE]` shows the chain.
Nothing else is ever substituted, and a running lane is never restarted on another route:
after its first prompt, a lane that failed on its quota is restarted only by `reroute`.

Lane names are unique: `start` refuses a name that has a start record here (pick
another, or release a finished lane with `close` first) or a live agent of that
name on the target server, and creates the record exclusively, so of two starts
of one name the second stops; a failed start removes only what it created.

Every lane's pane exports LOOMATIC_LANE=<name> before the root starts, so the
harness inherits it; harness hooks, mux-job and mux-service key on it. Only
`start` asks for a role: run where LOOMATIC_LANE is set or the caller's own pane
is a recorded lane, it is refused unless that lane's record names role
coordinator, with nothing created.

Before it creates anything, `start` counts the lanes of the machine the lane
runs on (here, where the lane runs) and prints its cap line: its live lanes
(each asked on its own multiplexer; a lane another machine forwarded here is
one) plus the starts in flight there, each lane once. It refuses, unless
--force, when that count reaches lane-heavy's lane budget (LANE_HEAVY_LANE_BUDGET,
else about cores/1.5): the one admission rule (no load, CPU or coordinator
count). A multiplexer the count cannot ask is named on that line ("not asked:
rex (timed out, ...)"): a down one counts no live lane; one that timed out may
still run its lanes, so the start is refused, unless --force, when they could
reach the cap. The count and the start's reservation hold one lock, so
concurrent starts cannot all pass, and a start that fails frees its place. A
start with --machine is admitted there, by that machine's own `lane` (`help
machines`).
--force lifts only the cap, and is recorded in the lane history: a taken name,
and a --wt-branch worktree another lane or mux-job works in, are refused with
--force too.

Before the root starts, `start` fast-forwards the lane machine's primary checkout
of the --cwd repository with `git-ff-default <cwd>` there (fast-forward only, on
its default branch; bounded at 60 s, never fatal) and prints its line, or
"fresh main skipped (git-ff-default not installed)", or "skipped (... in use by
lane X)" when a recorded lane on that machine works in the primary checkout
itself (a reader there would see its tree move).

Claude's workspace-trust dialog is answered "Yes, I trust this folder" (by its
label, then the usual wait for readiness) only when this machine's Claude config
(~/.claude.json, or $CLAUDE_CONFIG_DIR/.claude.json) trusts a checkout whose
normalized origin equals the origin of the --cwd repository, read where the lane
runs; start says which checkout. Claude keys trust by a worktree's main checkout,
so this is the trust the coordinator's own lanes already have. Any other dialog,
or no such checkout: exit 3 as above.

An agy lane gets the same rule before it starts: when it holds, the lane's
directory is trusted for that session only (agy's --settings trustedWorkspaces,
never saved), so agy's own trust dialog does not come; if it comes anyway it is
answered "Yes, I trust this folder" under the rule, else exit 3.

A Codex lane the same way (Codex 0.174 shows its folder-trust dialog even under
the bypass flags): when the rule holds, `-c 'projects={"<cwd>"={trust_level=
"trusted"}}'` trusts the lane's directory for that session only (never saved);
if the dialog comes anyway it is answered "1. Trust and continue" under the
rule, else exit 3. A trust either harness saves on that answer stays: `close`
never edits its settings.

With --wt-branch B, --cwd names the repository and the lane starts in B's
Worktrunk worktree, made on the lane's machine after fresh main (`wt -C <cwd>
switch [--create] B [--base REF] --no-cd --no-hooks --format json`: --create
and --base only when the branch is new, without --base from wt's default
branch). A B missing locally is first fetched from origin: when origin has it,
the worktree tracks origin/B (plain `wt switch B`), and a --base other than
origin/B is refused as a second candidate base. `start` prints the worktree
line: its base and upstream (or "no upstream"). One writer per worktree: a start
whose cwd another live lane recorded on that machine already uses, or a running
mux-job of any owner runs in (its cwd, resolved, is it or lies inside it; from
mux-job status), or another start into it is claiming (one claim per resolved
path), is refused with --wt-branch (unless --share-cwd, for a read-only lane) and
only warned about without it. A start forwarded there is checked there alike.

A start refused by the lane budget lists the idle or done lanes on that
machine with their RESULT: state, to close the accepted ones.

With --resume SESSION the root resumes that harness session (claude --resume,
pi --session, codex resume, agy --conversation; never --last or --continue)
instead of a new one; every other flag comes from this start, never from a
reported command. The record keeps the session, model and effort (the log, the
ledger and the output never show the ID). This is the manual way back to a session: find its ID
with the harness (removed in #138: `suspend` and `resume`).

`start` arms no wait: run it, then `send`. Run as `... &` inside a compound shell
command it says so on stderr (see `lane help async`).

See also: `lane help machines`.""",
    "send": """`send` submits <text> with `herdr agent prompt --wait --until working --until
blocked` (a stalled submission is reported, not resent, and still waited on),
then waits like `wait`. `--no-wait` only submits: it arms no wait, leaves a
running one armed (and says whether it watches this send's result file) and
needs no --foreground or thread, so it may run in the foreground of a turn;
then `watch` or `wait`. `--new-result` allocates <state dir>/<lane>/result-
<YYYYmmdd-HHMMSS>-<n>.md (a name never given out before) on the lane's machine, appends to the prompt "Write your
whole result to <path>, in English; its last line is `RESULT: done` or
`RESULT: BLOCKED <reason>`..." and waits on it: a lane reused for a new task
never meets the previous task's line. A send whose result file already ends
with a RESULT: line says that only a rewrite counts. Each send writes its target's
assignment record on its machine (a lane's, or a bare pane's): `--new-result`,
`--brief` or an --until-file other than the current one starts a new assignment
and, once there is a record (`--brief`: always), is refused (exit 2) when that file
is already there; `--brief` goes once per assignment; plain contact and an
addendum keep it. `--file PATH` (on this machine, for a remote lane too)
submits the file's text instead, so shell quoting never breaks a prompt.
Without --until-file, `send` waits on the lane's recorded result file (the last
--until-file named) and says so. Use
`send` for every prompt or relayed reply and `wait` to re-arm: after answering
a dialog with `herdr agent send-keys`, or after a timeout you inspected.

See also: `lane help until-file`, `lane help checkpoints`, `lane help wakers`, `lane help async`.
`lane wait --help`: the two phases.""",
    "wait": """The wait has two phases. `herdr agent wait` matches the current state at once,
so the lane first gets up to 20 s to resume (`--until working`); a stale
`blocked` or `idle` never ends the wait early. Then one bounded wait for `idle`,
`done` or `blocked`. The first phase is skipped when the send's submission was
confirmed (the delivery record's `submitted`: working, blocked or exited) and
no dialog is known since (`submitted` blocked, or a `blocked` outcome told):
an unconfirmed submission or an older record keeps it. Without --until-file a wait
waits on the target's current result file (its assignment record's: it never
allocates one). A new wait of the same caller (your pane, else --as NAME, else
"default") on the same lane replaces the running one, a `send` to a working lane
included (not `send --no-wait`); another caller's wait keeps running, and each
caller gets each outcome once (its cursor; "default" keeps none: its waits
replay the send's outcomes rather than lose one to another "default" waiter). A `send` without
--until-file keeps the --until-file of the wait it replaces and says so. A
replaced --foreground wait prints one line naming the command that replaced it
and exits 5: not an event, ignore it (Pi's lane_wait stays silent on it). A wait
stopped otherwise prints its re-arm command (exit 0); neither is a lane result.
`wait` (not `send`, which acknowledges) refuses to arm, exit 2 at once, while the
lane holds a delivered result you have not acknowledged, or when it settled
with an acknowledged one (nothing left to wait for): see `watch --help`.

See also: `lane help until-file`, `lane help checkpoints`, `lane help wakers`, `lane help async`.""",
    "watch": """`watch <lane>...` waits on several lanes in one command and ends at the first
outcome, printing each lane's and the re-arm command. Lanes here are followed on
Herdr's event bus with one subscription for all their panes (each state change,
pane moves and exits followed as `wait` does), the result files and checkpoints
re-read at least every 15 s and the states
every LANE_FILE_BACKSTOP_S (60 s); without the bus they are polled every
5 s, logged once. Lanes on other machines are watched
there: one forwarded `watch` per machine (`help machines`), and the first
outcome of any machine ends the others. It judges
each lane as `wait` does (one engine), reporting:
a fresh RESULT: line no wait or watch delivered yet (marked delivered;
checkpoints since the send listed with it); a checkpoint
past the lane's baseline; a blocked lane (on every watch until answered); a
lane whose agent is gone; and, after a send, a harness error on an idle lane
("failed"), an idle lane without a result file ("settled"), or with one but no
line and no own background job for LANE_IDLE_GRACE_S ("quiet"), or a job
notice (`help until-file`). failed, settled, quiet and the notice come once per
send (until the lane is seen working again). Exit 4 when only checkpoints or job
notices, like a wait.

Batching: --coalesce-s N (default LANE_WATCH_COALESCE_S, else 30 s over two or
more lanes and 1 s over one; a finite number >= 0, kept in the re-arm) holds summary checkpoints (`checkpoint
--kind summary`, the default) up to N s from the first wake that found them
and reports them together, every lane still followed meanwhile; a question or
alert checkpoint, a result, a blocked, failed, gone, settled or quiet lane and
a job notice end the hold at once, with everything held, and the watch's
--timeout-min ends it too. 0 reports at once; a wake always waits at most
1 s for the other lanes' news. A lane with no start record (closed) is dropped with a
note; when none is left the watch ends. It never replaces a lane's wait; while
it runs, its caller's marker (.meta/watch-<caller>.pid, the caller as for wait,
--as NAME included; .meta/watch for a lane on another machine, .meta/remote-pid
on that machine, in the lane's directory) names it, so `status` and
laneguard count the lane as armed. Modes as for `wait` (Claude Code: one
run_in_background command).

One output can hold several events (lanes that end within the same second):
read all of it. It ends with a block: `Summary (N events):` one line per event,
a passive `Jobs:` line with the told lanes' mux-jobs when they have any (read
then; a job's end never wakes a watch), `Pending unacked:` your other open lanes holding a result you have not
acknowledged (read from the delivery records here, no multiplexer or SSH call),
and the re-arm command, pruned of lanes that settled with their result or are
gone. Each lane's own event goes to its log (<lane>/.meta/log).

A printed result is delivered, not handled: read it with `result <lane>` (that
acknowledges it); `close` and a new `send` acknowledge it too.
Before arming (and before replacing your running watch) `watch` and `wait` check
the lanes' delivery records here: a lane holding a delivered, unacknowledged
result makes them exit 2 at once, not armed ("not a lane result"), printing
each such result line, its `result` command and the pruned watch command; your
running watch is left as it is. When every lane named has settled with an
acknowledged result (nothing can end the watch; a lane on another machine never
counts, its file there is not read; nor does a result file deleted or rewritten
since), they exit 2 at once too, naming them. `wait --until-file` judges the
file it names; a `wait` ignores what a closed lane left behind.

See also: `lane help wakers`, `lane help async`.""",
    "close": """`close` closes only panes that `start` created and recorded, refuses a lane that
is still working or whose state is unknown (its harness reports none and its
screen tells nothing: it may still work), and verifies the pane is gone. A lane
whose screen ends on its harness's error line (a FAILED lane) is settled, not
unknown: it closes without --force.
--force closes a working or unknown lane too (idle, done and blocked ones close
without it): closing its pane stops its harness, the release is a normal
close's and its history records `forced`; with --cascade it applies to the
lanes closed first; a lane on another machine needs its peer synced.
--close-on-done never closes an unknown lane: it waits for idle, done or
blocked, else leaves it open and says so. Any pane may close a lane: the
coordinator pane that started it (`status --all` shows it) never blocks a close. A coordinator lane
with lanes of its own is refused until --cascade closes them first, nested coordinator lanes with
theirs before them (one that does not close leaves it open), or you close them.
A normal close removes the lane's checkpoints. With --wait it first waits for
a working lane to stop and an unknown one to reach idle, done or blocked
(default 10 min, then it refuses, or with --force closes it); in Claude Code run it
as a background command. It never closes a tab: a lane tab closes with its last
pane, and the user may have moved panes into it. Close a local lane from its
original Herdr session. A lane on another machine is closed there (`help
machines`); a pointer whose lane is gone there, or whose name is another
lane's now, is dropped here and nothing is closed there.
A lane's mux-jobs are not closed with it: close lists the running ones this
lane started (on its machine; from mux-job status), each with its stop command,
and leaves them running; mux-job keeps their records. A running job whose cwd is
in a worktree keeps it from another writer.""",
    "reroute": """`reroute <lane>` restarts a lane that failed on its route's quota or credit limit
on its role's next route; nothing does it by itself (a failed wait or watch names this
command). It needs the lane's last outcome since its start to be a recorded quota or
credit failure (`history` shows it as QUOTA), else --reason TEXT, and a lane started with
--role; it is refused before anything is closed when every entry after the failed one has
a quota marker. It never moves a running lane: a working one is refused, and so is one
`close` refuses. It closes the lane (a FAILED lane is settled: no --force), starts the same name
with the same --role, --cwd, --wt-branch and --machine, walking the role's chain from the
entry after the one it failed on (FALLBACK: names the skips; --route N takes entry N as it
is), then resends its existing brief's kickoff, adding that the previous lane stopped on
its quota and, for a writer, to run `git status` first: its worktree and branch are kept
as they were. The new record keeps the brief (`send --brief` and a later reroute find it).
The send arms no wait: arm the one it prints. A restart stopped on a startup dialog or
sign-in (exit 3) runs on the new route: handle that, then send the kickoff its error
names. A lane without a brief is restarted only; send its prompt yourself. Run it on the lane's coordinator machine.""",
    "status": """`status` first names your own pane ("own pane: <id>  tab ..  workspace ..  label .."; with
--json on stderr, the rows' JSON staying on stdout): on Herdr the pane whose agent session is
yours (CODEX_THREAD_ID, CLAUDE_CODE_SESSION_ID, ANTIGRAVITY_CONVERSATION_ID), else HERDR_PANE_ID;
on Rex, REX_BLOCK; "own pane: unknown (<why>)" when it cannot be told, with no
multiplexer chosen too (exit 0). Then it lists your lanes: those whose coordinator is your pane, plus the
orphans of your workspace, marked "orphaned (coordinator pane gone)" (--all:
every record; inside a lane, that lane only; inside a coordinator lane, it and the lanes
under it), each coordinator lane's lanes listed under it, nested ones too (a "parent:" line, --json "depth" and
"parent"): pane, kind, Herdr state, whether a
wait is armed, the last line of the result file its last --until-file named
("result unread" when it is fresh, no wait is armed and no wait, watch or
`result` told it to you since the last send), its situation as a
wait or watch judges it (--json "situation"; the row adds "(quiet)", "(settled)",
"(failed)", "(result)" or "(checkpoint)", an idle lane counted as past its grace),
from the lane's delivery record (`help state`) the last outcome told to you about
this send ("told: <outcome> <age> via wait|watch|result", --json "told") and what
you were not told yet ("not told yet: result, checkpoint, settled, quiet or
failed", --json "owed"), and its last logged event. Herdr
keeps no state-change time; the last event stands in for "idle since". A lane
whose pane is gone is listed until `close` releases its record. Jobs are
`mux-job status`'s. It also shows
the busy lane-heavy slots: under the lane whose pane holds one, and as a count
at the end (`lane-heavy status` has every holder and the load).
It flags, local and remote lanes alike, with a mark on the row, a `warning:`
line under it naming the command to run, and a count at the end (--json: each
row's "warnings"):
  [WAITING FOR INPUT]  the lane is blocked (a dialog or question): read and answer it;
  [NO WAIT ARMED]      working or blocked with no lane wait on it: nothing
                       wakes you when it ends or asks;
  [IDLE, NO RESULT]    idle or done since its last send, no fresh RESULT: line and
                       no wait: it may ask in prose, or wait on its own job;
  [RESULT UNACKED]     a wait or watch printed its result and you have not
                       acknowledged it (`result <lane>`, `close` or `send`): until
                       then `watch` and `wait` on it refuse to arm (exit 2).
(Inside a lane the marks stay, the warnings do not: a lane never re-arms.)""",
    "read": """`read` prints the lane's recent screen (`herdr agent read <lane> --source
recent-unwrapped`, --lines N), on the lane's machine: a lane on another machine
is read there (`help machines`). A lane whose agent lost
its name is read by its recorded pane. It is read-only and runs inside a lane too.""",
    "result": """`result` prints the lane's result file (the one its last --until-file or
--new-result named, else --file PATH), read on the lane's machine, last N lines
(default 200), under a header: "complete" (a final RESULT: line written after
the last send), "stale" (the line is from before the last send: the current
task has not written its result), "in progress" or "missing". A complete one is
marked delivered (laneguard stays quiet) and acknowledged: `watch` and `wait`
arm again on that lane (`help state`).""",
    "history": """`history <lane>` prints what you were told about the lane, one line per event
of its log (`help history`), oldest first: since its last `start` (--all: every
lane of that name), the last N (--lines, default 50), --json as the raw events.
It shows RESULT: lines, checkpoint texts, outcomes, pids and panes (--json also
digests and times in seconds), never a result's body, a brief or a prompt (`result` reads the result). The log is on
the coordinator's machine: inside a lane started from another machine it says
so. Read-only; it runs inside a lane too.""",
    "put": """`put` copies a local file (at most 1 MB) into the lane's directory on the
lane's machine, <state dir>/<lane>/<name> (the source's name by default; no
directories), and prints that path: a brief or data for a lane on another machine
travels in its forwarded command, never as a path. `send --file` submits a local
file's text as the prompt itself.""",
    "brief": """`brief <lane>` writes the lane's assignment: your --task file (a section headed
Objective and one headed Acceptance, plus context, evidence and constraints)
between the fields below and the standing rules every lane gets beyond its root
contract (write scope, paid runs and model changes, lane-heavy, questions,
checkpoints, the result file and its RESULT: line). It is stored in the lane's directory on its machine, with a new
result file name, and `lane send <lane> --brief` (Pi: lane_wait with `brief`)
submits the kickoff prompt and waits on that file (until then `status` and
`watch` keep the previous task's). `brief` prints both paths and the prompt.
Run it again for a follow-up task on a kept lane.

--writes names what the lane may change (paths, an app, a database; repeat it);
--read-only: nothing but its result file. --branch defaults to the --wt-branch
it started with, else the branch of its local cwd; a writer needs one. --forge is the publication
authority it carries (default: commit locally only for a writer, none for a
reader). --skill, --check and
--service (a shared or rate-limited service and how this lane may use it) are
repeatable.""",
    "quota": """`quota` (or `quota list`) prints this machine's quota markers: the routes whose
provider reported its quota spent, each with its expiry. A marker is keyed by kind and model
(`pi/google-ai-ultra/gemini-4-neon`; the kind alone for a route without a model), lives in
<state dir>/.quota/ on the coordinator's machine and holds for every machine it starts
lanes on. While it holds, `start --role` skips that route in the role's chain.

A wait or watch sets one when a lane fails and the very error that failed it is a quota
error of its harness: Pi's structured message on Rex (its program status `error`), or the
harness's error line at the bottom of its screen (agy's "⚠ Individual quota reached",
Codex's "■ You've hit your usage limit", Claude's "You've hit your limit" / "Usage limit
reached"); never the lane's own words, never `status`. It holds until the reset time the
message gives ("Resets in 34h46m5s", "Try again in ~42 min"), within 5 min..35 days, else
for its class: a usage window 5 h (LANE_QUOTA_HOURS), a monthly allowance 24 h, a key out of
credits (402) until `quota clear`. Every entry of a chain is skipped on its own marker;
--route N starts a marked entry anyway, with a warning. `quota` lists each marker's source
(wait, watch, start or mark; structured or screen) and the exact line. That outcome then names the
recovery, one command: `reroute <lane>` (`reroute --help`; none when it ran on its chain's
last entry or its role declares one route); nothing restarts a lane by itself. A start
whose harness comes up on its quota error before any prompt sets one too (source start)
and rolls back (`start --help`).

`quota mark <role|key> [--hours N | --until TIME | --until-cleared]` sets one by hand (a
role: its primary route; for Herdr, whose Pi reports no structured error): --hours up to
840 (35 days; default LANE_QUOTA_HOURS, 5), --until an ISO time, --until-cleared until
`quota clear [<role|key>]`, which removes one or all.""",
    "route": """`route [ROLE]` shows this machine's route chains (every role in the routing table, or
ROLE's), read-only: each entry with its billing verdict (subscription, metered and allowed,
or refused with the reason), its active quota marker and whether a start now could take
it, then the entry `start --role` would take now, or why it would stop (every entry
marked, or the first unmarked one refused by billing). Logins are not checked: a start
still skips an entry whose login check answers "logged out". --json prints the same as
JSON. Markers are this machine's: on a coordinator, they hold for its --machine starts.""",
    "prune": """`prune` removes this machine's released lane directories: only with release
evidence for a lane that ran here (<lane>.released, written when a confirmed,
generation-stamped lane is released by `close` here; a lane another machine
forwarded here is closed and released here too) and
nothing newer than --days N (default LANE_PRUNE_DAYS, 14, finite) or
written after that release. It keeps every
directory that is active, reused, held by a wait or record, or fresh; legacy ones
without evidence are only listed.
--dry-run (read-only, `--json` too; removed in #138: `inventory`) lists every
directory with its state (active, released, legacy, symlink, quarantine), whether
prune would remove it and why not (same rules, stops scanning a directory at its
first fresh file). It collects under the records lock, scans
without it, rechecks the evidence and records under the lock, renames the
directory to a hidden .prune-<lane>-<token> beside it, scans that again (a `put`
that landed meanwhile puts it back) and only then deletes it, outside the lock.
Symlinks are removed, never followed; read-only files and directories are removed
too. It sizes only what it removes (no total). Per machine: run it where the
directories are. Refused inside a lane (--dry-run is not).

It also runs by itself, at most once a day per machine: after `close` released
a lane (a close-on-done too), a detached background run removes exactly what `prune`
would (cutoff LANE_PRUNE_DAYS, at least 1 day, else skipped); start and
close only read the opt-out and a stamp, never scan. It logs one line per run
(removed, with sizes; kept, by state) to <state dir>/.auto-prune/log; legacy
directories stay listed only. LANE_AUTO_PRUNE=0 turns it off.""",
    "remote": """`remote pause [REASON]` stops any new remote lane from being allocated from or to
this machine while the machines are synced for a protocol change (a cutover): a
marker in the lane state directory (.remote-pause/pause.json) with the reason, who
paused (this machine and the coordinator pane or lane) and the time. While it
holds, `start --machine M` here is refused before any SSH, and a start another
machine forwards here is refused here before any login, worktree or pane. Commands
on lanes that already exist (read, result, send, wait, watch, close, status) are
never refused, so the remote lanes can be drained; local starts are not refused
either. A pause has no expiry: it holds until `remote resume` lifts it. `status`
shows a one-line note while it holds; `remote status [--json]` prints it. A
marker that is there but cannot be read is a pause too, naming the problem; only
a missing one is not. Pause and resume are refused inside a worker lane, as start
is. Pause every participating machine (each coordinator and each machine that
only receives remote lanes) before a cutover (docs/orchestration-machines.md).""",
}
# What several commands share: `lane help <topic>`.
TOPICS = {
    "machines": """With --machine <label> (a saved machine of `mux hosts`: the launcher's backend's
Rex host or Herdr machine first) the lane runs on that machine, in that machine's
own `lane`: the command is forwarded there over SSH (`lane forwarded`, one
interface number: a machine with another refuses before anything and names the
machine to sync), its words and its local files (--task, --file, put's source)
in one JSON line on stdin. The role is resolved here (its route chain and the
quota markers), never there; billing, login, --cwd (a path there), the
lane cap and the same-origin trust are checked there, against this
machine's trust decision and that machine's billing settings. The lane opens in
the session or workspace there labeled like yours (created without focus when
missing); its coordinator is your pane, recorded there with your machine.
This machine keeps a pointer (<lane>/.meta/forward.json: the machine and the
lane's block there) and the delivery record: every later command on that name (brief, send,
wait, watch, read, result, put, close; status lists it, one call per machine) is
forwarded with the instance the pointer binds (a reused name is refused there)
and this machine's cursors; a wait or watch runs in the foreground there, judged
by the lane's assignment record there and your cursor kept here: there it writes
the record's delivered digest once it handed the outcome over, never your
cursor, which advances here only for an outcome delivered here. A Codex thread is woken here. A coordinator
lane's lane carries its parent and depth there, where LANE_MAX_DEPTH applies.
An unreachable machine is reported, never treated as a lane result.""",
    "async": """Never `&`: a foreground `send`, `wait` or `watch` (Claude Code, Pi, Antigravity) refuses,
exit 1 and nothing sent, when it runs as `... &` inside a compound shell command
(`lane send a ... & lane send b ... & wait`): the harness wakes on
the exit of the command it runs, not of a job inside it, so such a wait wakes
nobody when its lane ends, or nobody at all once the shell is gone. Detection: a
non-interactive bash, zsh or dash starts an asynchronous list with SIGINT and
SIGQUIT ignored (POSIX), and Python keeps that inherited SIG_IGN; Claude Code's
run_in_background and a plain command keep both at their defaults. Limits: an
interactive shell with job control (`cmd &` typed by hand) gives the job its own
process group instead and is not detected; `nohup`, `setsid` or a wrapper that
resets the signals hides it; a harness that itself starts commands with both
ignored would be refused on every wait: LANE_ASYNC_OK=1 skips the check.
Run one command per lane (Claude Code: one run_in_background command each).
The refusal is also logged and shown as a Herdr notification, since such a
job's stderr is often lost. `send --no-wait` is not refused (no wait to lose).
A detached Codex wait (--thread) is not checked: it wakes the thread itself.""",
    "until-file": """`--until-file PATH` makes the result file, not the lane state, end the wait: a
lane that waits on its own background job (a shell or monitor) reads idle or
done to Herdr, often more than once. After the same resume phase the wait ends
when PATH ends with a `RESULT:` line, when the lane is `blocked` or at the
timeout. "Ends with" means the last non-empty line (a closing code fence aside)
starts with `RESULT:`, Markdown emphasis, heading or quote marks allowed, and
the file was written after the lane's last `send` with new content, so a
reused lane or an answered `RESULT: BLOCKED` does not count again. Once the
line is there the wait gives the lane up to 5 min to finish its turn (idle,
done or blocked) and reports that state, so `close` right after it does not
meet a working lane. --close-on-done then closes a lane `start` created when
the line is `RESULT: done` and the lane is idle or done, never after BLOCKED:
use it only when no follow-up needs the lane's context. PATH must be absolute
(`~` is expanded). A lane whose pane exits or closes ends the wait at once. A lane
that settles (idle or done) without the line ends the wait at once when one of
its last 6 screen lines is a harness error marker (Codex `■`, Claude `API
Error`, its usage-limit, login or model banner; never the lane's own words: the
message quotes the line, read the pane first), and otherwise after
LANE_IDLE_GRACE_S (default 300 s) with no state change, quoting its last
screen line: read the pane (`lane read`) and re-arm if it only waits on its
own job (without the event bus such a lane is noticed only at the timeout).
The idle grace does not run out while the lane's own background job runs: a
shell (sh, bash, zsh, dash, ksh, fish) below the lane's harness (a descendant of
the pane's shell, `herdr pane process-info` shell_pid, not its direct child), started at least
60 s after its harness, before or after the
last send, and running for 30 s, such as a CI or
backup watch run in the background (Claude Code's "N shells"). The wait then keeps waiting (logged once per job, by pid and
command name, never its arguments) and the grace counts from the last time the
job was seen, checked every grace period; --timeout-min still bounds it. A wait
without --until-file treats such a lane alike: idle on its own job is not
settled, so it keeps waiting and reports the settled state once the job ended
and the grace ran out; `status` shows "idle, own job pid N (...)". A lane idle
that long on its own job is no longer silent: after LANE_JOB_NOTICE_S
(default 1200 s) idle with the job and no line, the wait ends with a JOB NOTICE
naming the job (pid, shell and command names) and its age, exit 4 like a
checkpoint (Codex: ": job notice"): the lane is left as it is; read its pane and
re-arm, or answer it when the job is a stray watcher or dev server. On by
default: a lane idle on its own job is the common case (one re-arm every 5 min
per lane otherwise), while MCP servers and the harness itself started before the
send and status lines or hooks finish in seconds. A wait with no send marker,
or a pane whose process info Herdr cannot give gets the plain grace. A harness
error (`failed`), `quiet`, a
settled plain wait and the job notice are reported once per send (the send
marker's "reported"): a re-armed wait on that same idle lane waits for its next
change instead of repeating them, and they are news again once the lane is seen
working (the resume phase included). A wait without --until-file reports a
harness error too. The file is re-read on Herdr's event bus (herdr_events: each state change of the lane's
pane, plus a 60 s backstop, LANE_FILE_BACKSTOP_S), not polled; without
the module or the socket it falls back to a 5 s check (judging the lane the
same way at each) and logs that.""",
    "checkpoints": """Checkpoints hand a decision over mid-task without ending the lane's turn.
`lane checkpoint "<text>"` (or --file PATH), run by the lane in its own
pane on whatever machine it runs on, finds its lane from its pane (the agent
name `start` gave it, else the start record here; a pane that is no lane is told
so, exit 1), appends a timestamped JSON line to <lane>/.meta/checkpoints in the
state directory there and shows the Herdr notification "Lane <lane>:
checkpoint" there. --kind summary (the default: progress worth knowing,
which `watch --coalesce-s` may batch), question (the coordinator must decide
while you go on) or alert (something failed or is at risk) is recorded with
it; a question or an alert wakes every watch at once. An armed `send` or `wait` (local, or watched on the lane's
machine) then ends on a checkpoint recorded after the last send and prints
  Herdr lane <lane>: CHECKPOINT <text> (still <state>); re-arm: lane wait <lane> [...]
with exit 4 (--foreground; Codex gets it as its message). Only a job notice
(`help until-file`) also exits 4: neither settles the lane.
The lane keeps working: act on it, then re-arm with the printed command; that
checkpoint does not count again. A final RESULT: line wins over a checkpoint, and its outcome lists the
checkpoints recorded since the send (removed in #138: --checkpoint-file,
--checkpoint-pattern and --no-checkpoints; a lane records one with `checkpoint`).
Checkpoints are read where the result file is: on each
lane state change and at the file backstop, at most
15 s apart while they are watched; a wait
without --until-file watches them on the event bus only (without it, only the
settle ends it).""",
    "wakers": """How the coordinator is woken:
  Claude Code  run as a background command (run_in_background): the wait stays
               in the foreground (--foreground is implied when
               CLAUDE_CODE_SESSION_ID is set and neither --thread nor
               CODEX_THREAD_ID is), its outcome is printed and the command's
               exit wakes the session.
  Pi           the lane_wait tool runs this with --foreground for you.
  Antigravity  pass --foreground: the command's exit returns its outcome to
               the conversation.
  Codex        default: detaches (Codex kills a plain `nohup ... &`) and wakes
               the thread (--thread, default CODEX_THREAD_ID) with `codex
               queue`, or shows a notification (Herdr's, or Rex's terminal
               notice) if that fails (a result it told stays unread: the
               next wait returns it). `codex
               queue` reaches only a coordinator on the shared app-server, not
               one started in embedded mode.
With no wait armed, laneguard notifies instead: a blocked lane, a result nobody
waits for, and "Coordinator pane <pane> stopped with N lane(s) nobody waits on".""",
    "state": """Each setting named here is read as LANE_<X>, its one name; the call bound also as
MUX_CALL_S (after LANE_CALL_S). The settings (docs/mux.md): LANE_MAX_DEPTH,
LANE_CALL_S, LANE_IDLE_GRACE_S, LANE_PRUNE_DAYS, LANE_QUOTA_HOURS,
LANE_FORWARD_TIMEOUT_S, LANE_ASYNC_OK, LANE_FILE_BACKSTOP_S, LANE_JOB_NOTICE_S,
LANE_GUARD_SETTLE_S, lane-heavy's LANE_HEAVY_DIR, LANE_HEAVY_MAX and
LANE_HEAVY_LANE_BUDGET, and LANE_AUTO_PRUNE, LANE_WATCH_COALESCE_S and a few
other transitional ones until their mechanisms retire; every other bound is
fixed.
Every herdr call is bounded (its own --timeout plus LANE_CALL_S, default
60 s; herdr_unresponsive past it), and so is every forwarded command (a wait at
its timeout plus 120 s, any other LANE_FORWARD_TIMEOUT_S, default 300 s). A wait stopped by a signal (SIGTERM from a replacement or
Claude Code's TaskStop, SIGHUP, SIGINT) logs it and removes its pid file; a pid
file counts only while it names a lane wait on that lane. A harness that
restarted in the lane's recorded pane gets the lane's agent name back.

One directory per lane: ${XDG_STATE_HOME:-~/.local/state}/lane/<lane>/ holds
its put files and --new-result files, and in .meta/ its start record
(lane.json), log, checkpoints, session (a Codex or agy lane's), pid markers
(pid, watch, remote-pid, the callers' wait-<caller>.pid and watch-<caller>.pid),
assignment record and cursors; forward.json there is the pointer of a lane this
machine forwarded to another (`help machines`). `prune --dry-run` lists the
directories, `prune` removes released ones, by itself at most once a day after a
release unless LANE_AUTO_PRUNE=0 (`help prune`). A flat <lane>.lane or
<lane>.forward of the previous layout is never read: `status` names it and
`start` refuses its name; close that lane with the previous version, or remove
the file.
<lane>.released is release evidence (a generation-stamped lane released here),
kept while its directory is.
<lane>.sent is the lane's delivery record and <lane>.events its event log, both on
the coordinator's machine (`help history`);
the quota markers in .quota/ there too (`quota --help`);
on a lane's machine also its .meta/remote-pid, a forwarded wait's (`seen` and `announced`: a lane
with no assignment record's; with one, laneguard reads the record's `delivered`, the
digest of the last result a wait or watch delivered, which it never announces as unread,
and writes its `announced`, the last one it told the user about, which the next wait
still returns). laneguard
keeps .laneguard-idle-<pane> while it has notified about a coordinator pane idle with
lanes nobody waits on (removed when that pane works again). Files of released lanes
untouched for LANE_PRUNE_DAYS (default 14) are removed by start and close.""",
    "history": """What a coordinator was told about a lane, and what is still owed, is kept in one
place on the coordinator's machine:

<lane>.sent, the delivery record, rewritten by every `send`: the send marker the
lane's machine judges a result by (time, file, sha256), the checkpoint cursor
(checkpoints: the lane's checkpoints already told), the once-per-send outcomes
already told (reported), and: v (2), send (this send's event), by (the pane that
sent), submitted (what the submission showed: working, blocked, exited or
unconfirmed; a confirmed one lets a later wait skip its resume phase, `help
wait`), delivered (the result told for this send: event, wait/watch/result, pid,
RESULT: line, digest; `ack` when it awaits your acknowledgement), acked (the
delivered event and digest you acknowledged: via result, close or send) and
last (the last outcome told: event, kind, via, time). `status` derives "result
unread", "told:", "not told yet:" and [RESULT UNACKED] from it. A delivered
without `ack` predates acknowledgements and counts as acknowledged.

<lane>.events, the event log: one JSON line per event, numbered (seq) under the
state directory's lock, written only by the lane process that tells you something:
  start, send, send-failed, close      the lane's lifecycle (start begins its history)
  armed                                a wait or watch (via, pid) was armed
  result, checkpoint, blocked, gone,   an outcome told to you, by which wait or
  failed, settled, quiet, job          watch (via, pid), about which send
  read                                 `result` showed you a complete result
  ack                                  you acknowledged a delivered result (via
                                       result, close or send)
  guard, take-over                     (before #159, read only) a warned drive of another
                                       coordinator's lane; a take-over (owner, to)
  ended                                a wait or watch ended telling nothing: timeout,
                                       replaced, stopped, coordinator_gone,
                                       unreachable, herdr_unresponsive, error, or
                                       not_delivered (a Codex wake that failed: the
                                       outcome stays owed and is told again)
A wait or watch writes its outcome once you have it: after printing it, or once
`codex queue` took it. Lines keep RESULT: lines, checkpoint texts (capped),
states, digests, pids, panes and times, never bodies, briefs or prompts. The
lane's machine writes none of it: a forwarded command runs there against these
records (its cursors) and sends its changes back; `.seen` and `.checkpoints` there
stay as they were. A send marker written before v2 (or by an older
lane engine) has no delivered or last: its fresh result counts as not told, and
history starts with the first event logged. `lane history <lane>` prints it.""",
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
  something broke or is at risk: both wake it at once; plain ones may be batched);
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

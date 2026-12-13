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

  lane start  <name> (--kind agy|claude|codex|pi | --role R [--fallback | --no-fallback]) --cwd PATH
                    [--model M] [--effort E] [--machine M] [--wt-branch B [--base REF] [--share-cwd]]
                    [--allow CAP[,CAP]] [--resume SESSION] [--force]
  lane send   <lane> (<text> | --file PATH | --brief) [--timeout-min N] [--foreground | --thread ID]
                    [--until-file PATH [--close-on-done] | --new-result] [--no-wait] [--take-over]
  lane wait   <lane>        [--timeout-min N] [--foreground | --thread ID] [--until-file PATH [--close-on-done]]
                    send and wait also: [--checkpoint-file PATH [--checkpoint-pattern REGEX] | --no-checkpoints]
  lane watch  <lane>... [--timeout-min N] [--foreground | --thread ID]
  lane checkpoint (<text> | --file PATH)     (run by a lane, in its own pane)
  lane close  <name>... [--wait [--timeout-min N]] [--take-over] [--stop-jobs]
  lane status [--all] [--json]
  lane suspend (<name>... | --all) [--yes] [--wait-settled S] [--interrupt] [--skip-unresumable] [--exclude-self]
  lane resume [--to rex|herdr] [--yes]
  lane read   <lane> [--lines N]
  lane result <lane> [--file PATH] [--lines N]
  lane ack    <lane>...
  lane history <lane> [--all] [--json] [--lines N]
  lane put    <lane> <local-file> [--name NAME] [--take-over]
  lane allow  <lane> +CAP|-CAP... [--take-over]
  lane grant  add <sub> --repo P|* --cap C... --quote T | list | show <id> | revoke <id>
  lane brief  <lane> --task FILE (--writes WHAT... | --read-only) [--branch B] [--skill S]... [--check C]...
                    [--service RULE]... [--forge TEXT] [--result PATH] [--take-over]
  lane inventory [--days N] [--json]
  lane prune  [--days N] [--dry-run] [--json]
  lane quota  [list [--json] | mark ROLE|KEY [--hours N] | clear [ROLE|KEY]]
  lane whoami
  lane help   [<topic>]

Each command's rules are in `lane <command> --help`; what several share is in
`lane help <topic>`: machines, async, until-file, checkpoints, wakers, state, history, ownership. `lane help all` prints
everything (to search it).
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
on a dialog exits 3: read the dialog in full.

`--role writer|review|ops|harness-verify|coordinator|test-author` takes the kind, model and effort from that
role's route in the machine's routing table, ${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml
(the Loomatic checkout's config/routing.example.toml documents it), and prints the
route it took, once. Explicit --model and --effort win and pin that route; an explicit
--kind must be the role's own. A missing table or entry, an unknown or nested key, a list,
a pi route without a model and an xhigh or max effort in the table are refused before
anything is created; only `--role coordinator` without [roles.coordinator] (or without a
table) starts instead on explicit --kind, --model and --effort, all three, with no fallback.

`--role coordinator`, from a root coordinator only, starts a coordinator lane (a
sub-coordinator): its record holds orchestrate=true and depth 1, so it may start, brief, send
to, wait on, watch, allow, ack and close lanes of its own (depth 2, `parent` its name, its pane
their coordinator), and only those, --take-over included. Delegation nests at most one
coordinator level: its lanes never orchestrate, and it never starts another coordinator lane.
It never grants its lanes a capability it does not hold itself (--allow, `allow`). Only its own
record (its pane, its LOOMATIC_LANE_GENERATION) grants it, never the environment; suspend,
resume, a real prune and quota clear stay a root's.

A role may declare one fallback, [roles.<role>.fallback] (kind, model, effort; never
identical to the role's route; a pi one is <provider>/<model> on a subscription,
google-ai-ultra or openai-codex). `start --role` takes it only when the primary's
login check answers that it is not logged in (on --machine, there; never for a missing
cwd or CLI, a timeout, a signal, a crash or a usage error) or an unexpired quota marker
names the primary (`quota --help`), checks the fallback's own login (there too), then
prints `FALLBACK: role R: <primary> -> <fallback>: <reason>` and records the switch in the
start record, its start event (`history`), `status` and `result`. --fallback takes the
declared fallback as it is (no --kind, --model or --effort), --no-fallback never switches;
both need --role, exclude each other and are refused with --resume, which never switches
harness. A failed fallback stops the start with both reasons. Nothing else is ever
substituted, and a running lane is never restarted on another route.

`--role test-author` is relative to the implementer's vendor (claude anthropic, codex
openai, agy gemini-*/"Gemini ..." google and claude-*/"Claude ..." anthropic, pi by
provider: google-ai-ultra google, openai-codex and openai openai, anthropic anthropic).
Its table entry is an ordered list, [[roles.test-author]] tables, each a route with at
most one fallback; every candidate's vendor must be known. It needs --implementer-role
<role> (that role's route in the table: test first, before the implementer lane
exists), --implementer <lane> (that lane's start record, else its last start event)
or --implementer-vendor, takes the first candidate of another vendor and prints
`VENDORS: role test-author: implementer <v> (<source>) -> test-author <v>`, kept in
the start record and event. No candidate of another vendor, an unknown vendor or a
missing implementer refuse the start, unless --same-vendor-approved (the owner's
approval, to record in the PR) lets the first candidate run; a candidate's fallback of
the implementer's vendor is dropped likewise. --kind and --model are refused with it;
a failed candidate is never replaced by the next. A later start on its --wt-branch
whose route (a fallback included) is of the test author's vendor, or of no known
vendor, is refused unless --same-vendor-approved.

Lane names are unique: `start` refuses a name that has a start record here (pick
another, or release a finished lane with `close` first) or a live agent of that
name on the target server, and creates the record exclusively, so of two starts
of one name the second stops; a failed start removes only what it created.

Every lane's pane exports LOOMATIC_LANE=<name> and LOOMATIC_LANE_ALLOW=<caps>
(from --allow: merge, forge-ready, forge-finish, push-mirror, delete-merged,
push-force, kube-production; unknown ones are refused) before the root starts, so the
harness inherits them, and the record keeps the caps. Harness hooks key on them,
and so does the exec-time guard: the lane's git, gh, kubectl and helm
shims first on PATH (LOOMATIC_LANE_SHIMS) and its git pre-push hook
(GIT_CONFIG_COUNT/KEY_n/VALUE_n). A lane never
orchestrates: start, send, wait and close refuse to run when LOOMATIC_LANE is set
or the caller's own pane is a recorded lane; whoami, status (its own lane) and
checkpoint stay available.

Before it creates anything, `start` reads the target machine's lane-heavy
report (here, or `lane remote heavy` there) and prints its load line; it
refuses when the 1-minute load is above the cores or this machine's live lanes
there (starts in flight included) reach lane-heavy's lane budget (about
cores/1.5), unless --force. The check and the start's reservation hold one
lock, so concurrent starts cannot all pass. The live count there (its lanes,
their distinct live coordinators and the lanes mirrored there from other
machines, shown in the load line and by lane-heavy status) reaching the budget
is the lane_admission guard: warn by default (one line, recorded in the lane
history), refused with "enforce", silent with "off": [guards] lane_admission
in ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml, MUX_GUARD_LANE_ADMISSION for
one call. --force passes any of them and is recorded in the lane history.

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
answered "Yes, I trust this folder" under the rule, else exit 3. After a start
that stopped on that dialog only, `close` removes from agy's trustedWorkspaces
(~/.gemini/antigravity-cli/settings.json, where the lane ran) the lane's paths
agy did not trust at the start and saved since; every other entry and key stays.
Best effort: a failure prints "agy trust cleanup skipped" and never undoes the
close.

A Codex lane the same way (Codex 0.174 shows its folder-trust dialog even under
the bypass flags): when the rule holds, `-c 'projects={"<cwd>"={trust_level=
"trusted"}}'` trusts the lane's directory for that session only (never saved);
if the dialog comes anyway it is answered "1. Trust and continue" under the
rule, else exit 3. `close` removes from Codex's config ($CODEX_HOME/config.toml,
else ~/.codex/config.toml, where the lane ran) the [projects."<path>"] tables
Codex added since the start for the lane's directory or its repository root
(a worktree's main checkout, which Codex trusts on the dialog's answer), only
tables holding trust_level alone; every other line stays. Best effort: a failure
prints "Codex trust cleanup skipped" and never undoes the close.

With --wt-branch B, --cwd names the repository and the lane starts in B's
Worktrunk worktree, made on the lane's machine after fresh main (`wt -C <cwd>
switch [--create] B [--base REF] --no-cd --no-hooks --format json`: --create
and --base only when the branch is new, without --base from wt's default
branch). A B missing locally is first fetched from origin: when origin has it,
the worktree tracks origin/B (plain `wt switch B`), and a --base other than
origin/B is refused as a second candidate base. `start` prints the worktree
line: its base and upstream (or "no upstream"). One writer per worktree: a start
whose cwd another live lane recorded on that machine already uses is refused
with --wt-branch (unless --share-cwd, for a read-only lane) and only warned
about without it.

A start refused by the lane budget lists the idle or done lanes on that
machine with their RESULT: state, to close the accepted ones.

With --resume SESSION the root resumes that harness session (claude --resume,
pi --session, codex resume, agy --conversation; never --last or --continue)
instead of a new one; every other flag comes from this start, never from a
reported command. The record keeps the session, model and effort (the log, the
ledger and the output never show the ID): `resume` rebuilds a lane from them.

`start` arms no wait: run it, then `send`. Run as `... &` inside a compound shell
command it says so on stderr (see `lane help async`).

See also: `lane help machines`.""",
    "send": """`send` submits <text> with `herdr agent prompt --wait --until working --until
blocked` (a stalled submission is reported, not resent, and still waited on),
then waits like `wait`. `--no-wait` only submits: it arms no wait, leaves a
running one armed (and says whether it watches this send's result file) and
needs no --foreground or thread, so it may run in the foreground of a turn;
then `watch` or `wait`. `--new-result` allocates <state dir>/<lane>/result-
<YYYYmmdd-HHMMSS>.md on the lane's machine, appends to the prompt "Write your
whole result to <path>, in English; its last line is `RESULT: done` or
`RESULT: BLOCKED <reason>`..." and waits on it: a lane reused for a new task
never meets the previous task's line. A send whose result file already ends
with a RESULT: line says that only a rewrite counts. `--file PATH` (on this machine, for a remote lane too)
submits the file's text instead, so shell quoting never breaks a prompt.
Without --until-file, `send` waits on the lane's recorded result file (the last
--until-file named) and says so. Use
`send` for every prompt or relayed reply and `wait` to re-arm: after answering
a dialog with `herdr agent send-keys`, or after a timeout you inspected.

See also: `lane help until-file`, `lane help checkpoints`, `lane help wakers`, `lane help async`,
`lane help ownership` (--take-over). `lane wait --help`: the two phases.""",
    "wait": """The wait has two phases. `herdr agent wait` matches the current state at once,
so the lane first gets up to 20 s to resume (`--until working`); a stale
`blocked` or `idle` never ends the wait early. Then one bounded wait for `idle`,
`done` or `blocked`. The first phase is skipped when the send's submission was
confirmed (the delivery record's `submitted`: working, blocked or exited) and
no dialog is known since (`submitted` blocked, or a `blocked` outcome told):
an unconfirmed submission or an older record keeps it. A new wait on the same lane replaces the running one, a
`send` to a working lane included (not `send --no-wait`). A `send` without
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
re-read at least every LANE_CHECKPOINT_BACKSTOP_S (15 s) and the states
every LANE_FILE_BACKSTOP_S (60 s); without the bus they are polled every
LANE_WATCH_POLL_S (5 s), logged once. Each other machine gets one held
`lane remote lanes` call that follows its lanes there the same way. It judges
each lane as `wait` does (one engine), reporting:
a fresh RESULT: line no wait or watch delivered yet (marked delivered, a remote
one copied locally; checkpoints since the send listed with it); a checkpoint
past the lane's baseline; a blocked lane (on every watch until answered); a
lane whose agent is gone; and, after a send, a harness error on an idle lane
("failed"), an idle lane without a result file ("settled"), or with one but no
line and no own background job for LANE_IDLE_GRACE_S ("quiet"), or a job
notice (`help until-file`). failed, settled, quiet and the notice come once per
send (until the lane is seen working again). Exit 4 when only checkpoints or job
notices, like a wait.

Batching: --coalesce-s N (default LANE_WATCH_COALESCE_S, else 1; a finite
number >= 0, kept in the re-arm) holds summary checkpoints (`checkpoint
--kind summary`, the default) up to N s from the first wake that found them
and reports them together, every lane still followed meanwhile; a question or
alert checkpoint, a result, a blocked, failed, gone, settled or quiet lane and
a job notice end the hold at once, with everything held, and the watch's
--timeout-min ends it too. 0 reports at once; a wake always waits at most
1 s for the other lanes' news. A lane with no start record (closed) is dropped with a
note; when none is left the watch ends. It never replaces a lane's wait; while
it runs, <lane>.watch names it (and <lane>.remote-pid there), so `status` and
laneguard count the lane as armed. Modes as for `wait` (Claude Code: one
run_in_background command).

One output can hold several events (lanes that end within the same second):
read all of it. It ends with a block: `Summary (N events):` one line per event,
a passive `Jobs:` line with the told lanes' mux-jobs when they have any (read
then; a job's end never wakes a watch), `Pending unacked:` your other open lanes holding a result you have not
acknowledged (read from the delivery records here, no multiplexer or SSH call),
and the re-arm command, pruned of lanes that settled with their result or are
gone. Each lane's own event goes to its <lane>.log.

A printed result is delivered, not handled: read it with `result <lane>` (that
acknowledges it), or `ack <lane>`; `close` and a new `send` acknowledge it too.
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
is still working, and verifies the pane is gone; it refuses a lane whose
coordinator pane (the one that started it) is another live pane unless
--take-over (an orphan, whose coordinator pane is gone, closes freely). The coordinator of a
coordinator lane closes that lane's own lanes as their ancestor. A coordinator lane with lanes
of its own is refused until --cascade closes them first (one that does not close leaves it
open), you close them, or you take them over (`send <lane> --take-over`).
A normal close removes the lane's checkpoints. With --wait it first waits for
a working lane to stop (default 10 min, then it refuses); in Claude Code run it
as a background command. It never closes a tab: a lane tab closes with its last
pane, and the user may have moved panes into it. Close a local lane from its
original Herdr session. If a remote reply is lost, retry close: a read-only
absence check can clear the matching start record, but exits nonzero and
writes no release marker.
A lane's mux-jobs (on its machine): close refuses while the lane owns a running
one, naming each (name, duration, summary); --stop-jobs stops them first
(mux-job stop). Once its pane is closed and before the release, its done jobs
are deleted and its failed, stopped and gone ones moved whole into
<state dir>/lane/<lane>/jobs/<name>/ (0700), printed; a finished job
whose --keep-open window is open stays. A remote peer before this closes as
before and the close says its jobs were left. `suspend` leaves jobs alone.""",
    "suspend": """`suspend` stops lanes for maintenance and `resume` brings them back. A dry run
prints the plan; --yes acts. Preflight, before anything stops: each lane's
session (Rex's program_resume_records, a lane's `wrapped` record included; for
Codex/agy, which report none to Rex, the <lane>.session their lane session hook
wrote; on Herdr its agent's agent_session, of its kind) and its coordinators'
resume records (on Herdr their agent_session). A lane or coordinator with no
session is refused unless --skip-unresumable, which leaves them running. Your
own coordinator pane is refused unless --exclude-self (it would stop itself).
Then it waits up to --wait-settled S (120) for working lanes (refused after that
unless --interrupt), stops the waits and watches armed on them, writes the
snapshot (<state dir>/.suspend/snapshot.json, 0600, no environment), closes
each lane the normal way (no guard notice) except that it acknowledges nothing,
and stops its coordinators last (only one whose lanes here are all suspended).
A result a wait or watch printed and nobody read is noted ("N result(s) not
acknowledged yet: they stay pending after resume"), never refused. No new
record state.""",
    "resume": """`resume [--to rex|herdr]` reads the snapshot; each lane and coordinator comes
back on its own multiplexer unless --to names one. Coordinators first (one Rex
already restored, one on Herdr whose agent_session is its session, or one left
running, is adopted: no second one; else one is started), then each lane with
`start --resume` (lane runner, LOOMATIC_LANE*, a new generation, the record's
flags, its coordinator), with its unread result owed again ([RESULT UNACKED]:
`watch` and `wait` refuse until `result` or `ack`). On Rex it re-resolves blocks
and sessions by label and closes the old plain-shell blocks a restart left; on
Herdr the shell a stopped coordinator left in its old pane. It prints the
`watch` commands to re-arm (and a continue prompt for an interrupted lane) and
never types into a coordinator's pane.""",
    "status": """`status` lists your lanes: those whose coordinator is your pane, plus the
orphans of your workspace, marked "orphaned (coordinator pane gone)" (--all:
every record; inside a lane, that lane only; inside a coordinator lane, it and its own
lanes), each coordinator lane's lanes listed under it (a "parent:" line, --json "depth" and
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
whose pane is gone is listed until `close` releases its record. A `jobs:` line
lists a lane's mux-jobs on its machine (--json "jobs"), and one `warning:` per
machine names orphaned jobs (their lane is gone) and failure windows open over
4 h (LANE_JOBS_LONG_OPEN_H); `mux-job status` has the rest. It also shows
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
                       acknowledged it (`result <lane>` or `ack <lane>`): until
                       then `watch` and `wait` on it refuse to arm (exit 2).
(Inside a lane the marks stay, the warnings do not: a lane never re-arms.)""",
    "read": """`read` prints the lane's recent screen (`herdr agent read <lane> --source
recent-unwrapped`, --lines N), on the lane's machine: a remote lane is read
there through `lane remote read` over SSH in a login zsh. A lane whose agent lost
its name is read by its recorded pane. It is read-only and runs inside a lane too.""",
    "result": """`result` prints the lane's result file (the one its last --until-file or
--new-result named, else --file PATH), read on the lane's machine, last N lines
(default 200), under a header: "complete" (a final RESULT: line written after
the last send), "stale" (the line is from before the last send: the current
task has not written its result), "in progress" or "missing". A complete one is
marked delivered (laneguard stays quiet) and acknowledged: `watch` and `wait`
arm again on that lane (`help state`, `ack`). A wait that ends on a remote lane's
result also keeps a local copy at <lane>.result.md in the state directory.""",
    "ack": """`ack <lane>...` acknowledges each lane's delivered result without printing it
(you read it in the wait's or watch's output, or in its file): until then
`watch` and `wait` on that lane exit 2 at once, not armed, and `status` marks it
[RESULT UNACKED]. `result <lane>`, `close` and a new `send` acknowledge too
(`suspend`'s own close does not: `resume` makes it owed again). A
lane with nothing to acknowledge is said so (exit 0); a busy state lock or an
unwritable record fails (exit 1). It only writes the delivery record and event
log here: no multiplexer or SSH call. Refused inside a lane (LOOMATIC_LANE), except a
coordinator lane on its own lanes.""",
    "history": """`history <lane>` prints what you were told about the lane, one line per event
of its log (`help history`), oldest first: since its last `start` (--all: every
lane of that name), the last N (--lines, default 50), --json as the raw events.
It shows RESULT: lines, checkpoint texts, outcomes, pids and panes (--json also
digests and times in seconds), never a result's body, a brief or a prompt (`result` reads the result). The log is on
the coordinator's machine: inside a lane started from another machine it says
so. Read-only; it runs inside a lane too.""",
    "put": """`put` copies a local file (at most 1 MB) into the lane's directory on the
lane's machine, <state dir>/<lane>/<name> (the source's name by default; no
directories), and prints that path: a brief or data for a remote lane without
ssh. `send --file` submits a local file's text as the prompt itself.
Another live coordinator's lane: `lane help ownership` (--take-over).""",
    "allow": """`allow <lane> +CAP -CAP ...` changes a running lane's capabilities (the
names of --allow): it writes `allow` into the lane's start record and, for a
remote lane, its mirror record there first, with a short history and a log
line; `status` shows the change. The lane authority guard (and forge-task)
prefer that record's `allow`, once changed, over LOOMATIC_LANE_ALLOW, which the
lane's environment keeps from the start; a record counts only when it names the
lane's own pane (HERDR_PANE_ID). Friction against mistakes, not a security
boundary, like the guard. Another live coordinator's lane: `lane help ownership`
(--take-over; `-CAP` stays a change).""",
    "grant": """`grant` records delegated authority (#103): what the owner answered, as a record, never a
relayed message or a memory. Only a root (never a lane, a coordinator lane included) whose pane is
<sub>'s recorded coordinator writes or revokes one, right after the owner's explicit answer to its
question tool showing the exact scope; --quote keeps that answer verbatim. The caller is read from its
processes: it must run inside that root's pane (its multiplexer asked through a recorded route), and a
process inside any lane's pane is that lane whatever its environment says.

`grant add <sub> --repo PATH|* --cap CAP... [--answers CLASS...] [--expires <N>d|YYYY-MM-DD]
--quote TEXT` writes <state dir>/grants/<id>.json on this machine (never in a repository), prints
its ID, and sets <sub>'s capabilities to the grant's, stamping `grant` and `expires` on its record
(its mirror first, on another machine). <sub> is a live coordinator lane (start --role coordinator).
The expiry is mandatory: 14 days by default, at most 90 (`never` is refused). Never granted, fixed in
code: push-force, kube-production and any unknown capability; the answer classes credentials, login,
billing, paid-usage, delete-unmerged, production-data, funds, settings-access and
principle-change. A repository narrows it with [authority] never_delegate (capabilities) and
owner_only_classes in .agents/forge.toml on its owning remote's default branch as fetched (a
worktree edit changes nothing; none fetched, invalid TOML or no repository: nothing is delegated
there); `--repo *` is narrowed in each repository, a path holds only in that repository (its
worktrees included) and is refused for a sub on another machine. A later grant to the same sub
replaces its capabilities; an earlier one stays active for the lanes carrying it.

Then `allow <= sub.allow <= grant`: the sub passes on (start --allow, `allow`) only what its record
and its active grant both hold (`allow` judges a lane's whole new set), its lanes' records carry the
same `grant` and `expires`, and a root widens the sub only within the grant. The lane authority
guard, its exec-time shims and pre-push hook and forge-task hold a record that names a grant or an
expiry only while the grant's record here stands (present, readable, not revoked, not expired) and
the record's expiry is ahead, and only in the repository the command acts on when the grant and
that repository's [authority] never_delegate allow it; a mirror on another machine holds until its
own expiry, or until a revocation reaches it.

Answers flow down by `send <sub>` citing the grant ID; the sub verifies it with `grant show <id>`,
which fails closed unless the grant is active and names its own start (lane, generation, pane) and
the root that owned it then. `grant list` lists yours (inside a coordinator lane, its start's own);
`grant revoke <id>` marks it revoked (kept for audit) and strips the capabilities of every lane record
carrying it, their mirrors included (an unreachable one is reported, exit 1, and holds until its
expiry); `close <sub>` revokes the sub's active grants, its holders' mirrors included. A sub on another machine verifies by its mirror's expiry and cannot pass a grant on
(the grant's record is not there).""",
    "brief": """`brief <lane>` writes the lane's assignment: your --task file (a section headed
Objective and one headed Acceptance, plus context, evidence and constraints)
between the fields below and the standing rules every lane gets beyond its root
contract (write scope, paid runs and model changes, lane-heavy, questions,
checkpoints, the result file and its RESULT: line). It is stored in the lane's directory on its machine, with a new
result file name, and `lane send <lane> --brief` submits the kickoff
prompt and waits on that file (until then `status` and `watch` keep the
previous task's). `brief` prints both paths and the prompt (Pi: lane_wait's
`prompt` and `result_file`). Run it again for a follow-up task on a kept lane.

--writes names what the lane may change (paths, an app, a database; repeat it);
--read-only: nothing but its result file. --branch defaults to the --wt-branch
it started with, else the branch of its local cwd; a writer needs one. --forge is the publication
authority it carries (default: commit locally only for a writer, none for a
reader); capabilities granted with `start --allow` or `allow` are listed. --skill, --check and
--service (a shared or rate-limited service and how this lane may use it) are
repeatable. Another live coordinator's lane: `lane help ownership`; with --take-over
the brief names your pane as its coordinator.""",
    "quota": """`quota` (or `quota list`) prints this machine's quota markers: the routes whose
provider reported its quota spent, each with its expiry. A marker is keyed by kind and model
(`pi/google-ai-ultra/gemini-4-neon`; the kind alone for a route without a model), lives in
<state dir>/.quota/ on the coordinator's machine and holds for every machine it starts
lanes on. While it holds, `start --role` on that route takes the role's declared fallback.

A wait or watch sets one when a lane fails and its harness's structured error is a quota
error: Pi's own message on Rex (its program status `error`), never the lane's pane text and
never `status`. It expires at the reset time the message gives, clamped to 5 min..24 h, else
after LANE_QUOTA_HOURS (default 2, clamped the same way) hours. That outcome then names the
recovery: close the lane, start it again with --role R --fallback and the same --cwd,
--machine and --allow, and resend its existing brief (none when it already ran on that
fallback or its role declares none); nothing restarts a lane by itself.

`quota mark <role|key> [--hours N]` sets one by hand (a role: its primary route; for Herdr,
whose Pi reports no structured error), `quota clear [<role|key>]` removes one or all. A lane
may list them but never mark or clear.""",
    "inventory": """`inventory` lists this machine's lane directories (<state dir>/<lane>/: put files,
briefs, --new-result files) with their size and state: active (a start or
mirror record, an empty start reservation too), released (positive release
evidence, <lane>.released), legacy (none: inventory only, never removed),
symlink (never followed), and leftovers of an interrupted prune. Each row says
whether `prune` would remove it and why not: a wait armed on the name, a record,
delivery record or live wait naming a path inside it, the name reused since, a
file newer than --days (default LANE_PRUNE_DAYS, 14, finite) or written
after the release. On a lane's machine only mirror records and live remote
waits name paths (no delivery records or briefs there). Read-only: it writes
nothing and only lstats inside a directory; it sizes every directory and prints
the total. Per machine: run it where the directories are (a remote lane's are
on its machine).""",
    "prune": """`prune` removes this machine's released lane directories: only with release
evidence for a lane that ran here (<lane>.released, written when a confirmed,
generation-stamped lane is released: by `close` for a local lane, by the lane's
machine when the coordinator's guarded close releases its mirror there) and
nothing newer than --days N (default LANE_PRUNE_DAYS, 14, finite) or
written after that release. It keeps every
directory `inventory` marks kept; legacy ones without evidence are only listed.
--dry-run lists what it would remove and why (same rules, stops scanning a
directory at its first fresh file). It collects under the records lock, scans
without it, rechecks the evidence and records under the lock, renames the
directory to a hidden .prune-<lane>-<token> beside it, scans that again (a `put`
that landed meanwhile puts it back) and only then deletes it, outside the lock.
Symlinks are removed, never followed; read-only files and directories are removed
too. It sizes only what it removes (no total). Per machine: run it where the
directories are. Refused inside a lane (--dry-run is not).

It also runs by itself, at most once a day per machine: after `close` released
a lane (a close-on-done too) and on a lane's machine after a guarded close
released its mirror, a detached background run removes exactly what `prune`
would (cutoff LANE_PRUNE_DAYS, at least 1 day, else skipped); start and
close only read the opt-out and a stamp, never scan. It logs one line per run
(removed, with sizes; kept, by state) to <state dir>/.auto-prune/log; legacy
directories stay inventory-only. LANE_AUTO_PRUNE=0 turns it off.""",
    "whoami": """`whoami` prints your own pane: the one whose agent session is yours
(CODEX_THREAD_ID, CLAUDE_CODE_SESSION_ID, ANTIGRAVITY_CONVERSATION_ID), else HERDR_PANE_ID.""",
}
# What several commands share: `lane help <topic>`.
TOPICS = {
    "machines": """With --machine <label> (a saved Herdr machine, `herdr machine list`) the lane
runs on that machine: login and --cwd (a path there) are checked there, the
lane opens in the workspace there labeled like yours (created without focus
when missing), and every later command follows the machine in the lane's
record: Herdr calls go through `herdr --machine`, result-file checks and the
--until-file watch run there through `lane remote` over one SSH session,
and the wait and its waker stay here. A result is copied to
<lane>.result.md in the state directory. An unreachable machine is reported,
never treated as a lane result. `start` also writes a mirror record
(<lane>.mirror) on the lane's machine and every wait on a remote lane runs as a
remote watch there, whose pid is <lane>.remote-pid: the laneguard plugin there
finds the lane and tells an armed wait apart; `close` releases the mirror. A
lane engine there that speaks another remote protocol refuses every op and names
the machine to sync.""",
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
LANE_HARNESS_GRACE_S (default 60 s) after its harness, before or after the
last send, and running for LANE_JOB_MIN_S (default 30 s), such as a CI or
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
name `start` gave it, else the start record here, else the mirror record a
remote lane's machine keeps; a pane that is no lane is told so, exit 1), appends a timestamped JSON line to <lane>.checkpoints in the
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
checkpoint does not count again. --checkpoint-file PATH (absolute, on the
lane's machine) adds a progress file: a line matching --checkpoint-pattern
(default ^CHECKPOINT) appended after the last send ends the wait the same way;
a wait that names another file or pattern than its send counts from when it
arms. A final RESULT: line wins over a checkpoint, and its outcome lists the
checkpoints recorded since the send. --no-checkpoints restores
the wait without them. Checkpoints are read where the result file is: on each
lane state change and at the file backstop, at most
LANE_CHECKPOINT_BACKSTOP_S (default 15 s) while they are watched; a wait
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
               queue`, or shows a Herdr notification if that fails. `codex
               queue` reaches only a coordinator on the shared app-server, not
               one started in embedded mode.
With no wait armed, laneguard notifies instead: a blocked lane, a result nobody
waits for, and "Coordinator pane <pane> stopped with N lane(s) nobody waits on".""",
    "state": """Each setting named here is read as LANE_<X>, its one name; the call bound also as
MUX_CALL_S (after LANE_CALL_S).
Every herdr call is bounded (its own --timeout plus LANE_CALL_S, default
60 s; herdr_unresponsive past it), and so is every remote op (the watch at its
timeout plus 90 s). A wait stopped by a signal (SIGTERM from a replacement or
Claude Code's TaskStop, SIGHUP, SIGINT) logs it and removes its pid file; a pid
file counts only while it names a lane wait on that lane. A harness that
restarted in the lane's recorded pane gets the lane's agent name back.

Log, pid, delivery record, event log, start record and checkpoints:
${XDG_STATE_HOME:-~/.local/state}/lane/<lane>.{log,pid,watch,sent,events,lane,checkpoints,seen,announced},
and the lane's directory <lane>/ (put files, --new-result files: `inventory`
lists them, `prune` removes released ones, by itself at most once a day after a
release unless LANE_AUTO_PRUNE=0: `help prune`).
<lane>.released is release evidence (a generation-stamped lane released here or,
on a lane's machine, its mirror released), kept while its directory is.
<lane>.sent is the lane's delivery record and <lane>.events its event log, both on
the coordinator's machine (`help history`);
the quota markers in .quota/ there too (`quota --help`);
on a lane's machine also <lane>.{mirror,remote-pid} (`seen`: the digest of the last result
a wait or watch delivered, which laneguard never announces as unread; `announced`: the
last one laneguard told the user about, which the next watch still reports). laneguard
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
delivered event and digest you acknowledged: via result, ack, close or send) and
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
                                       result, ack, close or send)
  guard, take-over                     `lane help ownership`: a warned drive of another
                                       coordinator's lane; a --take-over (owner, to)
  ended                                a wait or watch ended telling nothing: timeout,
                                       replaced, stopped, coordinator_gone,
                                       unreachable, herdr_unresponsive, error, or
                                       not_delivered (a Codex wake that failed: the
                                       outcome stays owed and is told again)
A wait or watch writes its outcome once you have it: after printing it, or once
`codex queue` took it. Lines keep RESULT: lines, checkpoint texts (capped),
states, digests, pids, panes and times, never bodies, briefs or prompts. The
lane's machine writes none of it: there `.seen`, `.checkpoints` and the mirror
record stay as they were. A send marker written before v2 (or by an older
lane engine) has no delivered or last: its fresh result counts as not told, and
history starts with the first event logged. `lane history <lane>` prints it.""",
    "ownership": """Only a lane's coordinator (the pane that started it, recorded as `coordinator`) drives it:
`send` (a pane ID too), `allow`, `brief` and `put` from another pane go through the gated guard
lane_ownership, judged as `close` judges its refusal: on the coordinator's own multiplexer (Rex or
Herdr), here on the coordinator's machine for a --machine lane, before anything reaches the lane's
machine. An orphan (its coordinator pane gone) is anyone's; `wait`, `watch`, `read`, `result` and
`history` send nothing and are never judged. The mode: MUX_GUARD_LANE_OWNERSHIP for one call, else
`[guards] lane_ownership` in ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml, else warn (an invalid
value warns and reads as warn).
  off       silent
  warn      proceeds, prints one line naming the owner, logs a `guard` event in `lane history`
  enforce   refuses (exit 1, nothing changed) naming the owner and --take-over
--take-over (any mode) makes your own pane the lane's coordinator in its start record (the lane
leaves the old pane's `status`), says so, and logs a `take-over` event; then the command runs. Each
command judges only once its own arguments are valid: an invalid one changes no owner and logs
nothing; `allow` on a --machine lane records its take-over only once that machine took the change.
Only `send` takes a pane ID. On a --machine lane's own machine (its mirror record), `send` by name or
pane ID is judged too: its coordinator is another machine's pane, taken as live (warn: one line and a
`guard` event in that machine's history; enforce: refused, MUX_GUARD_LANE_OWNERSHIP=off the way
through for one call); --take-over there is refused (the start record is on the coordinator's
machine). A Herdr pane's REX_BLOCK inherited from the Rex terminal around it (HERDR_ENV=1, MUX_BACKEND
not rex) is not your Rex block. `close` keeps its own refusal and its --take-over, which releases the
lane, whatever this guard's mode. A coordinator lane (`start --help`, --role coordinator) drives only the
lanes it started, --take-over included, whatever this guard's mode.""",
}
DIALOG_RULE = ("answer it only within the assignment, else it goes to the user with your question tool, quoted with "
               "its options; never a blind Enter")
# What a delegated root needs beyond its root contract, which already states English with the coordinator,
# delegation nesting at most one coordinator level, never reverting others' work, one writer, secrets handling,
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
  own with `lane` (start, brief, send, watch, close), one level only: they never
  start lanes, and you never start another coordinator lane, drive a lane you did
  not start or grant one a capability you do not hold. Answer their questions
  within this assignment; send the rest up with `lane checkpoint --kind question`.
  Close your lanes before your result."""

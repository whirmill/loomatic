"""Constants: the documented LANE_* settings (docs/mux.md, "Lane settings") read from the environment, the rest module
constants (mux_shared.constant: only the test kit changes one)."""
from __future__ import annotations

import re
from dataclasses import dataclass

from mux_shared import call_s_env, constant, lane_env, lane_env_float

RESUME_MS = 20_000
FILE_POLL_MS = 5_000  # without the event bus only
# With it: re-read the file this often even without an event (a missed transition).
FILE_BACKSTOP_S = lane_env_float("FILE_BACKSTOP_S", 60)
# A lane idle this long with no RESULT: line and no state change wakes the wait anyway.
IDLE_GRACE_S = lane_env_float("IDLE_GRACE_S", 300)
# ...unless the lane's own background shell (see own_job) has run at least this long.
JOB_MIN_S = constant("mux_lane.config.JOB_MIN_S", 30.0)
# An idle lane still on its own job with no RESULT: line is reported once per send after this long.
JOB_NOTICE_S = lane_env_float("JOB_NOTICE_S", 1200)
# A shell its harness started this long after itself is a job, not an MCP server or startup helper.
HARNESS_GRACE_S = constant("mux_lane.config.HARNESS_GRACE_S", 60.0)
SHELLS = frozenset(("sh", "bash", "zsh", "dash", "ksh", "fish"))
# A harness error at the bottom of a settled lane's screen, by the harness's own markers only:
# a Codex error line (■), Claude's "API Error", its usage-limit, login and model banners, and Antigravity's
# warning-signed quota refusal ("⚠ Individual quota reached. ... Resets in ..."; on Herdr agy's turn still reads
# done, only Rex's root record says error). A lane's own words or its tools' output (403 Forbidden,
# "Error: ECONNREFUSED") never match, except Claude's texts below, whose ⎿ is optional here: a line of a Claude
# lane that starts with one of them makes it FAILED, but sets a quota marker only after its ⎿ (quota.DETECTORS).
# quota.source_of relies on it: a failed lane's detail it matches is a screen line, classified only by its
# harness's screen banners (quota.DETECTORS), so a Pi error text added here would stop Rex's structured Pi error
# of that text from setting a marker.
ERROR_LINE = re.compile(
    r"^(?:■\s*\S"
    r"|⚠\ufe0f?\s*(?:[\w-]+ )?quota (?:reached|exceeded)\b"
    r"|(?:⎿\s*)?(?:API Error\b"
    r"|(?:Claude )?(?:usage|\d+-hour|weekly|opus) limit (?:reached|hit)\b"
    r"|You've hit your (?:usage |weekly )?limit\b"
    r"|Invalid API key\b|Please run /login\b|Not logged in\b"
    r"|There's an issue with the selected model\b"
    r"|.*\bmodel\b.*\b(?:is not supported|does not exist)\b))", re.I)
ERROR_TAIL = 6  # error markers count only on the last few screen lines (the input box and status line below them)
SCREEN_TAIL = 12
RESULT_LINE = re.compile(r"[\s>*_`#-]*RESULT:")
DONE_LINE = re.compile(r"[\s>*_`#-]*RESULT:[\s*_`]*done\b", re.I)
SETTLE_MS = 300_000
CLOSE_WAIT_MIN = 10
# Anything but working: a Codex lane read from its screen may stay `unknown`.
SETTLED_UNTIL = ("idle", "done", "blocked", "unknown")
# What a close takes as settled without --force: `unknown` (no report, nothing read off its screen) may still
# work, so close and --close-on-done wait for one of these instead (#159).
KNOWN_SETTLED = ("idle", "done", "blocked")
SETTLED = tuple(arg for state in SETTLED_UNTIL for arg in ("--until", state))  # as herdr agent wait flags
SUBMIT_MS = 60_000
START_READY_S = 15
# The forwarding interface (D16, forwarding.py and forwarded.py): one integer every forwarded command carries; a
# target with another number refuses before doing anything and names the machine to sync. 2 (stage 13 B7): the lane's
# assignment record on its machine, the caller's cursor on the caller's (an interface-1 machine would judge a forwarded
# wait by the caller's send marker alone and never return the cursor: both sides refuse it).
FORWARD_INTERFACE = 2
# Every herdr or rex call is bounded: its own --timeout plus this, or this alone (a wedged server). LANE_CALL_S,
# else MUX_CALL_S (mux_shared.CALL_S_NAMES).
CALL_S = float(call_s_env() or 60)
# Bounded waits for the state directory flock: `send` errors cleanly past this, post-outcome flush hands off
# to a detached flusher past this, and the detached flusher caps its own wait at FLUSHER_TIMEOUT_S.
LOCK_TIMEOUT_S = constant("mux_lane.config.LOCK_TIMEOUT_S", 10.0)
FLUSH_LOCK_TIMEOUT_S = float(lane_env("FLUSH_TIMEOUT_S") or LOCK_TIMEOUT_S)
FLUSHER_TIMEOUT_S = lane_env_float("FLUSHER_TIMEOUT_S", 120)
STOPPED_FLUSH_TIMEOUT_S = 2.0
FLUSH_SWEEP_AGE_S = 86_400.0  # autoprune sweeps/replays .claims/flush-*.json older than 1 day
# The bound on `codex queue` (processes.wake): past it the Codex wake falls back to a notification.
CODEX_QUEUE_TIMEOUT_S = constant("mux_lane.config.CODEX_QUEUE_TIMEOUT_S", 30.0)
# Archives of closed lanes older than this go (pruning.py): `lane prune`, and close, which removes at most PRUNE_AT_CLOSE
# of them and starts none past PRUNE_BOUND_S.
PRUNE_DAYS = lane_env_float("PRUNE_DAYS", 14)
PRUNE_AT_CLOSE = 20
PRUNE_BOUND_S = 2.0
REMOTE_BACKSTOP_S = 10  # a follow with an `alive` check asks it this often
RESULT_TEXT_MAX = 1_000_000
FRESH_MAIN_S = constant("mux_lane.config.FRESH_MAIN_S", 60.0)  # bound for git-ff-default
TRUST_READY_MS = 90_000  # readiness after the trust dialog, like `herdr agent start --timeout`


@dataclass(frozen=True)
class TrustDialog:
    """A harness's workspace-trust dialog by its lines (spaces collapsed): from the last header to the footer."""
    header: re.Pattern[str]
    question: re.Pattern[str]
    yes: re.Pattern[str]
    footer: re.Pattern[str]
    cursor: str  # the selected option's marker

    def find(self, lines: list[str]) -> tuple[int, int] | None:
        """This dialog on screen: (cursor row, "Yes" row) among its lines, else None."""
        headers = [index for index, line in enumerate(lines) if self.header.match(line)]
        if not headers:
            return None
        footer = next((index for index in range(headers[-1], len(lines)) if self.footer.match(lines[index])), None)
        if footer is None:
            return None
        dialog = lines[headers[-1]:footer]
        cursors = [index for index, line in enumerate(dialog) if line.startswith(self.cursor)]
        yes = [index for index, line in enumerate(dialog) if self.yes.match(line)]
        if not any(self.question.search(line) for line in dialog) or len(cursors) != 1 or len(yes) != 1:
            return None
        return cursors[0], yes[0]


# Claude Code's workspace-trust dialog (2.1.332), as `herdr agent read` shows it with spaces collapsed:
#   Accessing workspace: / <path> / Quick safety check: Is this a project you created or one you trust? ...
#   ❯ No, exit / Yes, I trust this folder / Enter to confirm · Esc to cancel
CLAUDE_TRUST = TrustDialog(re.compile(r"^Accessing workspace:"),
                           re.compile(r"Is this a project you created or one you trust\?"),
                           re.compile(r"^(?:❯\s*)?Yes, I trust this folder$"), re.compile(r"^Enter to confirm\b"), "❯")
# Antigravity's (agy 1.5.25), the same way (Rex reports it as blocked "Trust this folder?"):
#   Accessing workspace: / <path> / Do you trust the contents of this project? / Antigravity CLI requires ...
#   > Yes, I trust this folder / No, exit / ↑/↓ Navigate · enter Confirm
AGY_TRUST = TrustDialog(re.compile(r"^Accessing workspace:"), re.compile(r"^Do you trust the contents of this project\?"),
                        re.compile(r"^(?:>\s*)?Yes, I trust this folder$"),
                        re.compile(r"^(?:↑/↓\s*)?Navigate · enter Confirm\b"), ">")
# Codex's folder-trust dialog (0.174.0, even under the lane's bypass flags; Rex reports it as blocked, record id
# "startup/trust"), the same way (in a worktree or subdirectory a "Note: ... apply to the repository root" comes
# before the question):
#   Folder access / <path> / Trust this folder? Codex can read, edit, and run files here, ...
#   › 1. Trust and continue / 2. Back to Agent Command Center / enter continue · esc back · ⌃c quit
CODEX_TRUST = TrustDialog(re.compile(r"^Folder access$"), re.compile(r"^Trust this folder\?"),
                          re.compile(r"^(?:›\s*)?1\. Trust and continue$"),
                          re.compile(r"^enter continue · esc back\b"), "›")

LANE_NAME = re.compile(r"[a-z][a-z0-9_-]{0,31}")
# A checkpoint ends a wait without settling it: this exit code (foreground) and a CHECKPOINT outcome.
CHECKPOINT_EXIT = 4
CHECKPOINT_PATTERN = "^CHECKPOINT"
# A checkpoint's kind (`checkpoint --kind`, the `kind` of its .meta/checkpoints line), the default first: a summary
# is news a watch may batch (`watch --coalesce-s`); the others wake it at once. A line without a kind (recorded
# before kinds) or with one this copy does not know, are summaries.
CHECKPOINT_KINDS = ("summary", "question", "alert")
# With checkpoints on, the file backstop is at most this: a checkpoint changes no lane state.
CHECKPOINT_BACKSTOP_S = constant("mux_lane.config.CHECKPOINT_BACKSTOP_S", 15.0)
REPLACED_EXIT = 5  # a wait replaced by a newer send or wait on its lane: not an event
# watch or wait not armed: a lane named holds a delivered result not acknowledged, or every lane named settled
# with its result acknowledged. Not a lane result; argparse errors share it and are no outcome either.
NOT_ARMED_EXIT = 2
RESULT_LINES = 200  # `result` prints at most this many last lines by default
WATCH_POLL_S = constant("mux_lane.config.WATCH_POLL_S", 5.0)  # `watch`: lanes on this machine
# `watch`: how often it checks its lanes' records and send markers with no event (a stat each: they are read
# only when changed).
WATCH_TICK_S = constant("mux_lane.config.WATCH_TICK_S", 10.0)
PUT_MAX = 1_000_000
PUT_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}")
BRANCH_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9._/-]{0,199}")
ASYNC_REFUSAL = ("refused: this runs as `... &` inside a compound shell command (SIGINT and SIGQUIT are ignored, "
                 "as a shell starts an asynchronous list), so its outcome would wake nobody: the harness wakes on "
                 "the exit of the command it runs, not of a job inside it. Run one command per lane, never "
                 "`a & b & wait`: in Claude Code one run_in_background command each. Nothing was sent. "
                 "(LANE_ASYNC_OK=1 skips this check for a harness that ignores both "
                 "signals itself.)")
# Full access, plus a lean Claude lane: never the Chrome integration. agy's full access is its
# skip-permissions flag in its Default agent mode (AGY_SESSION), Claude's bypassPermissions equivalent.
# `lane start --role`: the roles a routing table may route (routing.py).
ROLES = ("writer", "review", "ops", "coordinator")
# Roles a routing table may no longer route, each with the issue that retired it: a table that still has one is
# refused naming it (routing.load_table), as any unknown role is.
RETIRED_ROLES = {"test-author": "#155", "harness-verify": "#155"}
# How deep coordinator lanes nest (docs/principles.md 5): a root's lanes are depth 1, a coordinator lane's lanes
# its depth + 1. A coordinator lane at depth d starts lanes when d <= LANE_MAX_DEPTH, and a coordinator lane only
# when d + 1 <= LANE_MAX_DEPTH (a root is depth 0); the default, 1, is one level below the root: a root's coordinator
# lanes start plain lanes only (starting.depth_refusal). A value that is not a whole number >= 0 is refused there.
MAX_DEPTH_DEFAULT = 1


def max_depth() -> int | None:
    """LANE_MAX_DEPTH, read at each start; None when it is not a whole number >= 0 (a start refuses it)."""
    value = (lane_env("MAX_DEPTH") or str(MAX_DEPTH_DEFAULT)).strip()
    return int(value) if value.isdigit() and value.isascii() else None


ACCESS = {
    "agy": ["--dangerously-skip-permissions"],
    "claude": ["--permission-mode", "bypassPermissions", "--no-chrome"],
    "codex": ["--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust"],
    "pi": [],
}
# An agy lane's --settings (for its session only, never saved): the Default agent mode, so no `auto` (whose
# sandbox and reviewer agent stand between its commands and the machine) and no status-bar mode at all; with
# --dangerously-skip-permissions every tool call is approved, as Claude's bypassPermissions. The
# lane's trusted workspace joins it under the same-origin trust rule (trust.session_trust).
AGY_SESSION = {"agentMode": ""}
# Exported in a lane's pane before its root starts, by kind, whatever the user's shell defaults: a Claude lane
# never fetches the claude.ai connectors and loads neither the Artifact tool nor Claude-drafted feedback;
# documented per-session switches, account-independent.
LANE_ENV = {
    "claude": {"ENABLE_CLAUDEAI_MCP_SERVERS": "false", "CLAUDE_CODE_DISABLE_ARTIFACT": "1", "CLAUDE_CODE_SEND_FEEDBACK": "0"},
}
# A lane harness's own arguments after its full access, by kind, for its session only (never saved). None today:
# Pi's one-time fullscreen Radius intro is marked shown by the managed Pi settings (`radiusIntroShown`,
# docs/pi-harness.md), so a Pi lane keeps Pi's default fullscreen TUI.
LANE_ARGS: dict[str, list[str]] = {}

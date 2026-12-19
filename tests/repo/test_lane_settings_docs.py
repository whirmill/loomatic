"""No document names a lane setting that became a module constant with #234 (stage 13c, P3), nor the test kit's seam
for module constants (LOOMATIC_TEST_CONSTANTS, loomatic_testkit.constants): what a user reads names only the
settings the lane tools read (tools/loomux/internal/lane/settings_test.go)."""
from __future__ import annotations

import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
TEST_CONSTANTS = "LOOMATIC_TEST_CONSTANTS"
# The settings that became module constants with #234 (P3; P2 for lane-heavy's, whose LANE_HEAVY_DIR_REQUIRED retired;
# B8 for the Codex wake-up's queue bound), and those retired with their mechanism (B5: the watch's batch window and the
# delivery ledger's flush bounds; D2: the daily auto-prune's opt-out).
FORMER = frozenset({
    "LANE_CHECKPOINT_BACKSTOP_S", "LANE_JOB_MIN_S", "LANE_HARNESS_GRACE_S", "LANE_LOCK_TIMEOUT_S", "LANE_FRESH_MAIN_S",
    "LANE_WATCH_POLL_S", "LANE_WATCH_TICK_S", "LANE_START_READY_S", "LANE_REX_STREAM_READY_S",
    "LANE_REX_PASTE_SETTLE_S", "LANE_REX_QUIET_READY_S", "LANE_REX_SUBMIT_S", "LANE_REX_NO_EVENTS_POLL_S",
    "LANE_REX_RUNNER", "LANE_MACHINE_LABEL", "LANE_REMOTE_TOOL", "LANE_BIN", "LANE_LOCK_TRACE",
    "LANE_GUARD_SERVICE_BIN", "LANE_CODEX_QUEUE_TIMEOUT_S",
    "LANE_HEAVY_POLL_S", "LANE_HEAVY_NICE", "LANE_HEAVY_WAIT_MIN", "LANE_HEAVY_CPU_SAMPLE_S", "LANE_HEAVY_BIN",
    "LANE_HEAVY_DIR_REQUIRED", "LANE_WATCH_COALESCE_S", "LANE_FLUSH_TIMEOUT_S", "LANE_FLUSHER_TIMEOUT_S",
    "LANE_AUTO_PRUNE",
})


def documents() -> list[Path]:
    """What a user reads: the runbooks, skills, contracts and their rendered copies, package READMEs and the lane
    help texts."""
    paths = [*(ROOT / "docs").rglob("*.md"), *(ROOT / "skills").rglob("*.md"), *(ROOT / "contracts").rglob("*"),
             *(ROOT / "pi-packages").glob("*/README.md"), *(ROOT / "tools").glob("*/README.md"),
             ROOT / "README.md", ROOT / "AGENTS.md", ROOT / "CLAUDE.md", ROOT / "GEMINI.md",
             ROOT / "tools/loomux/internal/lane/texts.go"]
    assert (ROOT / "tools/loomux/internal/lane/texts.go").is_file(), "the lane help texts moved"
    return sorted(path for path in paths if path.is_file())


def test_the_documents_name_no_former_setting_nor_the_test_seam() -> None:
    word = re.compile(r"\b(" + "|".join(sorted([*FORMER, TEST_CONSTANTS])) + r")\b")
    named = {str(path.relative_to(ROOT)): sorted(set(word.findall(path.read_text(errors="replace"))))
             for path in documents()}
    assert len(named) > 20
    assert {path: names for path, names in named.items() if names} == {}

package repo

// The port of test_lane_settings_docs.py (#312): no document names a lane setting that became a module constant with
// #234 (stage 13c, P3), nor the test kit's seam for module constants (LOOMATIC_TEST_CONSTANTS): what a user reads names
// only the settings the lane tools read (tools/loomux/internal/lane/settings_test.go).

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const testConstantsName = "LOOMATIC_TEST_CONSTANTS"

// formerLaneSettings are the settings that became module constants with #234 (P3; P2 for lane-heavy's, whose
// LANE_HEAVY_DIR_REQUIRED retired; B8 for the Codex wake-up's queue bound), and those retired with their mechanism
// (B5: the watch's batch window and the delivery ledger's flush bounds; D2: the daily auto-prune's opt-out).
var formerLaneSettings = []string{
	"LANE_CHECKPOINT_BACKSTOP_S", "LANE_JOB_MIN_S", "LANE_HARNESS_GRACE_S", "LANE_LOCK_TIMEOUT_S", "LANE_FRESH_MAIN_S",
	"LANE_WATCH_POLL_S", "LANE_WATCH_TICK_S", "LANE_START_READY_S", "LANE_REX_STREAM_READY_S",
	"LANE_REX_PASTE_SETTLE_S", "LANE_REX_QUIET_READY_S", "LANE_REX_SUBMIT_S", "LANE_REX_NO_EVENTS_POLL_S",
	"LANE_REX_RUNNER", "LANE_MACHINE_LABEL", "LANE_REMOTE_TOOL", "LANE_BIN", "LANE_LOCK_TRACE",
	"LANE_GUARD_SERVICE_BIN", "LANE_CODEX_QUEUE_TIMEOUT_S",
	"LANE_HEAVY_POLL_S", "LANE_HEAVY_NICE", "LANE_HEAVY_WAIT_MIN", "LANE_HEAVY_CPU_SAMPLE_S", "LANE_HEAVY_BIN",
	"LANE_HEAVY_DIR_REQUIRED", "LANE_WATCH_COALESCE_S", "LANE_FLUSH_TIMEOUT_S", "LANE_FLUSHER_TIMEOUT_S",
	"LANE_AUTO_PRUNE",
}

// laneDocuments is what a user reads: the runbooks, skills, contracts and their rendered copies, package READMEs and
// the lane help texts.
func laneDocuments(t *testing.T) []string {
	root := repoRoot(t)
	texts := filepath.Join(root, "tools/loomux/internal/lane/texts.go")
	if !isFile(texts) {
		t.Fatal("the lane help texts moved")
	}
	markdown := func(path string) bool { return strings.HasSuffix(path, ".md") }
	paths := append(walkFiles(t, filepath.Join(root, "docs"), markdown), walkFiles(t, filepath.Join(root, "skills"), markdown)...)
	paths = append(paths, walkFiles(t, filepath.Join(root, "contracts"), nil)...)
	paths = append(paths, glob(t, root, "pi-packages/*/README.md")...)
	paths = append(paths, glob(t, root, "tools/*/README.md")...)
	for _, name := range []string{"README.md", "AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
		paths = append(paths, filepath.Join(root, name))
	}
	paths = append(paths, texts)
	var found []string
	for _, path := range paths {
		if isFile(path) {
			found = append(found, path)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestTheDocumentsNameNoFormerSettingNorTheTestSeam(t *testing.T) {
	names := append(slices.Clone(formerLaneSettings), testConstantsName)
	slices.Sort(names)
	word := regexp.MustCompile(`\b(` + strings.Join(names, "|") + `)\b`)
	documents := laneDocuments(t)
	if len(documents) <= 20 {
		t.Fatalf("only %d documents", len(documents))
	}
	for _, path := range documents {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if found := word.FindAllString(strings.ToValidUTF8(string(data), "�"), -1); len(found) > 0 {
			slices.Sort(found)
			t.Errorf("%s names %v", rel(t, repoRoot(t), path), slices.Compact(found))
		}
	}
}

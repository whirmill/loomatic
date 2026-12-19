package heavy

// tools/mux/tests/lane/test_lane_heavy_only.py: lane-heavy is the only heavy-slot limiter name (#74). Its installer,
// wt-hydrate (tools/helpers), `lane help`/`lane status`/cap_check (the lane engine) and HEAVY_BIN (mux_lane.api)
// halves are not lane-heavy's and are ported with those units.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

var forbiddenHeavyTokens = []string{"herdr-heavy", "HERDR_HEAVY_", "/tmp/herdr-heavy"}

// onlyCase is lane-heavy in a clean environment (HOME, XDG, the system PATH only) with no slot directory set.
func onlyCase(t *testing.T, extra ...string) *heavyCase {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	home := filepath.Join(base, "home")
	os.MkdirAll(home, 0o755)
	h := &heavyCase{t: t, base: base, dir: filepath.Join(base, "slots")}
	h.env = gokit.With(gokit.Env(t, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local/state"), "PATH="+gokit.SystemPath(), "LANG=C.UTF-8",
		"LC_ALL=C.UTF-8"), extra...)
	t.Cleanup(h.cleanup)
	return h
}

// ownDefault points lane-heavy's default slot directory under base (never the machine's /tmp/lane-heavy-<uid>).
func ownDefault(t *testing.T, h *heavyCase) string {
	env, err := gokit.Constants(h.env, map[string]any{"mux_heavy.DEFAULT_ROOT": filepath.Join(h.base, "default-tmp")})
	if err != nil {
		t.Fatal(err)
	}
	h.env = withoutKey(env, "LANE_HEAVY_DIR")
	return fmt.Sprintf("%s/default-tmp/lane-heavy-%d", h.base, os.Getuid())
}

func withoutKey(env []string, key string) []string {
	var out []string
	for _, entry := range env {
		if !strings.HasPrefix(entry, key+"=") {
			out = append(out, entry)
		}
	}
	return out
}

const slotProbe = `printf '%s|%s\n' "${LANE_HEAVY_SLOT-None}" "${HERDR_HEAVY_SLOT-None}"`

// test_herdr_heavy_removed_from_repo_manifest_and_install: the installer half (PR B's manifest); here, the name.
func TestHerdrHeavyRemovedFromRepoManifestAndInstall(t *testing.T) {
	for _, token := range forbiddenHeavyTokens {
		lacks(t, Doc, token)
	}
	has(t, Doc, "lane-heavy")
}

// test_lane_heavy_without_herdr_uses_default_lane_heavy_dir
func TestLaneHeavyWithoutHerdrUsesDefaultLaneHeavyDir(t *testing.T) {
	h := onlyCase(t, "TMPDIR=/ignored-tmp")
	expected := ownDefault(t, h)
	report := h.status()
	want(t, []any{report["dir"], report["dir_source"]}, []any{expected, "default"})
}

// test_lane_heavy_without_herdr_exports_lane_heavy_slot_only
func TestLaneHeavyWithoutHerdrExportsLaneHeavySlotOnly(t *testing.T) {
	h := onlyCase(t)
	h.env = gokit.With(h.env, "LANE_HEAVY_DIR="+h.dir)
	done := h.run([]string{"--", "sh", "-c", slotProbe})
	want(t, []any{done.code, done.stdout}, []any{0, "1|None\n"})
}

// test_lane_heavy_env_max_and_budget_neutral_only
func TestLaneHeavyEnvMaxAndBudgetNeutralOnly(t *testing.T) {
	h := onlyCase(t)
	h.env = gokit.With(h.env, "LANE_HEAVY_DIR="+h.dir)
	baseline := h.status()
	defaultMax, defaultBudget := baseline["max"].(float64), baseline["lane_budget"].(float64)
	if defaultMax < 2 || baseline["lane_budget_source"] != "default" {
		t.Fatal(baseline)
	}
	want(t, h.status("LANE_HEAVY_MAX=1")["max"], 1)
	want(t, h.status("HERDR_HEAVY_MAX=1")["max"], defaultMax)
	both := h.run([]string{"status", "--json"}, "LANE_HEAVY_MAX=3", "HERDR_HEAVY_MAX=1")
	lacks(t, both.stderr, "overrides")
	want(t, h.status("LANE_HEAVY_MAX=3", "HERDR_HEAVY_MAX=1")["max"], 3)
	custom := fmt.Sprint(int(defaultBudget) + 7)
	neutral := h.status("LANE_HEAVY_LANE_BUDGET=" + custom)
	want(t, []any{fmt.Sprint(neutral["lane_budget"]), neutral["lane_budget_source"]},
		[]any{custom, "LANE_HEAVY_LANE_BUDGET"})
	for _, value := range []string{custom, "bogus"} {
		legacy := h.status("HERDR_HEAVY_LANE_BUDGET=" + value)
		want(t, []any{legacy["lane_budget"], legacy["lane_budget_source"]}, []any{defaultBudget, "default"})
		if _, ok := legacy["lane_budget_note"]; ok {
			t.Fatal(legacy)
		}
	}
	bad := h.status("LANE_HEAVY_LANE_BUDGET=bogus")
	want(t, bad["lane_budget"], defaultBudget)
	has(t, fmt.Sprint(bad["lane_budget_note"]), "LANE_HEAVY_LANE_BUDGET")
}

// test_lane_heavy_dir_slot_and_wait_env_ignore_legacy
func TestLaneHeavyDirSlotAndWaitEnvIgnoreLegacy(t *testing.T) {
	h := onlyCase(t)
	expected := ownDefault(t, h)
	for _, legacy := range []string{"HERDR_HEAVY_DIR=" + h.dir, "HERDR_HEAVY_DIR_REQUIRED=1"} {
		report := h.status(legacy)
		want(t, []any{report["dir"], report["dir_source"]}, []any{expected, "default"})
	}
	inSlot := h.run([]string{"--", "sh", "-c", slotProbe}, "LANE_HEAVY_SLOT=held")
	want(t, []any{inSlot.code, inSlot.stdout}, []any{0, "held|None\n"})
	legacySlot := h.run([]string{"--", "sh", "-c", slotProbe}, "LANE_HEAVY_DIR="+h.dir, "HERDR_HEAVY_SLOT=held")
	want(t, []any{legacySlot.code, legacySlot.stdout}, []any{0, "1|held\n"})
	knobs := h.run([]string{"--", "true"}, "LANE_HEAVY_DIR="+h.dir, "HERDR_HEAVY_WAIT_MIN=bogus",
		"HERDR_HEAVY_POLL_S=bogus", "HERDR_HEAVY_NICE=bogus", "LANE_HEAVY_WAIT_MIN=bogus", "LANE_HEAVY_POLL_S=bogus",
		"LANE_HEAVY_NICE=bogus")
	want(t, knobs.code, 0)
}

// test_lane_texts_and_help_contain_no_legacy_heavy_names (lane-heavy's texts: help, an option error, the timeout)
func TestLaneTextsAndHelpContainNoLegacyHeavyNames(t *testing.T) {
	h := onlyCase(t)
	helped := h.run([]string{"--help"})
	want(t, helped.code, 0)
	for _, part := range []string{"lane-heavy", "LANE_HEAVY_", "/tmp/lane-heavy-"} {
		has(t, helped.stdout, part)
	}
	bad := h.run([]string{"--bogus-flag"})
	want(t, bad.code, 2)
	has(t, bad.stderr, "lane-heavy")
	h.env = gokit.With(h.env, "LANE_HEAVY_DIR="+h.dir, "LANE_HEAVY_MAX=1")
	h.hold(nil)
	timedOut := h.run([]string{"--wait-min", "0", "--", "true"})
	want(t, timedOut.code, 75)
	has(t, timedOut.stderr, "lane-heavy")
	has(t, timedOut.stderr, "--wait-min N")
	for _, token := range forbiddenHeavyTokens {
		lacks(t, helped.stdout, token)
		lacks(t, bad.stderr, token)
		lacks(t, timedOut.stderr, token)
	}
}

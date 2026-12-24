package lane

// tools/mux/tests/lane/test_lane_heavy_only.py, the lane's halves: the report's HEAVY_BIN seam, and `lane help all`,
// `lane status` and the start's load check naming no legacy heavy name. (The lane-heavy halves are
// tools/loomux/internal/heavy's; the hermetic_env half is the Go test kit's, tests/gokit's Scrub.)

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// The legacy names, spelled in parts (onlyengine2_test.go; the tracked-files guard flags them whole).
var forbiddenHeavyTokens = []string{legacyHeavy, legacyHeavyEnv, "/tmp/" + legacyHeavy}

func legacyHeavyIn(text string) string {
	for _, token := range forbiddenHeavyTokens {
		if strings.Contains(text, token) {
			return token
		}
	}
	return ""
}

func TestHeavyReportAndHermeticGuardUseLaneHeavyEnvOnly(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	root := t.TempDir()
	fake := root + "/fake-heavy"
	writeScript(t, fake, "#!/bin/sh\necho '{\"max\": 77, \"lane_budget\": 33, \"load\": [0.1], \"cores\": 8, \"slots\": []}'\n")
	t.Setenv("LANE_HEAVY_DIR", root+"/slots")
	t.Setenv("LOOMATIC_TEST_CONSTANTS", `{"mux_lane.api.HEAVY_BIN": "`+fake+`"}`)
	neutral := HeavyReport(false)
	if neutral == nil || !jsonvalue.Eq(neutral.Value("max"), 77) || !jsonvalue.Eq(neutral.Value("lane_budget"), 33) {
		t.Fatal(neutral)
	}
	t.Setenv("LOOMATIC_TEST_CONSTANTS", "{}")
	t.Setenv(legacyHeavyEnv+"BIN", fake)
	if legacy := HeavyReport(false); legacy == nil || jsonvalue.Eq(legacy.Value("max"), 77) {
		t.Error(legacyHeavyEnv+"BIN was not ignored:", legacy)
	}
}

func TestLaneTextsAndHelpContainNoLegacyHeavyNames(t *testing.T) {
	l := newLifecycle(t)
	for _, backend := range []string{"LOOMUX_BACKEND=herdr", "LOOMUX_BACKEND=rex", "LOOMUX_BACKEND="} {
		shown := l.lane([]string{"help", "all"}, backend)
		if shown.code != 0 || legacyHeavyIn(shown.stdout) != "" {
			t.Error(backend, shown.code, legacyHeavyIn(shown.stdout))
		}
	}
	status := l.lane([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout, "lane-heavy") || legacyHeavyIn(status.stdout) != "" {
		t.Error(status)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LANE_HEAVY_DIR", t.TempDir())
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	texts := map[string]string{}
	for key, report := range map[string]string{
		"ok":         `{"load": [0.2], "cores": 8, "lane_budget": 5, "lane_budget_source": "LANE_HEAVY_LANE_BUDGET", "slots": [], "max": 2}`,
		"unavail":    `{}`,
		"legacy_src": `{"load": [0.2], "cores": 8, "lane_budget": 5, "lane_budget_source": "` + legacyHeavyEnv + `LANE_BUDGET", "slots": [], "max": 2}`,
	} {
		text, err := CapCheck("demo", false, jsonvalue.DecodeObject(report))
		if err != nil {
			t.Fatal(key, err)
		}
		texts[key] = text
	}
	if !strings.Contains(texts["ok"], "lane-heavy") || !strings.Contains(texts["ok"], "LANE_HEAVY_LANE_BUDGET") || !strings.Contains(texts["unavail"], "lane-heavy") {
		t.Error(texts)
	}
	for key, text := range texts {
		if token := legacyHeavyIn(text); token != "" {
			t.Errorf("%q in cap_check[%s]: %q", token, key, text)
		}
	}
}

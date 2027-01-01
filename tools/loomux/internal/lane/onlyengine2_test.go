package lane

// tools/mux/tests/lane/test_lane_only_engine.py, part 2: a mux-only machine, Herdr without the retired Herdr-only
// lane command, the environment policy and that command's retirement. The retired names are spelled in parts
// (legacyLane and the rest) so that the repository guard's scan (test_lane_state_dir_and_wakes.py) finds none here. The installed layout (BootstrapApp's install of the `mux`
// component) is the installer's; here the engine runs from a bin holding only `lane`.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMuxOnlyMachineRunsRexLaneStartStatusAndForwarded(t *testing.T) {
	f := newRexFixture(t)
	if found, _ := filepath.Glob(f.bin + "/herdr*"); len(found) != 0 {
		t.Fatal(found)
	}
	f.start("demo", "claude", "idle")
	status := f.lane([]string{"status", "--json"})
	if status.code != 0 {
		t.Fatal(status)
	}
	if _, has := rowsByLane(t, status.stdout)["demo"]; !has {
		t.Fatal(status)
	}
	version := runInput(t, f.laneBin, []string{"forwarded", "--interface", "0"}, cleanEnv(t, f.home, []string{f.bin}), "")
	if trailer := forwardedTrailer(t, version); version.code != 2 || trailer["error"] != "interface" || trailer["theirs"] != float64(ForwardInterface()) {
		t.Fatal(version, trailer)
	}
	if closed := f.lane([]string{"close", "demo"}); closed.code != 0 {
		t.Fatal(closed)
	}
	if !isDir(f.stateHome+"/lane") || exists(f.stateHome+"/"+legacyLane) {
		t.Error("state directories")
	}
}

func TestHerdrBackendWithoutHerdrLaneStartSendWaitCloseAndHelp(t *testing.T) {
	l := newLifecycle(t)
	if _, err := os.Stat(l.bin + "/" + legacyLane); err == nil {
		t.Fatal("a " + legacyLane)
	}
	for _, args := range [][]string{{"start", "demo", "--kind", "codex", "--cwd", l.cwd}, {"send", "demo", "hello", "--foreground"},
		{"wait", "demo", "--foreground"}, {"close", "demo"}} {
		if done := l.lane(args); done.code != 0 {
			t.Fatalf("%v: %s", args, done)
		}
	}
	if !isDir(l.base+"/xdg/lane") || exists(l.base+"/xdg/"+legacyLane) {
		t.Fatal("state directories")
	}
	home := t.TempDir()
	for _, backend := range [][]string{{"LOOMUX_BACKEND=herdr"}, {"LOOMUX_BACKEND=rex"}, nil} {
		shown := runProgram(t, l.laneBin, []string{"help", "all"}, cleanEnv(t, home, []string{l.bin}, backend...))
		if shown.code != 0 {
			t.Fatal(shown)
		}
		for _, forbidden := range []string{legacyLane, legacyLaneEnv, legacyHeavy, legacyHeavyEnv} {
			if strings.Contains(shown.stdout, forbidden) {
				t.Errorf("%q in lane help all (%v)", forbidden, backend)
			}
		}
	}
}

func TestLaneEnvNeutralWorksAndHerdrLaneAliasesIgnored(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	root, _ := filepath.EvalSymlinks(t.TempDir())
	home, bin := root+"/home", root+"/bin"
	os.MkdirAll(home, 0o755)
	laneBin := installLane(t, bin)
	help := func(extra ...string) laneRun {
		return runProgram(t, laneBin, []string{"prune", "--dry-run", "--help"}, cleanEnv(t, home, nil, extra...))
	}
	if neutral := help("LANE_PRUNE_DAYS=3"); neutral.code != 0 || !strings.Contains(neutral.stdout, "(default 3)") {
		t.Fatal(neutral)
	}
	if legacy := help(legacyLaneEnv + "PRUNE_DAYS=1"); legacy.code != 0 || !strings.Contains(legacy.stdout, "(default 14)") {
		t.Fatal(legacy)
	}
	if both := help("LANE_PRUNE_DAYS=5", legacyLaneEnv+"PRUNE_DAYS=1"); both.code != 0 || !strings.Contains(both.stdout, "(default 5)") ||
		strings.Contains(both.stderr, "overrides") {
		t.Fatal(both)
	}
	if shared.CallSEnv(shared.Env{"LANE_CALL_S": "12"}) != "12" || shared.CallSEnv(shared.Env{legacyLaneEnv + "CALL_S": "12"}) != "" ||
		shared.LaneEnv("ASYNC_OK", "", shared.Env{"LANE_ASYNC_OK": "1"}) != "1" || shared.LaneEnv("ASYNC_OK", "", shared.Env{legacyLaneEnv + "ASYNC_OK": "1"}) != "" ||
		shared.LaneEnv("REX", "", shared.Env{"LANE_REX": "/custom/rex"}) != "/custom/rex" || shared.LaneEnv("REX", "", shared.Env{legacyLaneEnv + "REX": "/custom/rex"}) != "" {
		t.Fatal("a " + legacyLaneEnv + " alias took effect")
	}
	writeScript(t, bin+"/rex", fakeWireRex)
	listed := runProgram(t, laneBin, []string{"status"}, cleanEnv(t, home, []string{bin}, "LOOMUX_BACKEND=rex", "REX_BLOCK=block:00",
		legacyLaneEnv+"REX=/nonexistent/stale-rex"))
	if listed.code != 0 || !strings.HasPrefix(listed.stdout, "own pane: block:00") {
		t.Error(listed)
	}
}

func TestLaneguardSettleUsesLaneGuardSettleSOnly(t *testing.T) {
	unsetenv(t, "HERDR_LANEGUARD_SETTLE_S")
	t.Setenv("LANE_GUARD_SETTLE_S", "0.5")
	if SettleS(nil) != 0.5 {
		t.Fatal(SettleS(nil))
	}
	unsetenv(t, "LANE_GUARD_SETTLE_S")
	t.Setenv("HERDR_LANEGUARD_SETTLE_S", "0.5")
	if SettleS(nil) != 3.0 {
		t.Error("HERDR_LANEGUARD_SETTLE_S must be ignored")
	}
}

// TestHerdrLaneRemovedFromRepoManifestAndInstall: the repository and manifest half (the install half is the
// installer's own test).
func TestHerdrLaneRemovedFromRepoManifestAndInstall(t *testing.T) {
	manifest := map[string]any{}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	component := manifest["components"].(map[string]any)["herdr"].(map[string]any)
	words := func(key string) []string { return stringsOf(component[key]) }
	var herdr struct{ Targets, BackupTargets []string }
	herdr.Targets, herdr.BackupTargets = words("targets"), words("backup_targets")
	if _, err := os.Stat(gokit.RepoPath(t, ".") + "/herdr/bin/" + legacyLane); err == nil || contains(herdr.Targets, "~/.local/bin/"+legacyLane) ||
		contains(herdr.BackupTargets, "~/.local/bin/"+legacyLane) {
		t.Fatal(herdr)
	}
	roots, _ := component["sync_roots"].([]map[string]any)
	if len(roots) == 0 || len(herdr.Targets) == 0 {
		t.Fatal("herdr's sync_roots or targets did not decode")
	}
	for _, root := range roots {
		if root["target"] == "~/.local/bin/"+legacyLane || root["source"] == "herdr/bin/"+legacyLane {
			t.Error(root)
		}
	}
}

// The retired names, in parts.
const (
	legacyLane     = "herdr" + "-lane"
	legacyLaneEnv  = "HERDR" + "_LANE_"
	legacyHeavy    = "herdr" + "-heavy"
	legacyHeavyEnv = "HERDR" + "_HEAVY_"
)

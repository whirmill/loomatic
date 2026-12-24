package lane

// tools/mux/tests/lane/test_lane_rex_runner.py: the Rex lane runner's lane marker and process group, the neutral
// LANE_* setting names on Rex, and its module constants.

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestTheLaneNameIsTheRunnersMarker(t *testing.T) {
	for _, key := range []string{"LOOMATIC_LANE", "DOTFILES_LANE"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	t.Setenv("LOOMATIC_LANE", "lane-x")
	if why := missingMarker("lane-x"); why != "" {
		t.Errorf("with the marker: %q", why)
	}
	os.Unsetenv("LOOMATIC_LANE")
	for _, environ := range []map[string]string{nil, {"DOTFILES_LANE": "lane-x"}} {
		for key, value := range environ {
			t.Setenv(key, value)
		}
		if why := missingMarker("lane-x"); !strings.Contains(why, "no lane marker") {
			t.Errorf("%v: %q", environ, why)
		}
	}
}

// Python's test_an_eperm_with_the_group_already_set_is_success tests own_group's EPERM branch; the Go runner has no
// own_group (ForkExec sets the group in the child, before exec: no parent setpgid to race), so the race test below is
// the whole of it.
func TestTheParentAndChildSetpgidRaceNeverFailsAStart(t *testing.T) {
	osTest(t, "it starts a real child process")
	command := exec.Command(os.Args[0])
	command.Env = gokit.With(os.Environ(), groupRaceEnv+"=300")
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no controlling terminal: never the user's
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	var counts map[string][]int
	if json.Unmarshal(out, &counts) != nil || len(counts["fixed"]) != 2 || counts["fixed"][0] != 300 ||
		counts["fixed"][1] != 0 {
		t.Errorf("%s", out)
	}
}

// rexProbe is the Rex backend's settings in env (the names under test unset first).
func rexProbe(t *testing.T, env map[string]string) map[string]any {
	t.Helper()
	for _, key := range []string{"LANE_CALL_S", "LOOMUX_CALL_S", "LANE_REX_PASTE_SETTLE_S", "LANE_REX_QUIET_READY_S",
		"LANE_REX_SUBMIT_S", "LANE_REX", "LANE_REX_RUNNER", "LOOMUX_SERVICE_REX", gokitConstants} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	for key, value := range env {
		t.Setenv(key, value)
	}
	loadBackendConfig()
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	rex, _ := RexBin()
	return map[string]any{"REX_PASTE_SETTLE_S": PasteSettleS, "REX_QUIET_READY_S": QuietReadyS,
		"REX_SUBMIT_S": SubmitS, "REX": rex, "REX_RUNNER": runnerArgv()[0], "CALL_S": CallS}
}

func TestBackendRexReadsTheNeutralNameFirst(t *testing.T) {
	osTest(t, "it writes executable files for RexBin's check of a real file mode (no child process runs)")
	neutral := t.TempDir() + "/neutral"
	writeScript(t, neutral, "#!/bin/sh\n")
	writeScript(t, t.TempDir()+"/service-rex", "")
	if got := rexProbe(t, map[string]string{"LANE_REX": neutral})["REX"]; got != neutral {
		t.Errorf("LANE_REX: %v", got)
	}
	service := t.TempDir() + "/service-rex"
	writeScript(t, service, "#!/bin/sh\n")
	if got := rexProbe(t, map[string]string{"LOOMUX_SERVICE_REX": service})["REX"]; got != service {
		t.Errorf("LOOMUX_SERVICE_REX: %v", got)
	}
}

func TestBackendRexTuningIsModuleConstantsOnlyTheTestSeamChanges(t *testing.T) {
	defaults := rexProbe(t, nil)
	runner := t.TempDir() + "/runner.py"
	for suffix, constant := range map[string]string{"REX_PASTE_SETTLE_S": "PASTE_SETTLE_S",
		"REX_QUIET_READY_S": "QUIET_READY_S", "REX_SUBMIT_S": "SUBMIT_S", "REX_RUNNER": "RUNNER"} {
		var value any = 7.0
		text := "7.0"
		if suffix == "REX_RUNNER" {
			value, text = runner, runner
		}
		if defaults[suffix] == value {
			t.Fatalf("%s: the default is the probe value", suffix)
		}
		if got := rexProbe(t, map[string]string{"LANE_" + suffix: text})[suffix]; got != defaults[suffix] {
			t.Errorf("LANE_%s changed it: %v", suffix, got)
		}
		seam := seamOf(t, map[string]any{"mux_lane.backend_rex." + constant: value})
		if got := rexProbe(t, seam)[suffix]; got != value {
			t.Errorf("the seam of %s: %v", constant, got)
		}
	}
}

func TestTheCallBoundReachesLaneUnderEachName(t *testing.T) {
	osTest(t, "its process fixture (newRexFixture) starts after its in-process probes")
	for _, name := range []string{"LANE_CALL_S", "LOOMUX_CALL_S"} {
		if got := rexProbe(t, map[string]string{name: "3"})["CALL_S"]; got != 3.0 {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := rexProbe(t, map[string]string{"LANE_CALL_S": "1", "LOOMUX_CALL_S": "2"})["CALL_S"]; got != 1.0 {
		t.Errorf("both: %v", got)
	}
	f := newRexFixture(t)
	slow := f.tmp + "/slow-bin"
	os.MkdirAll(slow, 0o755)
	writeScript(t, slow+"/rex", "#!/bin/sh\nexec sleep 30\n")
	delete(f.constants, "mux_lane.api.HEAVY_BIN")
	for _, env := range [][]string{{"LANE_CALL_S=0.5"}, {"LOOMUX_CALL_S=0.5"}, {"LANE_CALL_S=0.5", "LOOMUX_CALL_S=60"}} {
		began := time.Now()
		done := f.lane([]string{"status"}, append(env, "LANE_REX="+slow+"/rex", "LOOMUX_BACKEND=rex")...)
		own := strings.SplitN(done.stdout, "\n", 2)[0]
		if done.code != 0 || !strings.HasPrefix(own, "own pane: unknown (") || !strings.Contains(own, "rex_unresponsive") ||
			time.Since(began) > 15*time.Second {
			t.Errorf("%v: %s after %v", env, done, time.Since(began))
		}
	}
}

// windowCall is the rex call that opened lane name's window.
func (f *rexFixture) windowCall(name string) []string {
	for _, call := range f.calls() {
		if (prefixed(call, "new") || prefixed(call, "window")) && contains(call, name) {
			return call
		}
	}
	f.t.Fatalf("no window for %s: %v", name, f.calls())
	return nil
}

func TestTheRunnerGetsTheTestKitsConstantsForItsStartWait(t *testing.T) {
	f := newRexFixture(t)
	f.constants["mux_rex.lane_runner.START_READY_S"] = 40
	f.start("lane-s40", "claude", "idle", "LANE_START_READY_S=40")
	window := f.windowCall("lane-s40")
	var passed []string
	marked := false
	for _, word := range window {
		if strings.Contains(word, "START_READY_S=") {
			t.Errorf("passed on: %s", word)
		}
		if value, ok := strings.CutPrefix(word, gokitConstants+"="); ok {
			passed = append(passed, value)
		}
		marked = marked || strings.HasPrefix(word, "LOOMATIC_TEST_HOME=")
	}
	var seam map[string]any
	if len(passed) != 1 || json.Unmarshal([]byte(passed[0]), &seam) != nil ||
		seam["mux_rex.lane_runner.START_READY_S"] != 40.0 || !marked {
		t.Errorf("window %v", window)
	}
}

func TestTheRunnerGetsNoSeamUnlessBothItsVariablesAreSet(t *testing.T) {
	f := newRexFixture(t)
	for number, dropped := range [][]string{{gokitConstants, "LOOMATIC_TEST_HOME"}, {"LOOMATIC_TEST_HOME"},
		{gokitConstants}} {
		name := "lane-noseam" + string(rune('0'+number))
		var environ []string
		for _, entry := range f.env("FAKE_AGENT_MODE=idle", "LANE_HEAVY_LANE_BUDGET=8") {
			key, _, _ := strings.Cut(entry, "=")
			if !contains(dropped, key) {
				environ = append(environ, entry)
			}
		}
		if done := runProgram(t, f.laneBin, []string{"start", name, "--kind", "claude", "--cwd", f.cwd}, environ); done.code != 0 {
			t.Fatalf("%v: %s%s", dropped, done, f.startEvidence(name))
		}
		for _, word := range f.windowCall(name) {
			if strings.HasPrefix(word, gokitConstants+"=") || strings.HasPrefix(word, "LOOMATIC_TEST_HOME=") {
				t.Errorf("%v: %s", dropped, word)
			}
		}
	}
}

// The harness starts with SIGTTOU at its default, as lane_runner.py resets it in the child: the runner ignores it
// only for its own tcsetpgrp, and an ignored signal would survive the exec (review B of PR #323).
func TestTheHarnessDoesNotInheritAnIgnoredSIGTTOU(t *testing.T) {
	osTest(t, "it starts a real child process")
	perl, err := exec.LookPath("perl")
	if err != nil {
		t.Skip("no perl to read the harness's SIGTTOU disposition")
	}
	command := exec.Command(os.Args[0])
	command.Env = gokit.With(os.Environ(), ttouRunEnv+"="+perl)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no controlling terminal: never the user's
	out, err := command.Output()
	if err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Fatalf("the harness's exit %q (3: it inherited SIGTTOU ignored): %v", out, err)
	}
}

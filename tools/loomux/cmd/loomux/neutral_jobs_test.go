package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/job"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// test_service_machine_env_list_and_start_neutral_only
func TestServiceMachineEnvListAndStartNeutralOnly(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "rex", "rex-service")
	installFake(t, n.bin, "herdr", "herdr-service")
	n.write(n.state("loomux-service/rex/web.json"), obj{"cwd": n.work, "command": []any{"sleep", "9"}, "ready": nil,
		"timeout_s": 60, "respawn": nil, "session_id": "s:1", "window_id": "w:1", "block_id": "b:1", "token": "tok-r",
		"started_at": now(), "run_started_at": now(), "health": "up"})
	web := herdrRecord(n, []any{"sleep", "9"}, false)
	web["respawn"], web["token"] = nil, "tok-h"
	n.write(n.state("herdr-service/web.json"), web)
	base := []string{"FAKE_HERDR_STATE=" + herdrState(n, obj{})}
	start := []string{"start", "api", "--cwd", n.work, "--", "sleep", "9"}
	api := n.state("herdr-service/api.json")
	machineOf := func() any {
		var record map[string]any
		data, _ := os.ReadFile(api)
		json.Unmarshal(data, &record)
		return record["machine"]
	}
	code, out, stderr, _ := n.run("herdr-service", start, append(base, "LOOMUX_SERVICE_MACHINE=box2")...)
	if code != 0 || !strings.Contains(out, "--machine box2") || machineOf() != "box2" {
		t.Fatalf("neutral start: %d %q %q %v", code, out, stderr, machineOf())
	}
	t.Cleanup(func() { n.run("herdr-service", []string{"stop", "api"}, base...) })
	herdrState(n, obj{})
	os.Remove(api)
	code, out, stderr, _ = n.run("herdr-service", start, append(base, "HERDR_SERVICE_MACHINE=box2")...)
	if code != 0 || strings.Contains(out, "--machine") || machineOf() != nil {
		t.Fatalf("legacy start: %d %q %q %v", code, out, stderr, machineOf())
	}
	os.Remove(api)
	herdrState(n, svcWeb())
	for _, c := range append([]struct {
		label, tool string
		extra       []string
	}{{"loomux-service(rex)", "loomux-service", []string{"LOOMUX_BACKEND=rex"}}}, herdrTools...) {
		env := append(append([]string{}, base...), c.extra...)
		if code, out, stderr, _ := n.run(c.tool, []string{"list"}, append(env, "LOOMUX_SERVICE_MACHINE=box2")...); code != 0 ||
			!strings.Contains(out, "--machine box2") {
			t.Fatalf("%s neutral list: %d %q %q", c.label, code, out, stderr)
		}
		if code, out, stderr, _ := n.run(c.tool, []string{"list"}, append(env, "HERDR_SERVICE_MACHINE=box2")...); code != 0 ||
			strings.Contains(out, "--machine") {
			t.Fatalf("%s legacy list: %d %q %q", c.label, code, out, stderr)
		}
	}
}

// test_service_machine_ssh_forwarding_neutral_only
func TestServiceMachineSSHForwardingNeutralOnly(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "herdr", "herdr-service")
	os.WriteFile(filepath.Join(n.bin, "ssh"), []byte("#!/bin/sh\nfor last; do :; done\nprintf '%s\\n' \"$last\"\n"), 0o755)
	base := []string{"FAKE_HERDR_STATE=" + herdrState(n, obj{})}
	for _, c := range herdrTools {
		code, out, stderr, _ := n.run(c.tool, []string{"list", "--machine", "box2"}, append(base, c.extra...)...)
		if code != 0 || !strings.Contains(out, " MUX_SERVICE_MACHINE=box2") || strings.Contains(out, "HERDR_SERVICE_MACHINE") {
			t.Fatalf("%s: %d %q %q", c.label, code, out, stderr)
		}
	}
}

// typedRun is the line the last `pane run` typed, split as the shell would (shlex).
func typedRun(t *testing.T, log string) []string {
	t.Helper()
	data, _ := os.ReadFile(log)
	var typed string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call []string
		if json.Unmarshal([]byte(line), &call) == nil && prefix(call, "pane", "run") && len(call) > 3 {
			typed = call[3]
		}
	}
	if typed == "" {
		t.Fatalf("no pane run call: %s", data)
	}
	words, err := shared.Split(typed, false)
	if err != nil {
		t.Fatal(err)
	}
	return words
}

var jobTools = []struct {
	label, tool string
	extra       []string
}{{"loomux-job(herdr)", "loomux-job", []string{"LOOMUX_BACKEND=herdr"}}, {"herdr-job(direct)", "herdr-job", nil}}

// test_job_knobs_run_prune_and_core_neutral_only
func TestJobKnobsRunPruneAndCoreNeutralOnly(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "herdr", "herdr-job")
	installFake(t, n.bin, "rex", "rex-service")
	log := filepath.Join(n.root, "herdr.log")
	base := []string{"HERDR_PANE_ID=w1:p0", "FAKE_HERDR_LOG=" + log}
	jobs := n.state("loomux-job/herdr")
	for _, c := range jobTools {
		env := append(append([]string{}, base...), c.extra...)
		os.WriteFile(log, nil, 0o644)
		if code, _, stderr, _ := n.run(c.tool, []string{"run", "neutral-k", "--cwd", n.work, "--", "true"},
			append(env, "LOOMUX_JOB_POLL_S=0.25", "LOOMUX_JOB_STOP_S=2")...); code != 0 {
			t.Fatalf("%s neutral run: %q", c.label, stderr)
		}
		if words := typedRun(t, log); !slices.Contains(words, "LOOMUX_JOB_POLL_S=0.25") ||
			!slices.Contains(words, "LOOMUX_JOB_STOP_S=2") {
			t.Fatalf("%s: knobs missing from the runner: %v", c.label, words)
		}
		os.WriteFile(log, nil, 0o644)
		if code, _, stderr, _ := n.run(c.tool, []string{"run", "legacy-k", "--cwd", n.work, "--", "true"},
			append(env, "HERDR_JOB_POLL_S=0.25", "HERDR_JOB_STOP_S=2")...); code != 0 {
			t.Fatalf("%s legacy run: %q", c.label, stderr)
		}
		for _, word := range typedRun(t, log) {
			if strings.HasPrefix(word, "LOOMUX_JOB_POLL_S=") || strings.HasPrefix(word, "LOOMUX_JOB_STOP_S=") ||
				strings.HasPrefix(word, "HERDR_JOB_") {
				t.Fatalf("%s: HERDR_JOB_* leaked into the runner: %s", c.label, word)
			}
		}
		matches, _ := filepath.Glob(filepath.Join(jobs, "*.json"))
		for _, path := range matches {
			os.Remove(path)
		}
	}
	for _, c := range append([]struct {
		label, tool string
		extra       []string
	}{{"loomux-job(rex)", "loomux-job", []string{"LOOMUX_BACKEND=rex"}}}, jobTools...) {
		dir := jobs
		if c.label == "loomux-job(rex)" {
			dir = n.state("loomux-job/rex")
		}
		recent := filepath.Join(dir, "recent.json")
		n.write(recent, obj{"name": "recent", "token": "t", "state": "done", "ended_at": now() - 7200, "summary": "true"})
		env := append(append([]string{}, base...), c.extra...)
		if code, out, stderr, _ := n.run(c.tool, []string{"prune", "--dry-run"}, append(env, "LOOMUX_JOB_PRUNE_DONE_H=1")...); code != 0 ||
			!strings.Contains(out, "recent:") || !strings.Contains(out, "(expired)") {
			t.Fatalf("%s neutral prune: %d %q %q", c.label, code, out, stderr)
		}
		if code, out, stderr, _ := n.run(c.tool, []string{"prune", "--dry-run"}, append(env, "HERDR_JOB_PRUNE_DONE_H=1")...); code != 0 ||
			strings.Contains(out, "recent:") {
			t.Fatalf("%s legacy prune: %d %q %q", c.label, code, out, stderr)
		}
		os.Remove(recent)
	}
	for _, c := range jobTools {
		env := append(append([]string{}, base...), c.extra...)
		stale := filepath.Join(jobs, "stale.json")
		os.Remove(filepath.Join(jobs, ".pruned"))
		n.write(stale, obj{"name": "stale", "token": "t", "state": "failed", "ended_at": now() - 9*86400, "summary": "false"})
		n.run(c.tool, []string{"clean", "nope"}, append(env, "LOOMUX_JOB_AUTO_PRUNE=0")...)
		if _, err := os.Stat(stale); err != nil {
			t.Fatalf("%s: LOOMUX_JOB_AUTO_PRUNE=0 did not suppress the auto-prune", c.label)
		}
		os.Remove(filepath.Join(jobs, ".pruned"))
		n.run(c.tool, []string{"clean", "nope"}, append(env, "HERDR_JOB_AUTO_PRUNE=0")...)
		if _, err := os.Stat(stale); err == nil {
			t.Fatalf("%s: HERDR_JOB_AUTO_PRUNE=0 alone suppressed the auto-prune", c.label)
		}
	}
	// The Python's job_core().knob probe (one Go core serves both backends).
	knobs := func() string {
		var values []string
		for _, name := range []string{"POLL_S", "STOP_S", "LOG_MAX_BYTES", "CLOSE_DELAY_S", "PRUNE_DONE_H"} {
			value, err := job.Knob(name)
			if err != nil {
				t.Fatal(err)
			}
			values = append(values, fmt.Sprint(value))
		}
		return strings.Join(values, " ")
	}
	names := []string{"POLL_S", "STOP_S", "LOG_MAX_BYTES", "CLOSE_DELAY_S", "PRUNE_DONE_H"}
	values := []string{"0.25", "3", "8192", "0.1", "2"}
	for index, name := range names {
		t.Setenv("LOOMUX_JOB_"+name, values[index])
	}
	if got := knobs(); got != "0.25 3 8192 0.1 2" {
		t.Fatalf("neutral job knobs %s", got)
	}
	for index, name := range names {
		t.Setenv("LOOMUX_JOB_"+name, "")
		t.Setenv("HERDR_JOB_"+name, values[index])
	}
	if got := knobs(); got != "1 10 6.7108864e+07 0.5 24" {
		t.Fatalf("HERDR_JOB_* affected the job knobs: %s", got)
	}
}

// test_job_herdr_cli_env_neutral_only
func TestJobHerdrCLIEnvNeutralOnly(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "herdr", "herdr-job")
	custom := installFake(t, filepath.Join(n.root, "alt"), "custom-herdr", "herdr-job")
	marker := filepath.Join(n.root, "used.log")
	base := []string{"HERDR_PANE_ID=w1:p0", "FAKE_HERDR_MARKER=" + marker}
	used := func() string {
		data, _ := os.ReadFile(marker)
		lines := strings.Fields(string(data))
		slices.Sort(lines)
		return strings.Join(slices.Compact(lines), ",")
	}
	clear := func() {
		matches, _ := filepath.Glob(n.state("loomux-job/herdr/*.json"))
		for _, path := range matches {
			os.Remove(path)
		}
		os.WriteFile(marker, nil, 0o644)
	}
	for _, c := range jobTools {
		env := append(append([]string{}, base...), c.extra...)
		clear()
		if code, _, stderr, _ := n.run(c.tool, []string{"run", "cli-n", "--cwd", n.work, "--", "true"},
			append(env, "LOOMUX_JOB_HERDR="+custom)...); code != 0 || used() != "custom-herdr" {
			t.Fatalf("%s: LOOMUX_JOB_HERDR not used: %q %s", c.label, stderr, used())
		}
		clear()
		if code, _, stderr, _ := n.run(c.tool, []string{"run", "cli-l", "--cwd", n.work, "--", "true"},
			append(env, "HERDR_JOB_HERDR=/nonexistent/stale-herdr")...); code != 0 || used() != "herdr" {
			t.Fatalf("%s: HERDR_JOB_HERDR changed the lookup: %q %s", c.label, stderr, used())
		}
		clear()
		// No herdr on PATH: HERDR_JOB_HERDR alone supplies none.
		code, _, stderr, _ := n.run(c.tool, []string{"run", "cli-m", "--cwd", n.work, "--", "true"},
			append(env, "HERDR_JOB_HERDR="+custom, "PATH="+gokit.SystemPath())...)
		if code == 0 || !strings.Contains(stderr, "herdr not found") {
			t.Fatalf("%s: HERDR_JOB_HERDR alone supplied the CLI: %d %q", c.label, code, stderr)
		}
	}
	if cli := shared.Seams["loomux-job"]["herdr"].CLIEnv; !slices.Equal(cli, []string{"LOOMUX_JOB_HERDR"}) {
		t.Fatalf("loomux-job's Herdr CLI variables %v", cli)
	}
}

// test_call_timeout_helpers_and_help_neutral_only (its `lane help all` half is the lane engine's)
func TestCallTimeoutHelpersNeutralOnly(t *testing.T) {
	if !slices.Equal(shared.CallSNames, []string{"LANE_CALL_S", "LOOMUX_CALL_S"}) {
		t.Fatalf("CallSNames %v", shared.CallSNames)
	}
	for _, c := range []struct {
		env  shared.Env
		want string
	}{
		{shared.Env{"LANE_CALL_S": "2", "LOOMUX_CALL_S": "4", "HERDR_CALL_S": "8"}, "2"},
		{shared.Env{"LOOMUX_CALL_S": "4", "HERDR_CALL_S": "8"}, "4"},
		{shared.Env{"HERDR_CALL_S": "4"}, ""}, // ignored: Python's None
	} {
		if got := shared.CallSEnv(c.env); got != c.want {
			t.Fatalf("%v: %q", c.env, got)
		}
	}
}

// test_launcher_passes_env_unchanged_without_mapping_or_override_notes: the launcher hands herdr-service and
// herdr-job (env-dumping fakes on PATH) the environment unchanged, no HERDR_* synthesized, no "overrides" note. The
// Python's third check (mapping helpers gone from mux_dispatch.core) has no Go form: the Go dispatcher never had them.
func TestLauncherPassesEnvUnchangedWithoutMappingOrOverrideNotes(t *testing.T) {
	n := newNeutral(t)
	for _, tool := range []string{"herdr-service", "herdr-job"} {
		installFake(t, n.bin, tool, "env-dump")
	}
	installFake(t, n.bin, "rex", "rex-env-dump")
	// The launchers alone (no herdr-* entries beside them): the fakes on PATH are what they run.
	launchers := filepath.Join(n.root, "launchers")
	os.MkdirAll(launchers, 0o755)
	self, _ := os.Executable()
	for _, name := range []string{"loomux-service", "loomux-job"} {
		os.Symlink(self, filepath.Join(launchers, name))
	}
	received := func(launcher string, vars []string) (string, map[string]string) {
		t.Helper()
		command := exec.Command(filepath.Join(launchers, launcher), "status")
		command.Env = n.env(vars...)
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil || stderr.String() != "" {
			t.Fatalf("%s: %v %q", launcher, err, stderr.String())
		}
		lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
		got := map[string]string{}
		for _, line := range lines[1:] {
			if key, value, ok := strings.Cut(strings.TrimPrefix(line, "env="), "="); ok {
				got[key] = value
			}
		}
		return lines[0], got
	}
	neutralVars := []string{"LOOMUX_BACKEND=herdr", "LOOMUX_SERVICE_STOP_S=3", "LOOMUX_SERVICE_MACHINE=box2", "LOOMUX_JOB_STOP_S=2",
		"LOOMUX_JOB_POLL_S=0.5", "LOOMUX_CALL_S=4"}
	for launcher, tool := range map[string]string{"loomux-service": "herdr-service", "loomux-job": "herdr-job"} {
		first, got := received(launcher, neutralVars)
		if first != "tool="+tool {
			t.Fatalf("%s ran %q", launcher, first)
		}
		for _, entry := range neutralVars {
			key, value, _ := strings.Cut(entry, "=")
			if got[key] != value {
				t.Fatalf("%s: %s not passed unchanged: %v", launcher, key, got)
			}
		}
		for _, forbidden := range []string{"HERDR_SERVICE_STOP_S", "HERDR_SERVICE_MACHINE", "HERDR_JOB_STOP_S",
			"HERDR_JOB_POLL_S", "HERDR_CALL_S"} {
			if _, ok := got[forbidden]; ok {
				t.Fatalf("%s: the launcher synthesized %s", launcher, forbidden)
			}
		}
	}
	conflicting := []string{"LOOMUX_BACKEND=herdr", "LOOMUX_SERVICE_STOP_S=3", "HERDR_SERVICE_STOP_S=7", "LOOMUX_JOB_STOP_S=3",
		"HERDR_JOB_STOP_S=2", "LOOMUX_CALL_S=5", "HERDR_CALL_S=9"}
	for _, launcher := range []string{"loomux-service", "loomux-job"} {
		_, got := received(launcher, conflicting)
		for _, entry := range conflicting {
			key, value, _ := strings.Cut(entry, "=")
			if got[key] != value {
				t.Fatalf("%s: %s was modified: %v", launcher, key, got)
			}
		}
	}
}

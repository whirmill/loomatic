package main

// test_mux_neutral_env.py (#74 PR 4): neutral service, job and call settings only, no launcher env mapping. The
// tools run as this binary under their names (loomux-service, loomux-job) or as the Herdr entries (`--as=herdr-service`,
// `--as=herdr-job`, as a runner reaches them: no longer command names since #334), the fakes as child
// modes (neutral_fakes_test.go); the Python's in-process knob probes are the Go packages' Knob functions. Its two
// `lane` cases (lane status's own pane, lane's pass-through) are the lane engine's.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/service"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const fakePS = `#!/bin/sh
[ "$1" = -p ] && [ "$3" = -o ] && [ "$4" = lstart= ] && { printf '%s\n' "Sun Jan 1 00:00:00 2023"; exit 0; }
[ "$1" = -o ] && [ "$2" = stat=,lstart= ] && { printf '%s\n' "S Sun Jan 1 00:00:00 2023"; exit 0; }
exit 2
`

type neutral struct {
	t                          *testing.T
	root, home, bin, work, own string
}

func newNeutral(t *testing.T) *neutral {
	root := gokit.Home(t)
	n := &neutral{t: t, root: root, home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"),
		work: filepath.Join(root, "work"), own: filepath.Join(root, "tools")}
	for _, dir := range []string{n.home, n.bin, n.work, n.own} {
		os.MkdirAll(dir, 0o755)
	}
	self, _ := os.Executable()
	for _, name := range []string{"loomux-service", "loomux-job"} {
		os.Symlink(self, filepath.Join(n.own, name))
	}
	for _, entry := range []string{"herdr-service", "herdr-job"} {
		os.WriteFile(filepath.Join(n.own, entry), []byte("#!/bin/sh\nexec "+shared.Quote(self)+" --as="+entry+" \"$@\"\n"),
			0o755)
	}
	os.WriteFile(filepath.Join(n.bin, "ps"), []byte(fakePS), 0o755)
	return n
}

func (n *neutral) env(extra ...string) []string {
	return gokit.Env(n.t, append([]string{"HOME=" + n.home, "XDG_CONFIG_HOME=" + filepath.Join(n.home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(n.home, ".local/state"), "PATH=" + gokit.SystemPath(n.bin),
		"LANG=C.UTF-8", "LC_ALL=C.UTF-8", "LOOMUX_NOTICE_TTY=none",
		"HERDR_SOCKET_PATH=" + filepath.Join(n.home, "no-herdr.sock"), childMarker + "=1"}, extra...)...)
}

func (n *neutral) run(tool string, args []string, extra ...string) (int, string, string, time.Duration) {
	n.t.Helper()
	command := exec.Command(filepath.Join(n.own, tool), args...)
	command.Env = n.env(extra...)
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	started := time.Now()
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		n.t.Fatal(err)
	}
	return code, stdout.String(), stderr.String(), time.Since(started)
}

func (n *neutral) write(path string, value any) {
	os.MkdirAll(filepath.Dir(path), 0o755)
	data, _ := json.Marshal(value)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		n.t.Fatal(err)
	}
}

func (n *neutral) state(parts ...string) string {
	return filepath.Join(append([]string{n.home, ".local/state"}, parts...)...)
}

func listState(t *testing.T, stdout, name string) string {
	t.Helper()
	for _, line := range strings.Split(stdout, "\n") {
		if cols := strings.Split(line, "\t"); len(cols) >= 2 && cols[0] == name {
			return cols[1]
		}
	}
	t.Fatalf("service %q missing from list output: %q", name, stdout)
	return ""
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// test_service_knobs_stop_s_neutral_only_on_rex
func TestServiceKnobsStopSNeutralOnlyOnRex(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "rex", "rex-service")
	record := obj{"cwd": n.work, "command": []any{"sleep", "9"}, "ready": nil, "timeout_s": 60, "respawn": 5.0,
		"session_id": "s:1", "window_id": "w:1", "block_id": "b:1", "token": "tok-rex", "started_at": now() - 40,
		"run_started_at": now() - 40, "health": "up", "stopping_at": now() - 35}
	path := n.state("loomux-service/rex/web.json")
	n.write(path, record)
	rex := "LOOMUX_BACKEND=rex"
	if _, out, _, _ := n.run("loomux-service", []string{"list"}, rex, "LOOMUX_SERVICE_STOP_S=1"); !strings.HasPrefix(
		listState(t, out, "web"), "running") {
		t.Fatalf("neutral STOP_S=1: %q", out)
	}
	code, out, _, took := n.run("loomux-service", []string{"stop", "web"}, rex, "LOOMUX_SERVICE_STOP_S=0.1")
	if code != 1 || !strings.Contains(out, "still running") || took > 3*time.Second {
		t.Fatalf("stop with STOP_S=0.1: %d %q in %v", code, out, took)
	}
	n.write(path, record)
	if code, out, stderr, _ := n.run("loomux-service", []string{"list"}, rex, "LOOMUX_SERVICE_STOP_S=bogus"); !strings.Contains(
		out, "not a number") {
		t.Fatalf("neutral bogus: %d %q %q", code, out, stderr)
	}
	if code, out, _, _ := n.run("loomux-service", []string{"list"}, rex, "HERDR_SERVICE_STOP_S=1"); code != 0 ||
		listState(t, out, "web") != "stopping" {
		t.Fatalf("HERDR_SERVICE_STOP_S alone took effect: %q", out)
	}
	if code, out, _, _ := n.run("loomux-service", []string{"list"}, rex, "HERDR_SERVICE_STOP_S=bogus"); code != 0 ||
		strings.Contains(out, "not a number") {
		t.Fatalf("HERDR_SERVICE_STOP_S=bogus parsed: %q", out)
	}
}

func windowNew(t *testing.T, log string) []string {
	t.Helper()
	data, _ := os.ReadFile(log)
	var last []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call []string
		if json.Unmarshal([]byte(line), &call) == nil && prefix(call, "window", "new") {
			last = call
		}
	}
	if last == nil {
		t.Fatalf("no window new call: %s", data)
	}
	return last
}

// test_service_knobs_start_run_and_core_neutral_only_on_rex
func TestServiceKnobsStartRunAndCoreNeutralOnlyOnRex(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "rex", "rex-service")
	log := filepath.Join(n.root, "rex.log")
	rex := []string{"LOOMUX_BACKEND=rex", "FAKE_REX_LOG=" + log}
	start := []string{"start", "api", "--cwd", n.work, "--timeout-s", "0.05", "--", "true"}
	n.run("loomux-service", start, append(rex, "LOOMUX_SERVICE_STOP_S=2", "LOOMUX_SERVICE_FAST_S=12",
		"LOOMUX_SERVICE_BACKOFF_MAX_S=45", "LOOMUX_SERVICE_POLL_S=0.2")...)
	call := strings.Join(windowNew(t, log), " ")
	for _, flag := range []string{"LOOMUX_SERVICE_STOP_S=2", "LOOMUX_SERVICE_FAST_S=12", "LOOMUX_SERVICE_BACKOFF_MAX_S=45",
		"LOOMUX_SERVICE_POLL_S=0.2"} {
		if !strings.Contains(call, flag) {
			t.Fatalf("missing %s in window new: %s", flag, call)
		}
	}
	runRecord := obj{"cwd": n.work, "command": []any{"sh", "-c", "exit 130"}, "ready": nil, "timeout_s": 60,
		"respawn": 5.0, "session_id": "s:1", "window_id": "w:1", "block_id": "b:1", "token": "tok-run",
		"started_at": now(), "run_started_at": now(), "health": "up"}
	n.write(n.state("loomux-service/rex/hdr.json"), runRecord)
	runArgs := []string{"run", "hdr", "--token", "tok-run", "--", "sh", "-c", "exit 130"}
	if _, out, _, _ := n.run("loomux-service", runArgs, append(rex, "LOOMUX_SERVICE_FAST_S=12",
		"LOOMUX_SERVICE_BACKOFF_MAX_S=45")...); !strings.Contains(out, "doubling up to 45 s while it exits within 12 s") {
		t.Fatalf("neutral run header: %q", out)
	}
	os.Remove(n.state("loomux-service/rex/api.json"))
	os.WriteFile(log, nil, 0o644)
	n.run("loomux-service", start, append(rex, "HERDR_SERVICE_STOP_S=2", "HERDR_SERVICE_FAST_S=12",
		"HERDR_SERVICE_BACKOFF_MAX_S=45", "HERDR_SERVICE_POLL_S=0.2")...)
	for _, token := range windowNew(t, log) {
		for _, name := range []string{"STOP_S", "FAST_S", "BACKOFF_MAX_S", "POLL_S"} {
			if strings.HasPrefix(token, "LOOMUX_SERVICE_"+name+"=") || strings.HasPrefix(token, "HERDR_SERVICE_"+name+"=") {
				t.Fatalf("HERDR_SERVICE_%s leaked into window new: %s", name, token)
			}
		}
	}
	n.write(n.state("loomux-service/rex/hdr.json"), runRecord)
	if _, out, _, _ := n.run("loomux-service", runArgs, append(rex, "HERDR_SERVICE_FAST_S=12",
		"HERDR_SERVICE_BACKOFF_MAX_S=45")...); !strings.Contains(out, "doubling up to 300 s while it exits within 60 s") {
		t.Fatalf("legacy run header: %q", out)
	}
	serviceKnobs(t)
}

// serviceKnobs is the Python's CORE.knob probe: the knobs read LOOMUX_SERVICE_* only (one Go core serves both backends).
func serviceKnobs(t *testing.T) {
	t.Helper()
	names := []string{"STOP_S", "FAST_S", "BACKOFF_MAX_S", "POLL_S"}
	for index, value := range []string{"3", "11", "40", "0.25"} {
		t.Setenv("LOOMUX_SERVICE_"+names[index], value)
	}
	if got := fmt.Sprint(service.Knob("STOP_S"), service.Knob("FAST_S"), service.Knob("BACKOFF_MAX_S"),
		service.Knob("POLL_S")); got != "3 11 40 0.25" {
		t.Fatalf("neutral knobs %s", got)
	}
	for index, value := range []string{"3", "11", "40", "0.25"} {
		t.Setenv("LOOMUX_SERVICE_"+names[index], "")
		t.Setenv("HERDR_SERVICE_"+names[index], value)
	}
	if got := fmt.Sprint(service.Knob("STOP_S"), service.Knob("FAST_S"), service.Knob("BACKOFF_MAX_S"),
		service.Knob("POLL_S")); got != "15 60 300 1" {
		t.Fatalf("HERDR_SERVICE_* affected the knobs: %s", got)
	}
}

func herdrState(n *neutral, panes obj) string {
	path := filepath.Join(n.root, "herdr-state.json")
	n.write(path, obj{"serial": len(panes), "panes": panes})
	return path
}

func svcWeb() obj { return obj{"w1:p1": obj{"tab_id": "w1:t1", "label": "svc-web", "busy": true}} }

func herdrRecord(n *neutral, command []any, stopping bool) obj {
	record := obj{"cwd": n.work, "command": command, "ready": nil, "timeout_s": 60, "respawn": 5.0,
		"workspace_id": "w1", "machine": nil, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"pane_shell": []any{1001, "Sun Jan 1 00:00:00 2023"}, "token": "tok-herdr", "started_at": now() - 40,
		"run_started_at": now() - 40, "health": "up"}
	if stopping {
		record["stopping_at"] = now() - 35
	}
	return record
}

var herdrTools = []struct {
	label, tool string
	extra       []string
}{{"loomux-service(herdr)", "loomux-service", []string{"LOOMUX_BACKEND=herdr"}}, {"herdr-service(entry)", "herdr-service", nil}}

// test_service_knobs_stop_s_neutral_only_on_herdr_and_direct
func TestServiceKnobsStopSNeutralOnlyOnHerdrAndDirect(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "herdr", "herdr-service")
	base := []string{"FAKE_HERDR_STATE=" + herdrState(n, svcWeb()), "FAKE_HERDR_STUBBORN=1"}
	record := herdrRecord(n, []any{"sleep", "9"}, true)
	path := n.state("herdr-service/web.json")
	n.write(path, record)
	for _, c := range herdrTools {
		env := append(append([]string{}, base...), c.extra...)
		if code, out, stderr, _ := n.run(c.tool, []string{"list"}, append(env, "LOOMUX_SERVICE_STOP_S=1")...); code != 0 ||
			!strings.HasPrefix(listState(t, out, "web"), "running") {
			t.Fatalf("%s neutral: %d %q %q", c.label, code, out, stderr)
		}
		code, out, _, took := n.run(c.tool, []string{"stop", "web"}, append(env, "LOOMUX_SERVICE_STOP_S=0.1")...)
		if code != 1 || !strings.Contains(out, "still running") || took > 3*time.Second {
			t.Fatalf("%s stop: %d %q in %v", c.label, code, out, took)
		}
		n.write(path, record)
		if code, out, stderr, _ := n.run(c.tool, []string{"list"}, append(env, "LOOMUX_SERVICE_STOP_S=bogus")...); !strings.Contains(
			out, "not a number") {
			t.Fatalf("%s neutral bogus: %d %q %q", c.label, code, out, stderr)
		}
		if code, out, _, _ := n.run(c.tool, []string{"list"}, append(env, "HERDR_SERVICE_STOP_S=1")...); code != 0 ||
			listState(t, out, "web") != "stopping" {
			t.Fatalf("%s legacy alone took effect: %q", c.label, out)
		}
		if code, out, _, _ := n.run(c.tool, []string{"list"}, append(env, "HERDR_SERVICE_STOP_S=bogus")...); code != 0 ||
			strings.Contains(out, "not a number") {
			t.Fatalf("%s legacy bogus parsed: %q", c.label, out)
		}
		code, out, stderr, _ := n.run(c.tool, []string{"list"}, append(env, "LOOMUX_SERVICE_STOP_S=1",
			"HERDR_SERVICE_STOP_S=9")...)
		if code != 0 || !strings.HasPrefix(listState(t, out, "web"), "running") || strings.Contains(stderr, "overrides") {
			t.Fatalf("%s both: %d %q %q", c.label, code, out, stderr)
		}
	}
}

// test_service_knobs_run_and_core_neutral_only_on_herdr_and_direct
func TestServiceKnobsRunAndCoreNeutralOnlyOnHerdrAndDirect(t *testing.T) {
	n := newNeutral(t)
	installFake(t, n.bin, "herdr", "herdr-service")
	base := []string{"FAKE_HERDR_STATE=" + herdrState(n, svcWeb())}
	// The runner's own record (no pane_shell: since #334 no hook of an older pane runs), its command interrupted by
	// hand, as on Rex.
	record := herdrRecord(n, []any{"sh", "-c", "exit 130"}, false)
	delete(record, "pane_shell")
	run := []string{"run", "web", "--token", "tok-herdr", "--", "sh", "-c", "exit 130"}
	for _, c := range herdrTools {
		n.write(n.state("herdr-service/web.json"), record)
		env := append(append([]string{}, base...), c.extra...)
		if code, out, stderr, _ := n.run(c.tool, run, append(env, "LOOMUX_SERVICE_FAST_S=12",
			"LOOMUX_SERVICE_BACKOFF_MAX_S=45")...); code != 0 || !strings.Contains(out,
			"doubling up to 45 s while it exits within 12 s") {
			t.Fatalf("%s neutral run: %d %q %q", c.label, code, out, stderr)
		}
		n.write(n.state("herdr-service/web.json"), record)
		if code, out, stderr, _ := n.run(c.tool, run, append(env, "HERDR_SERVICE_FAST_S=12",
			"HERDR_SERVICE_BACKOFF_MAX_S=45")...); code != 0 || !strings.Contains(out,
			"doubling up to 300 s while it exits within 60 s") {
			t.Fatalf("%s legacy run: %d %q %q", c.label, code, out, stderr)
		}
	}
	serviceKnobs(t)
}

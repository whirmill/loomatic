package main

// LegacyServicePaneTests' fixture (test_mux_herdr_provider.py): the Herdr service entry (this binary as
// `--as=herdr-service`, what loomux-service runs in process on Herdr) on the panes an older herdr-service started: their
// record keeps the shell's identity (pane_shell).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	serviceLoginShell = "#!/bin/sh\nprintf 'login shell %s: %s %s\\n' \"$0\" \"${PATH%%:*}\" \"${LOOMATIC_LANE-}\"\n"
	serviceLane       = "#!/bin/sh\necho '{\"pane_id\": \"w1:p0\", \"workspace_id\": \"w1\"}'\n"
	servicePS         = "#!/bin/sh\n[ \"$1\" = -p ] && [ \"$3\" = -o ] && [ \"$4\" = lstart= ] || exit 2\n" +
		"printf '%s\\n' \"${FAKE_SHELL_BIRTH-Sun Jan 1 00:00:00 2023}\"\n"
)

type legacy struct {
	t                                *testing.T
	base, bin, tool, state, log, xdg string
	env                              []string
}

func newLegacy(t *testing.T) *legacy {
	base := gokit.Home(t)
	l := &legacy{t: t, base: base, bin: filepath.Join(base, "bin"), tool: filepath.Join(base, "tools", "herdr-entry"),
		state: filepath.Join(base, "state.json"), log: filepath.Join(base, "calls.log"), xdg: filepath.Join(base, "xdg")}
	installFake(t, l.bin, "herdr", "legacy-herdr")
	for name, body := range map[string]string{"lane": serviceLane, "ps": servicePS, "login-shell": serviceLoginShell} {
		os.WriteFile(filepath.Join(l.bin, name), []byte(body), 0o755)
	}
	os.MkdirAll(filepath.Dir(l.tool), 0o755)
	self, _ := os.Executable()
	os.WriteFile(l.tool, []byte("#!/bin/sh\nexec "+shared.Quote(self)+" --as=herdr-service \"$@\"\n"), 0o755)
	os.WriteFile(l.state, []byte(`{"panes": {}, "created": []}`), 0o644)
	l.env = gokit.Env(t, "PATH="+gokit.SystemPath(l.bin), "FAKE_STATE="+l.state, "FAKE_LOG="+l.log,
		"FAKE_SERVICE_TOOL="+l.tool, "XDG_STATE_HOME="+l.xdg, "LOOMUX_SERVICE_MACHINE=", "SHELL="+filepath.Join(l.bin, "login-shell"),
		"HERDR_SOCKET_PATH="+filepath.Join(base, "no-herdr.sock"), childMarker+"=1")
	return l
}

type ran struct {
	code           int
	stdout, stderr string
}

func (l *legacy) command(argv []string, extra ...string) *exec.Cmd {
	command := exec.Command(argv[0], argv[1:]...)
	command.Env = gokit.With(l.env, extra...)
	return command
}

func finished(t *testing.T, command *exec.Cmd) ran {
	t.Helper()
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = -int(status.Signal())
		}
	} else if err != nil {
		t.Fatal(err)
	}
	return ran{code, stdout.String(), stderr.String()}
}

// tool runs the Herdr service entry with extra KEY=VALUE entries.
func (l *legacy) tool_(args []string, extra ...string) ran {
	return finished(l.t, l.command(append([]string{l.tool}, args...), extra...))
}

func (l *legacy) recordPath(name string) string {
	return filepath.Join(l.xdg, "herdr-service", name+".json")
}

func (l *legacy) record(name string) map[string]any {
	l.t.Helper()
	var data map[string]any
	raw, err := os.ReadFile(l.recordPath(name))
	if err != nil || json.Unmarshal(raw, &data) != nil {
		l.t.Fatalf("record %s: %v", name, err)
	}
	return data
}

func (l *legacy) calls() []string {
	data, err := os.ReadFile(l.log)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func (l *legacy) notifications() []string {
	var shown []string
	for _, call := range l.calls() {
		if strings.HasPrefix(call, "notification show") {
			shown = append(shown, call)
		}
	}
	return shown
}

func (l *legacy) setState(change func(map[string]any)) {
	var state map[string]any
	data, _ := os.ReadFile(l.state)
	json.Unmarshal(data, &state)
	change(state)
	data, _ = json.Marshal(state)
	os.WriteFile(l.state, data, 0o644)
}

func panesOf(state map[string]any) map[string]any { return state["panes"].(map[string]any) }

// finish: the service's command ends, only the shell holds the pane's foreground.
func (l *legacy) finish(pane string) {
	l.setState(func(state map[string]any) { panesOf(state)[pane].(map[string]any)["fg"] = []any{} })
}

// editRecord changes a record under herdr-service's own lock (a hook may be writing it).
func (l *legacy) editRecord(name string, change func(map[string]any)) {
	dir := filepath.Join(l.xdg, "herdr-service")
	withFlock(filepath.Join(dir, ".lock"), syscall.LOCK_EX, func() error {
		data := l.record(name)
		change(data)
		raw, _ := json.Marshal(data)
		return os.WriteFile(l.recordPath(name), raw, 0o644)
	})
}

func (l *legacy) writeRecord(name string, data map[string]any) {
	raw, _ := json.Marshal(data)
	if err := os.WriteFile(l.recordPath(name), raw, 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func waitFor(t *testing.T, check func() bool, seconds float64) {
	t.Helper()
	deadline := time.Now().Add(time.Duration(seconds * float64(time.Second)))
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func nowS() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// start is what an older herdr-service's `start` left: tab svc-<name> in the services workspace (or --workspace) and
// its record with the shell's identity.
func (l *legacy) start(name string, argv []string, env map[string]string) {
	l.t.Helper()
	split := 0
	for split < len(argv) && argv[split] != "--" {
		split++
	}
	options, command := argv[:split], argv[split+1:]
	opt := func(flag, fallback string) string {
		for _, alias := range []string{flag, map[string]string{"--workspace": "--session"}[flag]} {
			if value := option(options, alias); alias != "" && value != "" {
				return value
			}
		}
		return fallback
	}
	cwd, _ := filepath.EvalSymlinks(opt("--cwd", "/tmp"))
	ready, respawn := opt("--ready", ""), opt("--respawn", "")
	workspace, label, override := opt("--workspace", ""), "services", false
	var data map[string]any
	l.setState(func(state map[string]any) {
		rows := normWorkspaces(state)
		if workspace != "" && workspace != "services" {
			label, override = "", true
			for _, row := range rows {
				if row.(obj)["workspace_id"] == workspace {
					label, _ = row.(obj)["label"].(string)
				}
			}
		} else {
			var found obj
			for _, row := range rows {
				if row.(obj)["label"] == "services" {
					found = row.(obj)
				}
			}
			if found == nil {
				serial, _ := state["ws_serial"].(float64)
				state["ws_serial"] = serial + 1
				found = obj{"workspace_id": "ws" + jsonNumber(serial+1), "label": "services"}
				rows = append(rows, found)
			}
			workspace = found["workspace_id"].(string)
		}
		state["workspaces"] = rows
		created, _ := state["created"].([]any)
		n := len(created) + 1
		pane := "w1:p" + jsonNumber(float64(n))
		state["created"] = append(created, pane)
		fg := []any{101}
		if env["FAKE_RUN_IDLE"] == "1" {
			fg = []any{}
		}
		panesOf(state)[pane] = obj{"fg": fg, "tab": "w1:t" + jsonNumber(float64(n)), "shell": 1000 + n, "label": "svc-" + name}
		timeout := 60.0
		if value := opt("--timeout-s", ""); value != "" {
			timeout, _ = shared.PyFloat(value)
		}
		var commandWords []any
		for _, word := range command {
			commandWords = append(commandWords, word)
		}
		raw := make([]byte, 16)
		rand.Read(raw)
		data = map[string]any{"cwd": cwd, "command": commandWords, "ready": nil, "timeout_s": timeout, "respawn": nil,
			"machine": nil, "workspace_id": workspace, "session_label": label, "pane_id": pane,
			"tab_id": "w1:t" + jsonNumber(float64(n)), "pane_shell": []any{1000 + n, "Sun Jan 1 00:00:00 2023"},
			"token": hex.EncodeToString(raw), "started_at": nowS(), "run_started_at": nowS(), "health": "starting"}
		if ready != "" {
			data["ready"], data["health"] = ready, "up"
		}
		if respawn != "" {
			data["respawn"], _ = shared.PyFloat(respawn)
		}
		if override {
			data["workspace_override"] = true
		}
		if lane, ok := env["LOOMATIC_LANE"]; ok {
			if lane == "" {
				lane = "(unnamed)"
			}
			data["lane"] = map[string]any{"name": lane}
		}
	})
	os.MkdirAll(filepath.Join(l.xdg, "herdr-service"), 0o755)
	l.writeRecord(name, data)
}

func jsonNumber(value float64) string { raw, _ := json.Marshal(value); return string(raw) }

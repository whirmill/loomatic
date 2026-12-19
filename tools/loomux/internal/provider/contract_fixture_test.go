package provider_test

// The fixture of tools/mux/tests/tools/test_mux_provider_contract.py: one provider over its subprocess fake (fakecli:
// the Go fake rex and herdr, this test binary run again), in this process's environment; "fake": the in-memory
// fakes.Provider (its panes run nothing).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakecli"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMain(m *testing.M) {
	fakecli.Dispatch()
	os.Exit(gokit.Main(m))
}

const (
	session      = "session:01-test"
	otherSession = "session:02-other"
	rexCaller    = "block:00"
	herdrCaller  = "w1:p1"
)

// program says hello with its MARK, reports itself working (OSC 7501, a root record), then sleeps.
const program = `printf 'hello %s\n' "$MARK"; printf '\033]7501;state=working:app=fake\033\\'; sleep 60`

var programArgv = []string{"sh", "-c", program}

type harness struct {
	t                                    *testing.T
	name, base, bin, state, log          string
	p                                    provider.Provider
	fake                                 *fakes.Provider
	caller, workspace, otherWS, gonePane string
}

func newHarness(t *testing.T, name string) *harness {
	base, err := os.MkdirTemp("/tmp", "prov-"+name+"-") // short: Unix socket paths
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	h := &harness{t: t, name: name, base: base, bin: filepath.Join(base, "bin"), state: filepath.Join(base, "state.json"),
		log: filepath.Join(base, "calls.jsonl")}
	os.WriteFile(h.log, nil, 0o644)
	for _, key := range []string{"REX_BLOCK", "REX_SESSION", "HERDR_PANE_ID", "HERDR_ENV", "HERDR_SOCKET_PATH",
		"LOOMUX_BACKEND", "LOOMUX_NOTICE_TTY", "LOOMUX_NOTICE_TTY_ANCHOR"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	t.Setenv("FAKE_REX_OWNER", fmt.Sprint(os.Getpid()))
	t.Setenv("FAKE_REX_STRICT_SESSION", "1")
	t.Setenv("LOOMUX_NOTICE_TTY", "none")
	switch name {
	case "rex":
		fakecli.Install(h.bin, "rex")
		h.write(map[string]any{"session": session, "serial": 0, "windows": []any{}, "pids": []any{}, "dir": base,
			"log": h.log, "sessions": []any{map[string]any{"session_id": session, "label": "work"},
				map[string]any{"session_id": otherSession, "label": "other"}},
			"blocks": map[string]any{rexCaller: map[string]any{"window_id": "window:00", "session": session,
				"label": "coord"}}})
		t.Setenv("FAKE_REX_STATE", h.state)
		t.Setenv("REX_BLOCK", rexCaller)
		t.Setenv("LOOMUX_JOB_REX", filepath.Join(h.bin, "rex"))
		t.Setenv("FAKE_REX_HOSTS", `[{"id": "host:1", "label": "box2", "endpoints": ["ssh://me@box2.lan"]}, `+
			`{"id": "host:2", "label": "web", "endpoints": ["https://web"]}]`)
	case "herdr":
		fakecli.Install(h.bin, "herdr")
		h.write(map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "work"},
			map[string]any{"workspace_id": "w2", "label": "other"}},
			"panes": map[string]any{herdrCaller: map[string]any{"tab_id": "w1:t1", "workspace_id": "w1",
				"label": "coord", "pid": 0}}, "serial": 1, "pids": []any{}, "dir": base, "log": h.log,
			"machines": []any{map[string]any{"id": "m1", "label": "box2", "target": "me@box2.lan", "enabled": true},
				map[string]any{"id": "m2", "label": "bad", "target": "-oProxy=x", "enabled": false},
				map[string]any{"id": "m3", "label": "local"}}})
		t.Setenv("FAKE_HERDR_STATE", h.state)
		t.Setenv("HERDR_PANE_ID", herdrCaller)
		t.Setenv("LOOMUX_JOB_HERDR", filepath.Join(h.bin, "herdr"))
	}
	t.Setenv("PATH", h.bin+":"+os.Getenv("PATH"))
	h.caller, h.workspace, h.otherWS, h.gonePane = "w1:p1", "w1", "w2", "w9:p9"
	switch name {
	case "fake":
		h.fake = fakes.New()
		h.fake.AddWorkspace("w1", "work")
		h.fake.AddWorkspace("w2", "other")
		h.fake.Own = h.fake.AddPane("coord", "w1")
		h.p = h.fake
	case "rex":
		h.p = provider.New("rex", "loomux-job")
		h.caller, h.workspace, h.otherWS, h.gonePane = rexCaller, session, otherSession, "block:99"
	default:
		h.p = provider.New("herdr", "loomux-job")
		h.caller = herdrCaller
	}
	t.Cleanup(h.cleanup)
	return h
}

// each runs body over each harness of names ("rex", "herdr", "fake").
func each(t *testing.T, names []string, body func(t *testing.T, h *harness)) {
	for _, name := range names {
		t.Run(name, func(t *testing.T) { body(t, newHarness(t, name)) })
	}
}

var (
	real  = []string{"rex", "herdr"}
	every = []string{"rex", "herdr", "fake"}
)

func (h *harness) write(state map[string]any) {
	data, _ := json.Marshal(state)
	os.WriteFile(h.state, data, 0o644)
}

func (h *harness) load() map[string]any {
	data, _ := os.ReadFile(h.state)
	state := map[string]any{}
	json.Unmarshal(data, &state)
	return state
}

func (h *harness) edit(change func(map[string]any)) {
	state := h.load()
	change(state)
	h.write(state)
}

func (h *harness) calls() [][]string {
	data, _ := os.ReadFile(h.log)
	var rows [][]string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row []string
		json.Unmarshal([]byte(line), &row)
		var kept []string
		for _, word := range row {
			if word != "--autostart=false" {
				kept = append(kept, word)
			}
		}
		rows = append(rows, kept)
	}
	return rows
}

func (h *harness) open(label, mark, workspace string) provider.IDs {
	h.t.Helper()
	if workspace == "" {
		workspace = h.workspace
	}
	if label == "" {
		label = "job-probe"
	}
	ids, err := h.p.OpenPane(workspace, label, h.base, programArgv, []provider.KV{{Key: "MARK", Value: mark}})
	if err != nil {
		h.t.Fatal(err)
	}
	return ids
}

func (h *harness) paneOf(ids provider.IDs) string {
	return fmt.Sprint(ids.Value(h.p.IDKeys()[0]))
}

func (h *harness) row(pane string) map[string]any {
	key := "panes"
	if h.name == "rex" {
		key = "blocks"
	}
	found, _ := h.load()[key].(map[string]any)[pane].(map[string]any)
	return found
}

func (h *harness) file(pane, field string) string {
	path, _ := h.row(pane)[field].(string)
	if path == "" {
		return ""
	}
	data, _ := os.ReadFile(path)
	return string(data)
}

func (h *harness) output(pane string) string { return h.file(pane, "out") }
func (h *harness) input(pane string) string  { return h.file(pane, "in") }

func (h *harness) waitFor(what string, condition func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *harness) cleanup() {
	if h.name == "fake" {
		return
	}
	pids, _ := h.load()["pids"].([]any)
	for _, pid := range pids {
		if number, ok := pid.(float64); ok && number > 0 {
			syscall.Kill(-int(number), syscall.SIGKILL)
		}
	}
}

func want(t *testing.T, got, expected any) {
	t.Helper()
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(expected)
	if string(a) != string(b) {
		t.Fatalf("got  %s\nwant %s", a, b)
	}
}

func contains(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%q not in %q", part, text)
	}
}

func errorWith(t *testing.T, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Fatalf("%v, want an error with %q", err, part)
	}
}

var _ = shared.BackendNames

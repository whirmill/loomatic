package lanesession

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

type lanes struct {
	t     *testing.T
	root  string
	state string
}

// newLanes is a state home with lane demo's start record (generation g1, kind codex, pane block:1).
func newLanes(t *testing.T, kind string) *lanes {
	root := gokit.Home(t)
	l := &lanes{t, root, filepath.Join(root, "state")}
	meta := filepath.Join(l.state, "lane/demo/.meta")
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	record := `{"generation": "g1", "kind": "` + kind + `", "pane_id": "block:1"}`
	if err := os.WriteFile(filepath.Join(meta, "lane.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *lanes) hook(harness, generation, payload string, extra ...string) string {
	env := shared.Env{"HOME": l.root, "XDG_STATE_HOME": l.state, "LOOMATIC_LANE": "demo",
		"LOOMATIC_LANE_GENERATION": generation}
	for _, entry := range extra {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	var out strings.Builder
	code := Main([]string{harness}, Deps{Stdin: strings.NewReader(payload), Stdout: &out, Env: env,
		Now: func() time.Time { return time.Unix(1766000000, 500000000) }})
	if code != 0 {
		l.t.Fatalf("exit %d", code)
	}
	return out.String()
}

func (l *lanes) session() string { return filepath.Join(l.state, "lane/demo/.meta/session") }

func codexStart(session string) string {
	return `{"hook_event_name": "SessionStart", "session_id": "` + session + `", "cwd": "/work"}`
}

// test_the_lane_session_hook_records_its_lane_through_the_shared_state_library (test_mux_shared_foundations.py)
func TestTheLaneSessionHookRecordsItsLaneThroughTheSharedStateLibrary(t *testing.T) {
	l := newLanes(t, "codex")
	l.hook("codex", "g0", codexStart("stale"))
	if _, err := os.Stat(l.session()); err == nil {
		t.Fatal("another generation's harness records nothing")
	}
	l.hook("codex", "g1", codexStart("sess-1"))
	written := shared.ReadJSON(l.session())
	if written == nil || written.Str("session") != "sess-1" || written.Str("generation") != "g1" ||
		written.Str("pane_id") != "block:1" || written.Str("cwd") != "/work" {
		t.Fatalf("written %v", written)
	}
	data, _ := os.ReadFile(l.session())
	if want := `{"v": 1, "harness": "codex", "session": "sess-1", "cwd": "/work", "generation": "g1", ` +
		`"pane_id": "block:1", "at": 1766000000.5}`; string(data) != want {
		t.Fatalf("session file %s", data)
	}
	if info, _ := os.Stat(l.session()); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(l.session()))
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{"lane.json", "session"}) {
		t.Fatalf("meta holds %v (no temporary file)", names)
	}
	if lanes, _ := os.ReadDir(filepath.Join(l.state, "lane")); len(lanes) != 1 || lanes[0].Name() != "demo" {
		t.Fatalf("lane directory %v", lanes)
	}
}

// The module docstring's rules: a nested harness, another kind, an unsafe session, another Codex event, no lane, and
// agy's `{}` whatever happens.
func TestTheHookRecordsOnlyTheLanesOwnHarnessAndAgyAlwaysAnswers(t *testing.T) {
	l := newLanes(t, "codex")
	for _, c := range []struct {
		name, harness, payload string
		extra                  []string
	}{
		{"nested codex", "codex", codexStart("sess-2"), []string{"CODEX_THREAD_ID=parent"}},
		{"another kind", "agy", `{"conversationId": "c-1"}`, nil},
		{"an option as session", "codex", codexStart("-rf"), nil},
		{"whitespace in session", "codex", codexStart("a b"), nil},
		{"another event", "codex", `{"hook_event_name": "Stop", "session_id": "s"}`, nil},
		{"not JSON", "codex", `{`, nil},
		{"no payload", "codex", ``, nil},
		{"not a lane name", "codex", codexStart("s"), []string{"LOOMATIC_LANE=Demo"}},
		{"no generation", "codex", codexStart("s"), []string{"LOOMATIC_LANE_GENERATION="}},
	} {
		out := l.hook(c.harness, "g1", c.payload, c.extra...)
		if _, err := os.Stat(l.session()); err == nil {
			t.Fatalf("%s: recorded", c.name)
		}
		if want := map[bool]string{true: "{}\n", false: ""}[c.harness == "agy"]; out != want {
			t.Fatalf("%s: printed %q", c.name, out)
		}
	}
	// The same session as the inherited variable is the lane's own harness (Herdr's Codex hook's test).
	l.hook("codex", "g1", codexStart("sess-3"), "CODEX_THREAD_ID=sess-3")
	if written := shared.ReadJSON(l.session()); written == nil || written.Str("session") != "sess-3" {
		t.Fatalf("own session not recorded: %v", written)
	}
	a := newLanes(t, "agy")
	if out := a.hook("agy", "g1", `{"conversationId": "conv-1", "cwd": "/w"}`); out != "{}\n" {
		t.Fatalf("agy printed %q", out)
	}
	if written := shared.ReadJSON(a.session()); written == nil || written.Str("harness") != "agy" ||
		!pyjson.Eq(written.Value("v"), 1) {
		t.Fatalf("agy record %v", written)
	}
	var out strings.Builder
	if code := Main([]string{"agy", "extra"}, Deps{Stdin: strings.NewReader(""), Stdout: &out}); code != 0 ||
		out.String() != "" {
		t.Fatalf("two arguments: %d %q", code, out.String())
	}
}

// TestTheSessionFileIsPutOnDiskBeforeItsReplace: the session file is flushed before its rename, as lane_session.py's
// mux_shared.write_private does by default (Go-only: the fsync parity fix).
func TestTheSessionFileIsPutOnDiskBeforeItsReplace(t *testing.T) {
	l := newLanes(t, "codex")
	saved := shared.Fsync
	t.Cleanup(func() { shared.Fsync = saved })
	flushed := 0
	shared.Fsync = func(file *os.File) error { flushed++; return saved(file) }
	l.hook("codex", "g1", codexStart("sess-1"))
	if shared.ReadJSON(l.session()) == nil || flushed == 0 {
		t.Fatalf("session file written without a flush (%d)", flushed)
	}
}

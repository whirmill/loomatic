package claudestatus

// The managed Claude Code status line helper (#542). testdata/status-line-docs.json is the status line input Claude
// Code documents (code.claude.com/docs/en/statusline, "Full JSON schema", read 2026-12-28 for Claude Code 2.1.358:
// rate_limits.five_hour and seven_day with used_percentage and resets_at, epoch seconds), with every field beside them
// (session_id, transcript_path, cwd, prompt_id, cost...) that the record must never hold.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

type home struct {
	t           *testing.T
	root, state string
}

// newHome is a state home with lane demo's start record (generation g1, this kind).
func newHome(t *testing.T, kind string) *home {
	root := gokit.Home(t)
	h := &home{t, root, filepath.Join(root, "state")}
	meta := filepath.Join(h.state, "lane/demo/.meta")
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	record := `{"generation": "g1", "kind": "` + kind + `", "pane_id": "block:1"}`
	if err := os.WriteFile(filepath.Join(meta, "lane.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *home) env(extra ...string) shared.Env {
	env := shared.Env{"HOME": h.root, "XDG_STATE_HOME": h.state, "LOOMATIC_LANE": "demo",
		"LOOMATIC_LANE_GENERATION": "g1"}
	for _, entry := range extra {
		key, value, _ := strings.Cut(entry, "=")
		if value == "" {
			delete(env, key)
		} else {
			env[key] = value
		}
	}
	return env
}

// run is the helper on payload with argv in this environment: its output; its exit must be 0.
func (h *home) run(argv []string, payload []byte, env shared.Env) []byte {
	h.t.Helper()
	var out bytes.Buffer
	code := Main(argv, Deps{Stdin: bytes.NewReader(payload), Stdout: &out, Env: env,
		Now: func() time.Time { return time.Unix(1738420000, 250000000) }})
	if code != 0 {
		h.t.Fatalf("exit %d", code)
	}
	return out.Bytes()
}

func (h *home) recordPath() string { return filepath.Join(h.state, "lane/demo/.meta/rate-limits.json") }

func (h *home) record() map[string]any {
	h.t.Helper()
	data, err := os.ReadFile(h.recordPath())
	if err != nil {
		h.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func docsSample(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "status-line-docs.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func keys(object map[string]any) []string {
	var out []string
	for key := range object {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

// The record holds the two windows' used_percentage and resets_at, the lane's generation and when, and nothing else of
// the status line input: no session, transcript path, cwd, prompt, cost, model, workspace, nor the spend limit.
func TestTheRecordHoldsOnlyTheRateLimitWindows(t *testing.T) {
	h := newHome(t, "claude")
	if out := h.run(nil, docsSample(t), h.env()); len(out) != 0 {
		t.Fatalf("printed %q", out)
	}
	record := h.record()
	if got := keys(record); !slices.Equal(got, []string{"at", "five_hour", "generation", "seven_day", "v"}) {
		t.Fatalf("keys %v", got)
	}
	want := map[string][2]float64{"five_hour": {23.5, 1738425600}, "seven_day": {41.2, 1738857600}}
	for name, values := range want {
		window := record[name].(map[string]any)
		if got := keys(window); !slices.Equal(got, []string{"resets_at", "used_percentage"}) {
			t.Fatalf("%s keys %v", name, got)
		}
		if window["used_percentage"] != values[0] || window["resets_at"] != values[1] {
			t.Errorf("%s %v", name, window)
		}
	}
	if record["v"] != 1.0 || record["generation"] != "g1" || record["at"] != 1738420000.25 {
		t.Errorf("record %v", record)
	}
	raw, _ := os.ReadFile(h.recordPath())
	for _, never := range []string{"abc123", "transcript", "/current/working", "550e8400", "spend", "Opus", "cost",
		"project"} {
		if strings.Contains(string(raw), never) {
			t.Errorf("record holds %q: %s", never, raw)
		}
	}
	if info, err := os.Stat(h.recordPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", info, err)
	}
}

// A window without a numeric resets_at is left out, a used_percentage that is not a number too.
func TestAWindowIsRecordedOnlyWithANumericReset(t *testing.T) {
	h := newHome(t, "claude")
	h.run(nil, []byte(`{"rate_limits": {"five_hour": {"used_percentage": "100", "resets_at": 1738425600},
		"seven_day": {"used_percentage": 100, "resets_at": "soon"}}}`), h.env())
	record := h.record()
	if _, ok := record["seven_day"]; ok {
		t.Errorf("seven_day kept: %v", record)
	}
	if window := record["five_hour"].(map[string]any); !slices.Equal(keys(window), []string{"resets_at"}) {
		t.Errorf("five_hour %v", window)
	}
}

// With --tee its output is its input byte for byte (whatever it is: a chained user status line reads it), and it
// still records; without --tee it prints nothing.
func TestTeePassesItsInputThroughUnchanged(t *testing.T) {
	h := newHome(t, "claude")
	for _, payload := range [][]byte{docsSample(t), []byte("not json\x00\xff\n\n"), {}, bytes.Repeat([]byte("x"), 3<<20)} {
		if out := h.run([]string{Tee}, payload, h.env()); !bytes.Equal(out, payload) {
			t.Errorf("tee changed %d bytes into %d", len(payload), len(out))
		}
	}
	os.Remove(h.recordPath())
	if out := h.run([]string{Tee}, docsSample(t), h.env()); !bytes.Equal(out, docsSample(t)) {
		t.Fatal("tee changed the sample")
	}
	if record := h.record(); record["five_hour"] == nil {
		t.Errorf("tee recorded nothing: %v", record)
	}
}

// A chained command that stops reading (its end of the pipe closed) neither fails the helper nor loses the record.
func TestTeeRecordsWhenTheChainedCommandReadsNothing(t *testing.T) {
	h := newHome(t, "claude")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	payload := append(docsSample(t), bytes.Repeat([]byte(" "), 1<<17)...) // more than a pipe buffer
	code := Main([]string{Tee}, Deps{Stdin: bytes.NewReader(payload), Stdout: writer, Env: h.env(),
		Now: time.Now})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if record := h.record(); record["seven_day"] == nil {
		t.Errorf("record %v", record)
	}
}

// Every case where it records nothing is silent, exit 0, and prints nothing (with --tee: its input only).
func TestNothingIsRecordedOutsideTheLanesOwnClaudeAndNothingFails(t *testing.T) {
	sample := docsSample(t)
	for _, test := range []struct {
		name, kind string
		argv       []string
		payload    []byte
		env        []string
		breakState bool
	}{
		{"outside a lane", "claude", nil, sample, []string{"LOOMATIC_LANE="}, false},
		{"no generation", "claude", nil, sample, []string{"LOOMATIC_LANE_GENERATION="}, false},
		{"another generation", "claude", nil, sample, []string{"LOOMATIC_LANE_GENERATION=g2"}, false},
		{"an invalid lane name", "claude", nil, sample, []string{"LOOMATIC_LANE=../demo"}, false},
		{"a Codex lane", "codex", nil, sample, nil, false},
		{"a nested Claude Code", "claude", nil, sample, []string{"CLAUDE_CODE_SESSION_ID=parent"}, false},
		{"no rate_limits", "claude", nil, []byte(`{"session_id": "abc123..."}`), nil, false},
		{"rate_limits not an object", "claude", nil, []byte(`{"rate_limits": [1]}`), nil, false},
		{"not JSON", "claude", nil, []byte("{"), nil, false},
		{"empty input", "claude", nil, nil, nil, false},
		{"an unknown argument", "claude", []string{"--chain"}, sample, nil, false},
		{"an unwritable state", "claude", nil, sample, nil, true},
		{"an unwritable state, tee", "claude", []string{Tee}, sample, nil, true},
	} {
		h := newHome(t, test.kind)
		if test.breakState {
			meta := filepath.Join(h.state, "lane/demo/.meta")
			os.Chmod(meta, 0o500)
			t.Cleanup(func() { os.Chmod(meta, 0o755) })
		}
		out := h.run(test.argv, test.payload, h.env(test.env...))
		want := []byte{}
		if slices.Contains(test.argv, Tee) {
			want = test.payload
		}
		if !bytes.Equal(out, want) {
			t.Errorf("%s: printed %q", test.name, out)
		}
		if _, err := os.Stat(h.recordPath()); err == nil {
			t.Errorf("%s: recorded", test.name)
		}
	}
}

// The lane's own Claude Code passes its session as CLAUDE_CODE_SESSION_ID: the same session records.
func TestTheLanesOwnSessionRecords(t *testing.T) {
	h := newHome(t, "claude")
	h.run(nil, docsSample(t), h.env("CLAUDE_CODE_SESSION_ID=abc123..."))
	if record := h.record(); record["five_hour"] == nil {
		t.Errorf("record %v", record)
	}
}

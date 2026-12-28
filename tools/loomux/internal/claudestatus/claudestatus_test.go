package claudestatus

// The managed Claude Code status line helper (#542). testdata/status-line-docs.json is the status line input Claude
// Code documents (code.claude.com/docs/en/statusline, "Full JSON schema", read 2026-12-28 for Claude Code 2.1.358:
// rate_limits.five_hour and seven_day with used_percentage and resets_at, epoch seconds), with every field beside them
// (session_id, transcript_path, cwd, prompt_id, cost...) that the record must never hold.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// helperProcess marks the test binary run as the helper itself, its stdout the process's own fd 1.
const helperProcess = "CLAUDESTATUS_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperProcess) == "1" {
		os.Exit(Main([]string{Tee}, Deps{}))
	}
	os.Exit(gokit.Main(m))
}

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
	if out := h.run(nil, docsSample(t), h.env()); string(out) != docsLine {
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

// Every window present and not null is recorded, with only its numeric fields: a textual or null field is left out, a
// window that is no object is {} (the reader then voids the record whole: #609 review), a null window is no window, and
// no text of the input reaches the record.
func TestEveryPresentWindowIsRecordedWithItsNumericFieldsOnly(t *testing.T) {
	for _, test := range []struct {
		name, payload string
		want          map[string][]string // window -> its recorded fields; a window not named must be absent
	}{
		{"textual fields", `{"five_hour": {"used_percentage": "100", "resets_at": 1738425600},
			"seven_day": {"used_percentage": 100, "resets_at": "secret-text"}}`,
			map[string][]string{"five_hour": {"resets_at"}, "seven_day": {"used_percentage"}}},
		{"null fields", `{"five_hour": {"used_percentage": null, "resets_at": null}, "seven_day": {}}`,
			map[string][]string{"five_hour": nil, "seven_day": nil}},
		{"no object", `{"five_hour": "secret-text", "seven_day": [100, 1738425600]}`,
			map[string][]string{"five_hour": nil, "seven_day": nil}},
		{"a null window", `{"five_hour": {"used_percentage": 1, "resets_at": 2}, "seven_day": null}`,
			map[string][]string{"five_hour": {"resets_at", "used_percentage"}}},
	} {
		h := newHome(t, "claude")
		h.run(nil, []byte(`{"rate_limits": `+test.payload+`}`), h.env())
		record := h.record()
		for _, name := range Windows {
			fields, want := test.want[name]
			window, got := record[name].(map[string]any)
			if got != want || (got && !slices.Equal(keys(window), fields)) {
				t.Errorf("%s: %s %v", test.name, name, record[name])
			}
		}
		if raw, _ := os.ReadFile(h.recordPath()); strings.Contains(string(raw), "secret") {
			t.Errorf("%s: text copied: %s", test.name, raw)
		}
	}
}

// A read error on stdin in --tee records nothing (what was read is passed through all the same).
func TestTeeRecordsNothingAfterAReadError(t *testing.T) {
	h := newHome(t, "claude")
	var out bytes.Buffer
	code := Main([]string{Tee}, Deps{Stdin: io.MultiReader(bytes.NewReader(docsSample(t)), failingReader{}),
		Stdout: &out, Env: h.env(), Now: time.Now})
	if code != 0 || !bytes.Equal(out.Bytes(), docsSample(t)) {
		t.Fatalf("exit %d, %d bytes", code, out.Len())
	}
	if _, err := os.Stat(h.recordPath()); err == nil {
		t.Error("recorded after a read error")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

// With --tee its output is its input byte for byte (whatever it is: a chained user status line reads it), and it
// still records; without --tee it prints only its usage line (TestAloneItPrintsTheRateLimitUsage).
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

// docsLine is the line the helper alone prints for the documented sample (five_hour 23.5%, seven_day 41.2%).
const docsLine = "5h 24% · 7d 41%\n"

// Every case where it records nothing exits 0 and prints only its usage line, the same as in a lane (with --tee: its
// input only; with an unknown argument or input it cannot read, nothing).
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
		switch {
		case slices.Contains(test.argv, Tee):
			want = test.payload
		case test.argv == nil && bytes.Equal(test.payload, sample):
			want = []byte(docsLine)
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

// The real path: the helper's stdout is its fd 1, a pipe whose reader (a chained `echo hi`) closed before reading, and
// more input than a pipe holds (64 KiB). The process ignores SIGPIPE there, so it is not killed: it exits 0 and records.
func TestTeeOnItsOwnStdoutSurvivesAChainedCommandThatReadsNothing(t *testing.T) {
	h := newHome(t, "claude")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	defer writer.Close()
	payload := append(docsSample(t), bytes.Repeat([]byte(" "), 200<<10)...)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = []string{helperProcess + "=1", "HOME=" + h.root, "XDG_STATE_HOME=" + h.state, "LOOMATIC_LANE=demo",
		"LOOMATIC_LANE_GENERATION=g1", "PATH=" + gokit.SystemPath()}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(payload), writer
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v (stderr %q)", err, stderr.String())
	}
	if record := h.record(); record["five_hour"] == nil {
		t.Errorf("record %v", record)
	}
}

// Alone, the helper prints one line of the rate-limit usage (the owner's decision, #542): each window's used share
// rounded to an integer, in its order, only the numbers of the input; nothing without rate_limits or a usable window,
// for input that is no JSON or too much of it; never colour or any other text of the input. Outside a lane too.
func TestAloneItPrintsTheRateLimitUsage(t *testing.T) {
	// valid JSON however much of it is read: the object, then blanks past the bound
	big := append([]byte(`{"rate_limits": {"five_hour": {"used_percentage": 1}}}`), bytes.Repeat([]byte(" "), maxInput)...)
	for _, test := range []struct {
		name, payload, want string
	}{
		{"both", `{"rate_limits": {"five_hour": {"used_percentage": 42.4, "resets_at": 1}, "seven_day": {"used_percentage": 17.5}}}`,
			"5h 42% · 7d 18%\n"},
		{"seven_day first in the input", `{"rate_limits": {"seven_day": {"used_percentage": 0}, "five_hour": {"used_percentage": 100}}}`,
			"5h 100% · 7d 0%\n"},
		{"only five_hour", `{"rate_limits": {"five_hour": {"used_percentage": 99.6}}}`, "5h 100%\n"},
		{"only seven_day", `{"rate_limits": {"seven_day": {"used_percentage": 3}, "spend_limit": {"used_percentage": 9}}}`,
			"7d 3%\n"},
		{"above 100", `{"rate_limits": {"five_hour": {"used_percentage": 104}}}`, "5h 104%\n"},
		{"textual and negative", `{"rate_limits": {"five_hour": {"used_percentage": "42"}, "seven_day": {"used_percentage": -1}}}`, ""},
		{"null windows", `{"rate_limits": {"five_hour": null, "seven_day": {}}}`, ""},
		{"no rate_limits", `{"session_id": "abc", "cwd": "/secret"}`, ""},
		{"no JSON", `5h 99%`, ""},
		{"a JSON string", `"5h 99%"`, ""},
		{"too much input", string(big), ""},
	} {
		h := newHome(t, "claude")
		for _, env := range []shared.Env{h.env(), h.env("LOOMATIC_LANE=")} {
			if out := h.run(nil, []byte(test.payload), env); string(out) != test.want {
				t.Errorf("%s (%s): printed %q, want %q", test.name, env.Get("LOOMATIC_LANE"), out, test.want)
			}
		}
	}
}

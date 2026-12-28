package lane

// #601: a Claude Code session resumed in another pane than the one it started its lanes from is told of them once by its
// SessionStart hook, and adopts none. In process, on the Rex and Herdr fakes.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// resumeOf is the SessionStart payload of a resume of session (source: how it started).
func resumeOf(session, source string) string {
	return fmt.Sprintf(`{"session_id":%q,"transcript_path":"/x/%s.jsonl","cwd":"/x","hook_event_name":"SessionStart",`+
		`"source":%q}`, session, session, source)
}

// leftIn records lane as started by Claude Code session (none for "") from pane.
func leftIn(e *engine, lane, pane, session string) {
	e.lane(lane, "idle")
	e.updateStart(lane, func(data *jsonvalue.Object) {
		data.Set("coordinator", pane)
		if session != "" {
			data.Set(sessionField, claudeSessionMark(session))
		}
	})
}

// rewokenBy runs the hook with payload: its exit and what it wrote.
func rewokenBy(t *testing.T, e *engine, payload string) (int, string, string) {
	t.Helper()
	rewakeIn = strings.NewReader(payload)
	return e.run(RewakeCommand, "--claude")
}

func TestAResumeInAnotherPaneIsToldOnceOfTheLanesItsSessionLeftInAGonePane(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		inClaude(t, e)
		gone, live := e.fake.AddPane("before", ""), e.fake.AddPane("elsewhere", "")
		e.fake.Vanish(gone)
		leftIn(e, "lane-a", gone, "s-1")
		leftIn(e, "lane-b", live, "s-1") // its pane lives: the session may still run there
		leftIn(e, "lane-c", gone, "s-2") // another session's
		leftIn(e, "lane-d", gone, "")    // recorded before #601: no session
		for _, payload := range []string{resumeOf("s-1", "startup"), resumeOf("s-1", "compact"), stopNow,
			resumeOf("s-3", "resume"), "{}"} {
			if code, out, errs := rewokenBy(t, e, payload); code != 0 || out != "" || errs != "" {
				t.Errorf("%s: %d %q %q", payload, code, out, errs)
			}
		}
		code, out, errs := rewokenBy(t, e, resumeOf("s-1", "resume"))
		lines := strings.Split(strings.TrimSuffix(errs, "\n"), "\n")
		if code != rewakeExit || out != "" || len(lines) != 2 ||
			!strings.HasPrefix(lines[0], "[lane listener] This session was resumed in pane "+e.fake.Own+",") ||
			!strings.Contains(lines[0], "none was adopted") || lines[1] != "- lane-a (from pane "+gone+"): lane result "+
			"lane-a reads its result, lane read lane-a its screen, lane close lane-a closes it" {
			t.Fatalf("%d %q %q", code, out, errs)
		}
		if record := e.startRecord("lane-a"); record.Value("coordinator") != gone {
			t.Errorf("it was adopted: %v", record)
		}
		if code, out, errs := rewokenBy(t, e, resumeOf("s-1", "resume")); code != 0 || out != "" || errs != "" {
			t.Errorf("told again: %d %q %q", code, out, errs)
		}
		leftIn(e, "lane-e", gone, "s-1") // one more since: told, alone
		if code, _, errs := rewokenBy(t, e, resumeOf("s-1", "resume")); code != rewakeExit ||
			!strings.Contains(errs, "\n- lane-e (from pane ") || strings.Contains(errs, "lane-a") {
			t.Errorf("a new one: %d %q", code, errs)
		}
	})
}

// A pane that owns a lane is not this case: its own lanes are what its wait follows.
func TestAResumeInAPaneThatOwnsALaneTellsNoneLeftElsewhere(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		inClaude(t, e)
		gone := e.fake.AddPane("before", "")
		e.fake.Vanish(gone)
		leftIn(e, "lane-a", gone, "s-1")
		e.lane("lane-o", "idle") // the pane's own (with an outcome to come, the hook waits for it instead)
		saved := rewakeOut
		t.Cleanup(func() { rewakeOut = saved })
		rewakeOut = func() io.Writer { return io.Discard }
		if code := resumedAway(e.fake.Own, []byte(resumeOf("s-1", "resume"))); code != 0 {
			t.Errorf("told: %d", code)
		}
		os.Remove(e.statePath("lane-o", ".lane"))
		if code := resumedAway(e.fake.Own, []byte(resumeOf("s-1", "resume"))); code != rewakeExit {
			t.Errorf("not told once the pane owns none: %d", code)
		}
	})
}

// Within its bound: at most rewakeEvents lines of at most EventLineMax bytes; the rest is counted.
func TestAResumesReportOfLanesLeftElsewhereIsBounded(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		inClaude(t, e)
		gone := e.fake.AddPane("before", "")
		e.fake.Vanish(gone)
		for index := range 20 {
			leftIn(e, fmt.Sprintf("lane-%02d", index), gone, "s-1")
		}
		code, _, errs := rewokenBy(t, e, resumeOf("s-1", "resume"))
		lines := strings.Split(strings.TrimSuffix(errs, "\n"), "\n")
		if code != rewakeExit || len(lines) != rewakeEvents || lines[len(lines)-1] != "- and 6 more: lane status --all lists them" {
			t.Fatalf("%d %q", code, errs)
		}
		for _, line := range lines {
			if len(line)+1 > EventLineMax {
				t.Errorf("%d bytes: %q", len(line)+1, line)
			}
		}
	})
}

// `lane start` run by a Claude Code records a digest of its session, never the id; by anything else, nothing.
func TestAStartRecordsTheDigestOfItsClaudeCodeSession(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		work := e.work()
		for lane, env := range map[string][2]string{"lane-c": {"1", "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0"},
			"lane-n": {"", "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0"}, "lane-x": {"1", "-not an id"}} {
			t.Setenv("CLAUDECODE", env[0])
			t.Setenv(claudeSessionEnv, env[1])
			if code, out, errs := e.run("start", lane, "--kind", "claude", "--cwd", work, "--workspace", "work"); code != 0 {
				t.Fatalf("%s: %d %s %s", lane, code, out, errs)
			}
			record := e.startRecord(lane)
			want := any(nil)
			if lane == "lane-c" {
				want = claudeSessionMark(env[1])
			}
			if got, _ := record.Get(sessionField); got != want || strings.Contains(jsonvalue.Dump(record), env[1]) {
				t.Errorf("%s: %v", lane, record)
			}
		}
	})
}

// Another harness's session below a Claude Code inherits CLAUDECODE and the session id: its lanes are not that session's.
func TestNoSessionIsRecordedForAnotherHarnessBelowAClaudeCode(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv(claudeSessionEnv, "0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv(agyConversation, "")
	if callerSession() == "" {
		t.Fatal("a Claude Code's own command records none")
	}
	for _, name := range []string{"CODEX_THREAD_ID", agyConversation} {
		t.Setenv(name, "thread-1")
		if got := callerSession(); got != "" {
			t.Errorf("%s set: %q", name, got)
		}
		t.Setenv(name, "")
	}
}

// Fail closed: a multiplexer that does not say which panes live, a lane still starting or owner-facing, and a report that
// could not be remembered tell nothing.
func TestAResumeTellsNothingItCannotBeSureOf(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		inClaude(t, e)
		gone := e.fake.AddPane("before", "")
		e.fake.Vanish(gone)
		leftIn(e, "lane-s", gone, "s-1")
		e.updateStart("lane-s", func(data *jsonvalue.Object) { data.Set("starting", true) })
		leftIn(e, "lane-u", gone, "s-1")
		e.updateStart("lane-u", func(data *jsonvalue.Object) { data.Set("reports_to", ReportsToUser) })
		if code, out, errs := rewokenBy(t, e, resumeOf("s-1", "resume")); code != 0 || out != "" || errs != "" {
			t.Errorf("starting or owner-facing: %d %q %q", code, out, errs)
		}
		leftIn(e, "lane-a", gone, "s-1")
		saved := resumedPanes
		t.Cleanup(func() { resumedPanes = saved })
		resumedPanes = func() *LocalPanes { return NewLocalPanes(map[string]map[string]bool{"rex": nil, "herdr": nil}) }
		if code, out, errs := rewokenBy(t, e, resumeOf("s-1", "resume")); code != 0 || out != "" || errs != "" {
			t.Errorf("no answer from the multiplexer: %d %q %q", code, out, errs)
		}
		resumedPanes = saved
		path := rewakeResumedPath(claudeSessionMark("s-1"))
		if exists(path) {
			t.Fatalf("remembered what it did not tell: %s", fileText(path))
		}
		os.MkdirAll(filepath.Join(path, "taken"), 0o755) // it cannot be written
		if code, out, errs := rewokenBy(t, e, resumeOf("s-1", "resume")); code != 0 || out != "" || errs != "" {
			t.Errorf("not remembered: %d %q %q", code, out, errs)
		}
		os.RemoveAll(path)
		if code, _, errs := rewokenBy(t, e, resumeOf("s-1", "resume")); code != rewakeExit ||
			!strings.Contains(errs, "\n- lane-a (from pane ") || strings.Contains(errs, "lane-s") || strings.Contains(errs, "lane-u") {
			t.Errorf("once it can: %d %q", code, errs)
		}
	})
}

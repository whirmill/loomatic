// Package lanesession is the lane session hook (lane_session.py): it records the session a lane's Codex or agy runs
// (docs/loomux.md), run by the harness from its own process in the lane's environment as `mux --as=lane-session
// codex|agy` (the hook payload, JSON, on stdin).
//
// It writes ${XDG_STATE_HOME:-~/.local/state}/lane/<lane>/.meta/session, 0600 (atomic replace):
// {"v": 1, "harness", "session", "cwd", "generation", "pane_id", "at"}, only when LOOMATIC_LANE names a lane whose
// start record here has this generation (LOOMATIC_LANE_GENERATION) and this harness as its kind, the harness is the
// lane's own (not one nested in it: CODEX_THREAD_ID or ANTIGRAVITY_CONVERSATION_ID, when set, is the same session),
// and the session is safe as one argv word. Outside a lane it does nothing; it never fails the harness (exit 0, every
// error silent) and for agy, which expects a JSON object on stdout, it always prints `{}`.
package lanesession

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Entry is the multi-call binary's entry name for the hook.
const Entry = "lane-session"

const version = 1

// fields is harness -> (the payload field naming its session, the variable it passes to the commands it runs).
var fields = map[string][2]string{"codex": {"session_id", "CODEX_THREAD_ID"},
	"agy": {"conversationId", "ANTIGRAVITY_CONVERSATION_ID"}}

var (
	sessionRule = regexp.MustCompile(`^[A-Za-z0-9/~][A-Za-z0-9._:@+=/~-]{0,511}$`) // the engine's SESSION
	laneName    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)                    // the engine's LANE_NAME
)

// Deps are the hook's seams; the zero value is the process's own.
type Deps struct {
	Stdin  io.Reader
	Stdout io.Writer
	Env    shared.Env // nil: the process's
	Now    func() time.Time
}

// laneRecord is the lane's start record on this machine with this generation; nil when there is none.
func laneRecord(lane, generation string, env shared.Env) *jsonvalue.Object {
	data := shared.ReadJSON(shared.LaneFile(lane, ".lane", env))
	if data == nil || !jsonvalue.Eq(data.Value("generation"), generation) {
		return nil
	}
	return data
}

// sessionOf is the session this harness reports, when it is the lane's own harness and a safe argv word.
func sessionOf(harness string, payload any, env shared.Env) string {
	field := fields[harness]
	object, ok := payload.(*jsonvalue.Object)
	if !ok {
		return ""
	}
	if event := object.Value("hook_event_name"); harness == "codex" && event != nil && event != "SessionStart" {
		return ""
	}
	session, ok := object.Value(field[0]).(string)
	if !ok || !sessionRule.MatchString(session) {
		return ""
	}
	if parent := env.Get(field[1]); parent != "" && parent != session {
		return "" // a harness nested in the lane (started from its tool shell): never the lane's session
	}
	return session
}

// record writes the lane's session file; the path written, "" when nothing was.
func record(harness, raw string, env shared.Env, now time.Time) (string, error) {
	lane, generation := env.Get("LOOMATIC_LANE"), env.Get("LOOMATIC_LANE_GENERATION")
	if !laneName.MatchString(lane) || generation == "" {
		return "", nil
	}
	var payload any
	if pyStrip(raw) != "" {
		var err error
		if payload, err = jsonvalue.DecodeString(raw); err != nil {
			return "", nil
		}
	}
	session := sessionOf(harness, payload, env)
	if session == "" {
		return "", nil
	}
	data := laneRecord(lane, generation, env)
	if data == nil || !jsonvalue.Eq(data.Value("kind"), harness) {
		return "", nil
	}
	cwd, _ := payload.(*jsonvalue.Object).Value("cwd").(string)
	if cwd == "" {
		var err error
		if cwd, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	path := shared.LaneFile(lane, ".session", env)
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return "", err
	}
	entry := jsonvalue.NewObject().Set("v", version).Set("harness", harness).Set("session", session).Set("cwd", cwd).
		Set("generation", generation).Set("pane_id", data.Value("pane_id")).
		Set("at", float64(now.UnixNano())/1e9)
	return path, shared.WritePrivate(path, []byte(jsonvalue.Dump(entry)), true)
}

// Main is lane_session.py's main: argv is the harness alone (codex or agy); anything else records nothing.
func Main(argv []string, d Deps) int {
	harness := ""
	if len(argv) == 1 {
		if _, ok := fields[argv[0]]; ok {
			harness = argv[0]
		}
	}
	stdin, stdout := d.Stdin, d.Stdout
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	defer func() {
		recover() // a hook never fails its harness
		if harness == "agy" {
			fmt.Fprintln(stdout, "{}")
		}
	}()
	raw, err := io.ReadAll(stdin)
	if err == nil && harness != "" {
		record(harness, string(raw), d.Env, now())
	}
	return 0
}

// pyStrip is str.strip().
func pyStrip(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) })
}

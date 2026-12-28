package lane

// #601: a Claude Code session resumed in another pane than the one it started its lanes from. Those lanes stay bound to
// that pane (their records' coordinator), so nothing follows them from the new one: the SessionStart hook of the resume says
// so once, and adopts nothing (a pane's lanes are never moved by a guess).
//
//   - The same session is the same Claude Code session id: `lane start` records a digest of CLAUDE_CODE_SESSION_ID, which
//     Claude Code gives the commands it runs, as the start record's coordinator_session; the hook matches the session_id of
//     its SessionStart payload (`claude --resume` keeps the id, `--fork-session` makes a new one: another session).
//   - Only lanes of this machine whose coordinator pane is gone, as the multiplexer lists its panes now: a pane that lives
//     (the session may still run there) or one that cannot be told is left alone. A lane recorded before the change has no
//     mark, so it is never reported.
//   - Once per lane: what was told is kept per session (rewakeResumedPath), before it is written.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	// claudeSessionEnv names, in the environment of what Claude Code runs, its session's id.
	claudeSessionEnv = "CLAUDE_CODE_SESSION_ID"
	// sessionField is where a start record keeps the mark of the harness session that started the lane.
	sessionField = "coordinator_session"
)

// harnessSessionID is what a session's id may be: a Claude Code session id is a UUID.
var harnessSessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// claudeSessionMark is a Claude Code session's mark as a start record keeps it: a digest of its id, never the id; "" for an id
// that is none.
func claudeSessionMark(id string) string {
	if !harnessSessionID.MatchString(id) {
		return ""
	}
	return "claude-" + shortDigest("claude session", id)
}

// callerSession is the mark of the Claude Code session that runs this command ("" for none): what `lane start` records.
// Another harness's session started below a Claude Code inherits its variables, so one that names itself is none
// (rewakeHooked's rule).
func callerSession() string {
	if os.Getenv("CLAUDECODE") != "1" || os.Getenv("CODEX_THREAD_ID") != "" || os.Getenv(agyConversation) != "" {
		return ""
	}
	return claudeSessionMark(os.Getenv(claudeSessionEnv))
}

// sessionStart is what a SessionStart hook payload says of its session.
type sessionStart struct {
	Event   string `json:"hook_event_name"`
	Source  string `json:"source"`
	Session string `json:"session_id"`
}

// rewakeResumedPath is where what was told of a session's lanes left in a gone pane is kept (a dot name, never a lane's).
func rewakeResumedPath(session string) string {
	return filepath.Join(StateDir(), ".rewake-resumed-"+guardSafe(session))
}

// resumedPanes is what tells which panes of this machine live (a seam).
var resumedPanes = func() *LocalPanes { return NewLocalPanes(nil) }

// leftLane is a lane that a session left bound to a pane that is gone.
type leftLane struct{ lane, pane, key string }

// leftBehind are the lanes of this machine that session started from a pane other than who's, now gone.
func leftBehind(session, who string) []leftLane {
	here := resumedPanes()
	var found []leftLane
	for _, pair := range LaneRecords(".lane") {
		record := pair.Record
		coordinator, _ := record.Value("coordinator").(string)
		if record.Str(sessionField) != session || coordinator == "" || coordinator == who || record.Truthy("machine") ||
			record.Truthy("coordinator_machine") || record.Truthy("starting") || OwnerFacing(record) {
			continue
		}
		if alive := here.Alive(coordinator); alive == nil || *alive {
			continue // a pane that lives, or that its multiplexer does not list: another session may be there
		}
		found = append(found, leftLane{pair.Lane, coordinator, pair.Lane + " " + generationOf(record)})
	}
	return found
}

// resumedAway tells a session resumed in pane who, which owns no lane, of the lanes it started from a pane that is gone:
// rewakeExit once per lane, with their names and the commands that work by name; 0, silent, for anything else, a failure
// included. data is the hook's payload: only a SessionStart of a resume is one.
func resumedAway(who string, data []byte) int {
	var start sessionStart
	if json.Unmarshal(data, &start) != nil || start.Event != "SessionStart" || start.Source != "resume" {
		return 0
	}
	session := claudeSessionMark(start.Session)
	if session == "" || len(MineLanes([]string{who})) > 0 {
		return 0
	}
	found := leftBehind(session, who)
	path := rewakeResumedPath(session)
	before, kept := readJSON(path).Object("told"), jsonvalue.NewObject()
	var news []leftLane
	for _, item := range found {
		if at := numberOf(before.Value(item.key)); at != nil {
			kept.Set(item.key, *at) // a lane closed since is forgotten with it
			continue
		}
		kept.Set(item.key, now())
		news = append(news, item)
	}
	if len(news) == 0 {
		return 0
	}
	if shared.WritePrivate(path, []byte(jsonvalue.Dump(jsonvalue.NewObject("told", kept))), false) != nil {
		return 0 // what could not be remembered would wake every resume
	}
	return writeResumed(rewakeOut(), who, news)
}

// writeResumed writes the lines of news, at most rewakeEvents of at most EventLineMax bytes: rewakeExit once written.
func writeResumed(out io.Writer, who string, news []leftLane) int {
	lines := []string{fmt.Sprintf("[lane listener] This session was resumed in pane %s, but it started lanes from another pane, "+
		"now gone (written by a program, not by the user). They stay bound to that pane: nothing follows them here, and "+
		"none was adopted. Each works by its name:", who)}
	shown := news
	if len(news) > rewakeEvents-1 {
		shown = news[:rewakeEvents-2]
	}
	for _, item := range shown {
		lines = append(lines, fmt.Sprintf("- %s (from pane %s): %s result %s reads its result, %s read %s its screen, %s "+
			"close %s closes it", item.lane, item.pane, Tool, item.lane, Tool, item.lane, Tool, item.lane))
	}
	if left := len(news) - len(shown); left > 0 {
		lines = append(lines, fmt.Sprintf("- and %d more: %s status --all lists them", left, Tool))
	}
	var text strings.Builder
	for _, line := range lines {
		text.WriteString(cutBytes(oneLine(line), EventLineMax-1) + "\n")
	}
	if _, err := io.WriteString(out, text.String()); err != nil {
		return 0
	}
	return rewakeExit
}

// cutBytes is text in at most n bytes, never cut through a character.
func cutBytes(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

package lane

// A harness session a lane resumes (`lane start --resume SESSION`): the per-kind resume arguments (sessions.py).

import (
	"fmt"
	"regexp"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// ResumeArgs is how each harness resumes one session, by ID.
var ResumeArgs = map[string][]string{"claude": {"--resume"}, "codex": {"resume"}, "pi": {"--session"},
	"agy": {"--conversation"}}

var sessionRef = regexp.MustCompile(`^[A-Za-z0-9/~][A-Za-z0-9._:@+=/~-]{0,511}$`)

// ValidSession is a session reference safe as one argv word.
func ValidSession(session any) bool {
	text, ok := session.(string)
	return ok && sessionRef.MatchString(text)
}

// HookSessionOf is the session in a lane session hook's <lane>/.meta/session when it is of this lane's start and a
// safe argv word; "" otherwise.
func HookSessionOf(data any, record *jsonvalue.Object) string {
	object, ok := data.(*jsonvalue.Object)
	if !ok || !jsonvalue.Eq(object.Value("generation"), record.Value("generation")) ||
		!jsonvalue.Eq(object.Value("harness"), record.Value("kind")) || !ValidSession(object.Value("session")) {
		return ""
	}
	return object.Value("session").(string)
}

// ResumeArgv is the harness arguments that resume session.
func ResumeArgv(kind, session string) ([]string, error) {
	args, ok := ResumeArgs[kind]
	if !ok {
		return nil, fmt.Errorf("no resume arguments for %s", jsonvalue.Quote(kind))
	}
	if !ValidSession(session) {
		return nil, fmt.Errorf("not a session reference")
	}
	return append(append([]string{}, args...), session), nil
}

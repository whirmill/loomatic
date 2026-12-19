package notify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

var (
	control   = regexp.MustCompile("[\x00-\x08\x0b-\x1f\x7f\u0080-\u009f]")
	tail      = regexp.MustCompile(`[` + pySpace + `*_` + "`" + `)\]"'>.:]*$`)
	paragraph = regexp.MustCompile(`\n[` + pySpace + `]*\n`)
)

// pySpace is the members of Python's \s for a str pattern (str.isspace's characters), for a character class: Go's
// \s is ASCII only and has no \v.
const pySpace = `\t\n\v\f\r\x{1c}-\x{1f} \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// isPySpace is str.isspace for one character.
func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// strip is str.strip(); rstrip str.rstrip().
func strip(text string) string  { return strings.TrimFunc(text, isPySpace) }
func rstrip(text string) string { return strings.TrimRightFunc(text, isPySpace) }

// text is str(value or "").
func text(value any) string {
	if !jsonvalue.Truthy(value) {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return jsonvalue.Str(value)
}

func clean(value any, limit int) string {
	cleaned := strip(control.ReplaceAllString(text(value), " "))
	runes := []rune(cleaned)
	if len(runes) <= limit {
		return cleaned
	}
	return rstrip(string(runes[:limit-1])) + "…"
}

func bounded(lines []string, limit int) string {
	joined := strip(strings.Join(lines, "\n"))
	runes := []rune(joined)
	if len(runes) <= limit {
		return joined
	}
	return rstrip(string(runes[:limit-1])) + "…"
}

// pick is the first of names among mapping's keys, matched without case.
func pick(mapping *jsonvalue.Object, names ...string) any {
	folded := map[string]any{}
	for _, key := range mapping.Keys() {
		folded[strings.ToLower(key)] = mapping.Value(key)
	}
	for _, name := range names {
		if value, ok := folded[strings.ToLower(name)]; ok {
			return value
		}
	}
	return nil
}

func optionText(option any) string {
	if object, ok := option.(*jsonvalue.Object); ok {
		return clean(pick(object, "label", "text", "title", "value"), maxLine)
	}
	return clean(option, maxLine)
}

// questionsText is the question(s) and their options of a question tool's arguments; "" when none is found.
func questionsText(arguments any) string {
	object, ok := arguments.(*jsonvalue.Object)
	if !ok {
		return ""
	}
	entries, ok := pick(object, "questions").([]any)
	if !ok {
		entries = nil
		if jsonvalue.Truthy(pick(object, "question")) {
			entries = []any{object}
		}
	}
	var lines []string
	for _, entry := range entries[:min(4, len(entries))] {
		item, ok := entry.(*jsonvalue.Object)
		if !ok {
			if s, ok := entry.(string); ok && strip(s) != "" {
				lines = append(lines, "", clean(s, maxLine))
			}
			continue
		}
		question := clean(pick(item, "question", "text", "prompt"), maxLine)
		header := clean(pick(item, "header"), 40)
		if question == "" {
			continue
		}
		if header != "" {
			question = "[" + header + "] " + question
		}
		lines = append(lines, "", question)
		if options, ok := pick(item, "options").([]any); ok {
			index := 0
			for _, option := range options[:min(6, len(options))] {
				index++
				if label := optionText(option); label != "" {
					lines = append(lines, fmt.Sprintf("  %d. %s", index, label))
				}
			}
		}
	}
	return bounded(lines, maxBody)
}

// endsOnQuestion is the last paragraph of an assistant message when it ends on a question, else "".
func endsOnQuestion(message string) string {
	var paragraphs []string
	for _, part := range paragraph.Split(strip(message), -1) {
		if strip(part) != "" {
			paragraphs = append(paragraphs, strip(part))
		}
	}
	if len(paragraphs) == 0 {
		return ""
	}
	last := paragraphs[len(paragraphs)-1]
	lines := shared.SplitLines(last)
	if !strings.HasSuffix(tail.ReplaceAllString(lines[len(lines)-1], ""), "?") {
		return ""
	}
	for index, line := range lines {
		lines[index] = clean(line, maxBody)
	}
	return bounded(lines, maxBody)
}

// ask is what a hook found: the harness, the question and where the session runs.
type ask struct {
	harness, body, cwd, kind string
}

// extract is the question in a harness payload; nil when the event is not one to forward.
func extract(harness string, payload any) *ask {
	object, ok := payload.(*jsonvalue.Object)
	if !ok {
		return nil
	}
	cwd := text(object.Value("cwd"))
	switch harness {
	case "claude":
		event := object.Value("hook_event_name")
		if event == "PreToolUse" && object.Value("tool_name") == "AskUserQuestion" {
			body := questionsText(object.Value("tool_input"))
			if body == "" {
				body = "Claude Code asks you a question."
			}
			return &ask{harness, body, cwd, "question"}
		}
		if event == "Notification" {
			kind, hasKind := object.Value("notification_type"), object.Has("notification_type") &&
				object.Value("notification_type") != nil
			message := clean(object.Value("message"), maxLine)
			if kind == "permission_prompt" || (!hasKind && strings.Contains(strings.ToLower(message), "permission")) {
				if message == "" {
					message = "Claude Code needs your permission."
				}
				return &ask{harness, message, cwd, "permission"}
			}
		}
		return nil
	case "codex":
		if kind := object.Value("type"); kind != nil && kind != "agent-turn-complete" {
			return nil
		}
		message := object.Value("last-assistant-message")
		if !jsonvalue.Truthy(message) {
			message = object.Value("last_assistant_message")
		}
		body := ""
		if s, ok := message.(string); ok {
			body = endsOnQuestion(s)
		}
		if body == "" {
			return nil
		}
		return &ask{harness, body, cwd, "question"}
	case "pi":
		arguments := any(object)
		if input, ok := object.Value("input").(*jsonvalue.Object); ok {
			arguments = input
		}
		body := questionsText(arguments)
		if body == "" {
			body = "Pi asks you a question."
		}
		return &ask{harness, body, cwd, "question"}
	case "agy":
		call, ok := object.Value("toolCall").(*jsonvalue.Object)
		if !ok {
			call = jsonvalue.NewObject()
		}
		name := text(call.Value("name"))
		lowered := strings.ToLower(name)
		if name != "" && !strings.Contains(lowered, "question") && !strings.Contains(lowered, "ask") {
			return nil
		}
		if cwd == "" {
			if paths, ok := object.Value("workspacePaths").([]any); ok && len(paths) > 0 {
				cwd = jsonvalue.Str(paths[0])
			}
		}
		arguments := call.Value("args")
		if s, ok := arguments.(string); ok {
			if decoded, err := jsonvalue.DecodeString(s); err == nil {
				arguments = decoded
			}
		}
		body := questionsText(arguments)
		if body == "" {
			body = "Antigravity asks you a question."
		}
		return &ask{harness, body, cwd, "question"}
	}
	return nil
}

// projectOf is the Git checkout's directory name (a worktree's own), else the directory's.
func projectOf(cwd string) string {
	if cwd == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(rexTimeoutS*float64(time.Second)))
	defer cancel()
	command := exec.CommandContext(ctx, "git", "-C", cwd, "rev-parse", "--show-toplevel")
	if out, err := command.Output(); err == nil && strip(string(out)) != "" {
		return pathName(strip(string(out)))
	}
	return pathName(cwd)
}

// pathName is pathlib's Path(path).name: the last component, "" for a root or ".".
func pathName(path string) string {
	name := filepath.Base(path)
	if name == "/" || name == "." {
		return ""
	}
	return name
}

// newProvider is provider.New (a test's fake stands in for it).
var newProvider = provider.New

// whereOf is (session or workspace label, block or pane label) of a terminal through its provider's Describe.
func whereOf(name, handle string) (session, label string) {
	defer func() {
		if recover() != nil {
			session, label = "", ""
		}
	}()
	session, label = newProvider(name, "loomux-notify").Describe(handle)
	return clean(session, 60), clean(label, 60)
}

type message struct {
	title, body string
	tags        []string
	priority    int64
}

func hostname() string {
	name, _ := os.Hostname()
	return strings.SplitN(name, ".", 2)[0]
}

// compose is a message: the title the harness and project, the body where it runs then the question.
func compose(harnessLabel, project, body, block, kind string, where *[2]string, herdrPane string) message {
	host := hostname()
	terminal, handle := "Rex", block
	if herdrPane != "" {
		terminal, handle = "Herdr", herdrPane
	}
	session, label := "", ""
	switch {
	case where != nil:
		session, label = where[0], where[1]
	case handle != "":
		backend := "rex"
		if herdrPane != "" {
			backend = "herdr"
		}
		session, label = whereOf(backend, handle)
	}
	var place string
	switch {
	case session != "" || label != "":
		var parts []string
		for _, part := range []string{session, label} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		place = fmt.Sprintf("%s %s on %s", terminal, strings.Join(parts, " / "), host)
	case handle != "":
		place = fmt.Sprintf("%s %s on %s", terminal, handle, host)
	default:
		place = "on " + host
	}
	verb := "asks"
	switch kind {
	case "permission":
		verb = "needs your permission"
	case "waiting":
		verb = "is waiting for you"
	}
	in := ""
	if project != "" {
		in = " in " + project
	}
	lines := []string{place}
	if body != "" {
		lines = append(lines, "", body)
	}
	tags := []string{"question"}
	if kind == "waiting" {
		tags = []string{"hourglass"}
	}
	return message{title: clean(fmt.Sprintf("%s root%s %s", harnessLabel, in, verb), maxTitle),
		body: bounded(lines, maxBody), tags: tags}
}

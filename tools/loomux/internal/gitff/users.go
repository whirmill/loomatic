package gitff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// laneDirName is mux_shared.LANE_DIR_NAME: a lane directory's name.
var laneDirName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// rexDown is Rex not answering; the text says how.
type rexDown struct{ why string }

func (r *rexDown) Error() string { return r.why }

// rexCLI is the Rex CLI: the home's ~/.local/bin/rex shim, else $REX_BIN_DIR/rex; "" when neither is executable.
func rexCLI() string {
	candidates := []string{filepath.Join(home(), ".local/bin/rex")}
	if dir := os.Getenv("REX_BIN_DIR"); dir != "" {
		candidates = append(candidates, filepath.Join(dir, "rex"))
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && canExecute(path) {
			return path
		}
	}
	return ""
}

func canExecute(path string) bool { return syscall.Access(path, 1) == nil } // os.access(path, os.X_OK)

// bounded runs argv (stdin /dev/null, the process environment) killed after timeout seconds; expired true then.
func bounded(argv []string, timeout float64) (result, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout*float64(time.Second)))
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return result{}, true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return result{exit.ExitCode(), stdout.String(), stderr.String()}, false, nil
	}
	if err != nil {
		return result{}, false, err
	}
	return result{0, stdout.String(), stderr.String()}, false, nil
}

// rexJSON is (exit status, parsed stdout) of one `rex --autostart=false ...` call: it never starts a server.
func (r *run) rexJSON(tool string, args ...string) (int, any, error) {
	timeout, err := r.left(rexS)
	if err != nil {
		return 0, nil, &rexDown{fmt.Sprintf("rex %s %s: %s", args[0], args[1], err)}
	}
	done, expired, err := bounded(append([]string{tool, "--autostart=false"}, args...), timeout)
	if expired {
		return 0, nil, &rexDown{fmt.Sprintf("rex %s %s timed out", args[0], args[1])}
	}
	if err != nil {
		return 0, nil, &rexDown{fmt.Sprintf("rex %s %s: %s", args[0], args[1], shared.OSErrorText(err))}
	}
	if done.code == rexUnreachable {
		return 0, nil, &rexDown{"the Rex server could not be reached"}
	}
	if done.code != 0 {
		return done.code, nil, nil
	}
	value, err := jsonvalue.DecodeString(done.stdout)
	if err != nil {
		return 0, nil, nil
	}
	return 0, value, nil
}

// rexPath is the local path in a terminal's pwd result ({"pwd": a file:// URL (OSC 7) or a plain path, ...}, or a
// bare string); "" when the terminal has not reported one.
func rexPath(value any) string {
	if object, ok := value.(*jsonvalue.Object); ok {
		value = nil
		for _, key := range []string{"pwd", "cwd", "url", "path"} {
			if text, ok := object.Value(key).(string); ok {
				value = text
				break
			}
		}
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return ""
	}
	if strings.HasPrefix(text, "file:") {
		return unquote(urlPath(text)) // the host part is not checked: holding is the safe side
	}
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "~") {
		return text
	}
	return ""
}

// block is a live Rex terminal block: its id, label and working directory ("" before its terminal reported one).
type block struct{ id, label, path string }

// rexBlocks is every live Rex terminal block, and why Rex stopped answering ("" when it did not): the blocks read
// before that still count. A rexDown when the session listing itself fails.
func (r *run) rexBlocks(tool string) ([]block, string, error) {
	status, listing, err := r.rexJSON(tool, "ls", "--json")
	if err != nil {
		return nil, "", err
	}
	if status == noRex {
		return nil, "", nil
	}
	var sessions []any
	listed := false
	if object, ok := listing.(*jsonvalue.Object); ok {
		sessions, listed = object.Value("sessions").([]any)
	}
	if status != 0 || !listed {
		why := "output unreadable"
		if status != 0 {
			why = fmt.Sprintf("exit %d", status)
		}
		return nil, "", &rexDown{"rex ls " + why}
	}
	var found []block
	for _, session := range sessions {
		sid := ""
		if object, ok := session.(*jsonvalue.Object); ok {
			sid, _ = object.Value("session_id").(string)
		}
		if sid == "" {
			continue
		}
		status, blocks, err := r.rexJSON(tool, "block", "ls", "-s", sid, "--json", "--short=false")
		if err != nil {
			return found, err.Error(), nil
		}
		if status == 3 {
			continue // the session closed meanwhile
		}
		rows, ok := blocks.([]any)
		if object, isObject := blocks.(*jsonvalue.Object); isObject {
			rows, ok = object.Value("blocks").([]any)
		}
		if status != 0 || !ok {
			why := "output unreadable"
			if status != 0 {
				why = fmt.Sprintf("exit %d", status)
			}
			return found, "rex block ls " + why, nil
		}
		for _, item := range rows {
			row, ok := item.(*jsonvalue.Object)
			if !ok {
				continue
			}
			id, ok := or(row.Value("block_id"), row.Value("id")).(string)
			if !ok || id == "" {
				continue
			}
			if creator := row.Value("creator_name"); creator != nil && creator != terminal {
				continue // only terminal blocks have a working directory
			}
			status, pwd, err := r.rexJSON(tool, "block", "call", "-b", id, "pwd")
			if err != nil {
				return found, err.Error(), nil
			}
			if status != 0 {
				continue // closed meanwhile (exit 3), or no answer for this block
			}
			found = append(found, block{id, jsonvalue.Str(or(row.Value("label"), "")), rexPath(pwd)})
		}
	}
	return found, "", nil
}

// or is Python's `a or b`.
func or(a, b any) any {
	if jsonvalue.Truthy(a) {
		return a
	}
	return b
}

// users is who else uses a checkout: live lane records (Herdr's and Rex's), herdr-service and Rex loomux-service
// records, Herdr panes and Rex blocks, never the caller. A record is live while its pane or block is, or while its
// backend does not answer. note is why Rex blocks were not counted, once the run asked Rex and it did not answer.
type users struct {
	run         *run
	panesAsked  bool
	panes       []*jsonvalue.Object // nil with panesDown: Herdr did not answer
	panesDown   bool
	blocksAsked bool
	blocks      []block
	note        string
}

// rexBlocks is Rex's blocks with their directories, asked once a run; none without Rex or when it did not answer.
func (u *users) rexBlocks() []block {
	if !u.blocksAsked {
		u.blocksAsked = true
		down := ""
		if tool := rexCLI(); tool != "" {
			var err error
			u.blocks, down, err = u.run.rexBlocks(tool)
			if err != nil {
				u.blocks, down = nil, err.Error()
			}
		}
		if down != "" {
			u.note = fmt.Sprintf("Rex did not answer (%s), its blocks not counted", down)
		}
	}
	return u.blocks
}

// rexHolds is whether a Rex lane or service record's block holds its checkout: held false when it does not (the
// caller's own block, or a block Rex answered without); note "" for a live block, " (Rex did not answer)" when Rex
// did not answer about it (holding is the safe side).
func (u *users) rexHolds(id any, ownBlock string) (string, bool) {
	bare := strings.TrimPrefix(jsonvalue.Str(or(id, "")), "block:")
	if ownBlock != "" && bare == ownBlock {
		return "", false
	}
	if bare != "" {
		for _, b := range u.rexBlocks() {
			if strings.TrimPrefix(b.id, "block:") == bare {
				return "", true
			}
		}
	}
	if u.note != "" {
		return " (Rex did not answer)", true
	}
	return "", false
}

// herdrPanes is Herdr's panes here; none without Herdr or a running server; down when it did not answer.
func (u *users) herdrPanes() ([]*jsonvalue.Object, bool) {
	if !u.panesAsked {
		u.panesAsked = true
		u.panes, u.panesDown = u.listPanes()
	}
	return u.panes, u.panesDown
}

func (u *users) listPanes() ([]*jsonvalue.Object, bool) {
	tool := shared.LookPath("herdr")
	if tool == "" {
		return nil, false
	}
	timeout, err := u.run.left(10)
	if err != nil {
		return nil, true
	}
	done, expired, err := bounded([]string{tool, "pane", "list"}, timeout)
	if expired || err != nil {
		return nil, true
	}
	raw := done.stdout
	if raw == "" {
		raw = done.stderr
	}
	if raw == "" {
		raw = "{}"
	}
	value, err := jsonvalue.DecodeString(raw)
	if err != nil {
		return nil, true
	}
	payload, ok := value.(*jsonvalue.Object)
	if !ok {
		panic(crash{"AttributeError"}) // payload.get on a JSON that is not an object: Python's traceback
	}
	failure, ok := or(payload.Value("error"), jsonvalue.NewObject()).(*jsonvalue.Object)
	if !ok {
		panic(crash{"AttributeError"}) // .get on an error that is not an object
	}
	if failure.Value("code") == "server_not_running" {
		return nil, false
	}
	found, ok := payload.Value("result").(*jsonvalue.Object)
	if done.code != 0 || !ok {
		return nil, true
	}
	var rows []*jsonvalue.Object
	list, _ := or(found.Value("panes"), []any{}).([]any)
	for _, item := range list {
		if row, ok := item.(*jsonvalue.Object); ok {
			rows = append(rows, row)
		}
	}
	return rows, false
}

// crash is malformed data the Python does not catch (exit 1, one line instead of its traceback).
type crash struct{ name string }

// contains is `value in values` with Python's equality.
func contains(values []any, value any) bool {
	for _, item := range values {
		if jsonvalue.Eq(item, value) {
			return true
		}
	}
	return false
}

// recordFolder is one kind of record: lane start records in their lane directories (<name>/.meta/lane.json; a flat
// record of the previous layout is never read), a service's <name>.json; label is how its pane is labeled.
type recordFolder struct{ kind, folder, pattern, label string }

var recordFolders = []recordFolder{{"lane", "lane", "*/.meta/lane.json", "%s"},
	{"service", "herdr-service", "*.json", "svc-%s"}, {"service", "loomux-service/rex", "*.json", ""}}

// of is who uses the checkout at top (a realpath), never the caller (its pane ownPane, its $REX_BLOCK).
func (u *users) of(top, ownPane string) []string {
	panes, down := u.herdrPanes()
	var liveIDs, labels []any
	for _, row := range panes {
		liveIDs = append(liveIDs, row.Value("pane_id"))
		labels = append(labels, row.Value("label"))
	}
	ownBlock := strings.TrimPrefix(os.Getenv("REX_BLOCK"), "block:")
	var who []string
	var named []any
	// Mirrors of the lane engine's lane_records and the services' record directories: this tool is installed on its
	// own (git component); the suite keeps them equal.
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home(), ".local/state")
	}
	for _, kind := range recordFolders {
		// the former mux-service/rex beside loomux-service/rex (#310), one record per name
		records := shared.StateGlob(shared.StateDirs(state, strings.Split(kind.folder, "/")...), kind.pattern)
		for _, record := range records {
			stem := strings.TrimSuffix(filepath.Base(record), ".json")
			if kind.kind == "lane" {
				stem = filepath.Base(filepath.Dir(filepath.Dir(record)))
				if !laneDirName.MatchString(stem) {
					continue // not a lane's directory (a bare pane's .pane/, any other name)
				}
			}
			raw, err := os.ReadFile(record)
			if err != nil || !utf8.Valid(raw) {
				continue
			}
			value, err := jsonvalue.DecodeString(string(raw))
			if err != nil {
				continue
			}
			data, ok := value.(*jsonvalue.Object)
			if !ok || (jsonvalue.Truthy(data.Value("machine")) && kind.kind == "lane") {
				continue // a remote lane's cwd is a path on its own machine
			}
			if stopped := data.Value("stopped_at"); kind.kind == "service" && isNumber(stopped) {
				if number, _ := jsonvalue.Float(stopped); number > 0 {
					continue // only a saved launch spec; any actual pane is checked independently below
				}
			}
			if !inside(data.Value("cwd"), top) {
				continue
			}
			if kind.folder == "loomux-service/rex" || (kind.kind == "lane" && data.Value("backend") == "rex") {
				id := data.Value("pane_id")
				if kind.kind == "service" {
					id = data.Value("block_id")
				}
				if note, held := u.rexHolds(id, ownBlock); held {
					who = append(who, kind.kind+" "+stem+note)
					named = append(named, strings.TrimPrefix(jsonvalue.Str(or(id, "")), "block:"))
				}
				continue
			}
			pane := data.Value("pane_id")
			if ownPane != "" && jsonvalue.Eq(pane, ownPane) {
				continue // the caller itself
			}
			if !down && !contains(liveIDs, pane) && !contains(labels, fmt.Sprintf(kind.label, stem)) {
				continue // a record its pane outlived
			}
			entry := kind.kind + " " + stem
			if down {
				entry += " (Herdr did not answer)"
			}
			who = append(who, entry)
			named = append(named, pane)
		}
	}
	for _, row := range panes {
		pane := row.Value("pane_id")
		if contains(named, pane) || (ownPane != "" && jsonvalue.Eq(pane, ownPane)) {
			continue
		}
		if inside(row.Value("cwd"), top) || inside(row.Value("foreground_cwd"), top) {
			entry := "pane " + jsonvalue.Str(pane)
			if label := row.Value("label"); jsonvalue.Truthy(label) {
				entry += " (" + jsonvalue.Str(label) + ")"
			}
			who = append(who, entry)
		}
	}
	for _, b := range u.rexBlocks() {
		bare := strings.TrimPrefix(b.id, "block:")
		if (ownBlock != "" && bare == ownBlock) || contains(named, bare) {
			continue // the caller itself, or a block its record already named
		}
		if inside(b.path, top) {
			entry := "rex block " + b.id
			if b.label != "" {
				entry += " (" + b.label + ")"
			}
			who = append(who, entry)
		}
	}
	return who
}

// isNumber is type(value) in (int, float): a JSON number, never a bool.
func isNumber(value any) bool {
	_, ok := value.(jsonvalue.Number)
	return ok
}

// globEscape escapes glob's special characters in a literal directory.
func globEscape(path string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(path)
}

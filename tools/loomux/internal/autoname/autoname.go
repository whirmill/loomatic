// Package autoname is the autoname Herdr plugin (herdr-plugins/autoname/autoname.py): on pane.agent_status_changed
// (the event in HERDR_PLUGIN_EVENT_JSON) it names an agent's unnamed pane, and its numbered tab, after its task: the
// task branch slug when the pane's cwd is a worktree on a branch other than the default one, else a slug of the
// session title the agent sets. A name someone else set is never touched: only a label this plugin wrote itself,
// recorded in HERDR_PLUGIN_STATE_DIR, may be updated. Silent on any failure. Run as `mux --as=herdr-autoname`.
package autoname

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Entry is the multi-call binary's entry name for the plugin's hook.
const Entry = "herdr-autoname"

const maxName = 32 // Herdr's agent-name limit, also used for labels

var (
	// generic is the titles that name only the harness (the four Loomatic harnesses, Antigravity under its CLI names
	// too) or a shell.
	generic = map[string]bool{"claude": true, "claude code": true, "codex": true, "pi": true, "agy": true,
		"antigravity": true, "antigravity-cli": true, "antigravity_cli": true, "antigravity cli": true, "zsh": true,
		"bash": true, "sh": true, "fish": true, "shell": true}
	defaultBranches = map[string]bool{"main": true, "master": true, "trunk": true, "develop": true}
	word            = regexp.MustCompile(`[a-z0-9]+`)
	danglingShort   = regexp.MustCompile(`(-[a-z0-9]{1,2})+$`)
	slugRule        = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	unsafeRecord    = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

// Deps are the plugin's seams; the zero value is the process's own.
type Deps struct {
	Env    shared.Env // nil: the process's
	Stderr io.Writer
}

// stop is a failure the Python catches in main (OSError, ValueError, KeyError, TimeoutExpired): exit 0, silent.
var stop = errors.New("autoname: stop")

// crash is one the Python does not catch (a malformed event or answer: AttributeError, TypeError): exit 1.
type crash struct{ name string }

var (
	foldOnce sync.Once
	folds    map[rune]string
)

// fold is unicodedata.normalize("NFKD", text).encode("ascii", "ignore").decode(), as the slug reads it: a
// character's NFKD ASCII is the table's (fold_table.go; any ASCII but a letter or digit is _, a separator as the
// original's is), another non-ASCII character is dropped.
func fold(text string) string {
	foldOnce.Do(func() {
		folds = map[rune]string{}
		for _, line := range strings.Split(foldTable, "\n") {
			var code rune
			var ascii string
			if _, err := fmt.Sscanf(line, "%x %s", &code, &ascii); err == nil {
				folds[code] = ascii
			}
		}
	})
	var out strings.Builder
	for _, r := range text {
		if r < 0x80 {
			out.WriteRune(r)
		} else {
			out.WriteString(folds[r])
		}
	}
	return out.String()
}

// slug is a pane name from text: its ASCII words, lower case, joined by - within maxName; a short dangling word cut.
func slug(text string) string {
	words := word.FindAllString(strings.ToLower(fold(text)), -1)
	name := ""
	for _, w := range words {
		candidate := w
		if name != "" {
			candidate = name + "-" + w
		}
		if len(candidate) > maxName {
			break
		}
		name = candidate
	}
	if len(words) > strings.Count(name, "-")+1 { // cut short: drop a dangling short word
		name = danglingShort.ReplaceAllString(name, "")
	}
	if !slugRule.MatchString(name) {
		return ""
	}
	return name
}

type plugin struct {
	env shared.Env
}

func (p plugin) run(timeout time.Duration, argv ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	found := shared.Command(argv, p.env.Entries())
	if found.Err != nil {
		return "", 0, stop // OSError: no such program
	}
	command := exec.CommandContext(ctx, found.Path, argv[1:]...)
	command.Env = p.env.Entries()
	out, err := command.Output()
	if ctx.Err() != nil {
		return "", 0, stop // TimeoutExpired
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode(), nil
	}
	if err != nil {
		return "", 0, stop // OSError
	}
	return string(out), 0, nil
}

// herdr is a Herdr call's result object (empty when it failed or has none); stop when it cannot run, times out or
// prints what is not JSON.
func (p plugin) herdr(args ...any) (*jsonvalue.Object, error) {
	binary := p.env.Get("HERDR_BIN_PATH")
	if binary == "" {
		binary = "herdr"
	}
	argv := []string{binary}
	for _, arg := range args {
		text, ok := arg.(string)
		if !ok { // subprocess refuses a non-str argument (TypeError)
			return nil, crash{"TypeError"}
		}
		argv = append(argv, text)
	}
	out, code, err := p.run(10*time.Second, argv...)
	if err != nil {
		return nil, err
	}
	if code != 0 || strings.TrimSpace(out) == "" {
		return jsonvalue.NewObject(), nil
	}
	value, err := jsonvalue.DecodeString(out)
	if err != nil {
		return nil, stop
	}
	if object, ok := value.(*jsonvalue.Object); ok {
		if found, ok := object.Value("result").(*jsonvalue.Object); ok {
			return found, nil
		}
	}
	return jsonvalue.NewObject(), nil
}

func (p plugin) branchName(cwd string) string {
	out, _, err := p.run(5*time.Second, "git", "-C", cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch := strings.TrimSpace(out)
	if err != nil || branch == "" || defaultBranches[branch] {
		return ""
	}
	return slug(strings.ReplaceAll(branch, "/", " "))
}

func titleName(title, cwd string) string {
	title, _, _ = strings.Cut(title, " | ") // Codex appends " | <directory>"
	title = strip(title)
	lowered := strings.ToLower(title)
	if generic[lowered] || lowered == strings.ToLower(pathName(cwd)) {
		return ""
	}
	return slug(title)
}

// pathName is pathlib's Path(path).name.
func pathName(path string) string {
	if path == "" {
		return ""
	}
	name := filepath.Base(path)
	if name == "/" || name == "." {
		return ""
	}
	return name
}

// recorded is the label this plugin recorded for a pane or tab (nil when it recorded none); stop when it cannot be
// read.
func recorded(state, name string) (any, error) {
	path := filepath.Join(state, name)
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, stop
	}
	return string(data), nil
}

// strip is str.strip().
func strip(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) })
}

func (c crash) Error() string { return c.name }

// Main is the plugin's hook: exit 0 whatever happens but a malformed event or Herdr answer, which the Python does not
// catch either (exit 1, one line on stderr instead of its traceback).
func Main(d Deps) int {
	err := plugin{d.Env}.main()
	var failed crash
	if errors.As(err, &failed) {
		stderr := d.Stderr
		if stderr == nil {
			stderr = os.Stderr
		}
		fmt.Fprintf(stderr, "%s: %s\n", Entry, failed.name)
		return 1
	}
	return 0
}

// get is mapping.get(key) of a value that must be a dict (AttributeError otherwise).
func get(value any, key string) (any, error) {
	object, ok := value.(*jsonvalue.Object)
	if !ok {
		return nil, crash{"AttributeError"}
	}
	return object.Value(key), nil
}

// or is Python's `a or b`.
func or(a, b any) any {
	if jsonvalue.Truthy(a) {
		return a
	}
	return b
}

func (p plugin) main() error {
	raw := p.env.Get("HERDR_PLUGIN_EVENT_JSON")
	if raw == "" {
		raw = "{}"
	}
	event, err := jsonvalue.DecodeString(raw)
	if err != nil {
		return stop
	}
	data, err := get(event, "data")
	if err != nil {
		return err
	}
	paneID, err := get(or(data, jsonvalue.NewObject()), "pane_id")
	if err != nil {
		return err
	}
	state, ok := p.env.Lookup("HERDR_PLUGIN_STATE_DIR")
	if !ok {
		return stop // KeyError
	}
	if !jsonvalue.Truthy(paneID) {
		return nil
	}
	answer, err := p.herdr("pane", "get", paneID)
	if err != nil {
		return err
	}
	pane := or(answer.Value("pane"), jsonvalue.NewObject())
	agent, err := get(pane, "agent")
	if err != nil || !jsonvalue.Truthy(agent) {
		return err
	}
	object := pane.(*jsonvalue.Object)
	id, ok := paneID.(string)
	if !ok {
		return crash{"TypeError"} // "pane-" + a non-str
	}
	record := "pane-" + unsafeRecord.ReplaceAllString(id, "_")
	ours, err := recorded(state, record)
	if err != nil {
		return err
	}
	label := object.Value("label")
	if jsonvalue.Truthy(label) && !jsonvalue.Eq(label, ours) {
		return nil // named by someone else
	}
	cwd, ok := or(or(object.Value("foreground_cwd"), object.Value("cwd")), "").(string)
	if !ok {
		return crash{"TypeError"} // git -C refuses a non-str argument
	}
	name := p.branchName(cwd)
	if name == "" {
		title, ok := or(object.Value("terminal_title_stripped"), "").(string)
		if !ok {
			return crash{"AttributeError"} // a non-str title has no split
		}
		name = titleName(title, cwd)
	}
	if name == "" || jsonvalue.Eq(name, label) {
		return nil
	}
	if os.MkdirAll(state, 0o777) != nil {
		return stop
	}
	if _, err := p.herdr("pane", "rename", paneID, name); err != nil {
		return err
	}
	if os.WriteFile(filepath.Join(state, record), []byte(name), 0o666) != nil {
		return stop
	}
	tabID := object.Value("tab_id")
	tabs, err := p.herdr("tab", "list")
	if err != nil {
		return err
	}
	var tab *jsonvalue.Object
	if list, ok := or(tabs.Value("tabs"), []any{}).([]any); ok {
		for _, item := range list {
			value, err := get(item, "tab_id")
			if err != nil {
				return err
			}
			if jsonvalue.Eq(value, tabID) {
				tab = item.(*jsonvalue.Object)
				break
			}
		}
	}
	tabRecord := "tab-" + unsafeRecord.ReplaceAllString(jsonvalue.Str(tabID), "_")
	tabOurs, err := recorded(state, tabRecord)
	if err != nil {
		return err
	}
	// Herdr numbers unnamed tabs; any other label is a name someone chose.
	if tab != nil && tab.Len() > 0 && (digits(jsonvalue.Str(or(tab.Value("label"), ""))) ||
		jsonvalue.Eq(tab.Value("label"), tabOurs)) {
		if _, err := p.herdr("tab", "rename", tabID, name); err != nil {
			return err
		}
		if os.WriteFile(filepath.Join(state, tabRecord), []byte(name), 0o666) != nil {
			return stop
		}
	}
	return nil
}

// digits is re.fullmatch(r"\d*", text): Unicode decimal digits only (or nothing).
func digits(text string) bool {
	for _, r := range text {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// Package dispatch is the multiplexer-neutral launchers (mux_dispatch/core.py and hosts.py): choose Rex or Herdr,
// then run the tool on that backend; `loomux backend [set]`, `loomux hosts` and `loomux notify` (docs/loomux.md).
package dispatch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Backends are the multiplexers, in their fixed order.
var Backends = []string{"rex", "herdr"}

// SetHint is the command that records this machine's choice.
const SetHint = "loomux backend set rex|herdr"

// ExUsage is a usage error's exit status.
const ExUsage = 2

// Error is a launcher's refusal: `<tool>: <message>`, exit Status.
type Error struct {
	Message string
	Status  int
}

func (e *Error) Error() string { return e.Message }

func fail(status int, format string, args ...any) error {
	return &Error{fmt.Sprintf(format, args...), status}
}

// Selection is the chosen backend and why.
type Selection struct {
	Backend string
	Reason  string
}

func isBackend(value any) bool {
	text, ok := value.(string)
	return ok && (text == "rex" || text == "herdr")
}

// ConfigPath is this machine's loomux config: ${XDG_CONFIG_HOME:-~/.config}/loomux/config.toml, else for one release
// the former mux/config.toml while only that one exists (shared.ConfigFile).
func ConfigPath(env shared.Env) string { return shared.ConfigFile(env, "config.toml") }

// SelectBackend is the first of LOOMUX_BACKEND, a Herdr pane, a Rex terminal, the config file; nil when none chooses
// (there is no built-in backend). A Herdr pane wins over a Rex terminal (Herdr inside Rex inherits REX_BLOCK).
func SelectBackend(env shared.Env) (*Selection, error) {
	if explicit := strings.TrimSpace(env.Get("LOOMUX_BACKEND")); explicit != "" {
		if !isBackend(explicit) {
			return nil, fail(2, "LOOMUX_BACKEND=%s is not one of rex, herdr", jsonvalue.Quote(explicit))
		}
		return &Selection{explicit, "LOOMUX_BACKEND"}, nil
	}
	if env.Get("HERDR_ENV") == "1" {
		return &Selection{"herdr", "inside a Herdr pane (HERDR_ENV=1)"}, nil
	}
	if env.Get("REX_BLOCK") != "" {
		return &Selection{"rex", "inside a Rex terminal (REX_BLOCK)"}, nil
	}
	path := ConfigPath(env)
	text, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fail(2, "cannot read %s: %s", path, shared.OSErrorText(err))
	}
	data := map[string]any{}
	if _, err := toml.Decode(string(text), &data); err != nil {
		return nil, fail(2, "cannot read %s: %s", path, err.Error())
	}
	value, ok := data["backend"]
	if !ok {
		return nil, nil
	}
	if !isBackend(value) {
		return nil, fail(2, "%s: backend = %s is not one of rex, herdr", path, jsonvalue.Repr(tomlValue(value)))
	}
	return &Selection{value.(string), path}, nil
}

// tomlValue is a decoded TOML value as Python's repr shows it (an int as an int).
func tomlValue(value any) any {
	if integer, ok := value.(int64); ok {
		return integer
	}
	return value
}

// NoChoice is why there is no backend, and the fix.
func NoChoice(env shared.Env) string {
	return fmt.Sprintf("no backend chosen (not inside Rex or Herdr, no LOOMUX_BACKEND, no backend in %s); there is no "+
		"built-in one: run `%s` on this machine, or set LOOMUX_BACKEND=rex|herdr", ConfigPath(env), SetHint)
}

var (
	topLevelBackend = regexp.MustCompile(`^[ \t]*backend[ \t]*=`)
	tableHeader     = regexp.MustCompile(`^[ \t]*\[`)
)

// ConfigWithBackend is the mux config text with its top-level `backend` set: the line replaced in place, or a new
// line before the first table; every other key and comment kept. It refuses a backend outside Backends, text that is
// not valid TOML, and a file it cannot edit line by line (the result must parse to the same keys).
func ConfigWithBackend(text, backend, where string) (string, error) {
	if !isBackend(backend) {
		return "", fail(2, "backend %s is not one of rex, herdr", jsonvalue.Quote(backend))
	}
	before := map[string]any{}
	if _, err := toml.Decode(text, &before); err != nil {
		return "", fail(2, "cannot read %s: %s; fix or remove it first", where, err.Error())
	}
	line := fmt.Sprintf("backend = \"%s\"\n", backend)
	lines := splitKeepEnds(text)
	if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") {
		lines[len(lines)-1] += "\n"
	}
	at := len(lines)
	for index, item := range lines {
		if tableHeader.MatchString(item) {
			at = index
			break
		}
	}
	found := -1
	for index, item := range lines[:at] {
		if topLevelBackend.MatchString(item) {
			found = index
			break
		}
	}
	if found < 0 {
		lines = append(lines[:at], append([]string{line}, lines[at:]...)...)
	} else {
		lines[found] = line
	}
	updated := strings.Join(lines, "")
	after := map[string]any{}
	_, err := toml.Decode(updated, &after)
	before["backend"] = backend
	if err != nil || !reflect.DeepEqual(after, before) {
		return "", fail(2, "cannot set backend in %s line by line: put `backend = \"%s\"` there by hand", where, backend)
	}
	return updated, nil
}

// splitKeepEnds is str.splitlines(keepends=True) for the line ends TOML knows (LF, CRLF) and a lone CR.
func splitKeepEnds(text string) []string {
	var lines []string
	for len(text) > 0 {
		index := strings.IndexAny(text, "\r\n")
		if index < 0 {
			lines = append(lines, text)
			break
		}
		end := index + 1
		if text[index] == '\r' && end < len(text) && text[end] == '\n' {
			end++
		}
		lines = append(lines, text[:end])
		text = text[end:]
	}
	return lines
}

// writeConfig writes text to path atomically; a new file gets mode 0644, an existing one keeps its mode.
func writeConfig(path, text string) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return shared.ReplaceFile(path, []byte(text), true, mode)
}

// SetBackend is `loomux backend set`: this machine's choice, read from ConfigPath(env) and written to the loomux
// config (a former mux/config.toml is copied there with the choice, and left as it is).
func SetBackend(backend string, env shared.Env, out io.Writer) error {
	if !isBackend(backend) {
		return fail(2, "backend %s is not one of rex, herdr (usage: %s)", jsonvalue.Quote(backend), SetHint)
	}
	path, target := ConfigPath(env), shared.ConfigWriteFile(env, "config.toml")
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fail(2, "%s is a symlink: set backend = \"%s\" in the file it points to, or replace the link with "+
				"a file", path, backend)
		}
	}
	text := ""
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fail(2, "%s is not a regular file", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fail(2, "cannot read %s: %s", path, shared.OSErrorText(err))
		}
		text = string(data)
	}
	updated, err := ConfigWithBackend(text, backend, path)
	if err != nil {
		return err
	}
	if updated == text && path == target {
		fmt.Fprintf(out, "backend = \"%s\" already in %s\n", backend, path)
	} else {
		if err := writeConfig(target, updated); err != nil {
			return fail(2, "cannot write %s: %s", target, shared.OSErrorText(err))
		}
		fmt.Fprintf(out, "backend = \"%s\" written to %s\n", backend, target)
	}
	selection, err := SelectBackend(env)
	if err != nil {
		return err
	}
	if selection != nil && selection.Reason != target {
		fmt.Fprintf(out, "here %s still wins (%s); this machine's choice applies outside a Rex or Herdr session and "+
			"without LOOMUX_BACKEND\n", selection.Backend, selection.Reason)
	}
	return nil
}

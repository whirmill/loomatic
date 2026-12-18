package app

// The mux config's backend editor: tools/mux/lib/mux_dispatch/core.py's config_with_backend, which the Python
// installer loaded from the checkout so `mux backend set` and the installer write the same file the same way. The Go
// port carries its own copy (the mux unit's Go port, #310, owns the command's; PR B makes one of them shared).

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/installer/internal/py"
)

var (
	topLevelBackend = regexp.MustCompile(`^[ \t]*backend[ \t]*=`)
	tableHeader     = regexp.MustCompile(`^[ \t]*\[`)
)

// MuxError is the editor's refusal.
type MuxError struct{ Message string }

func (e *MuxError) Error() string { return e.Message }

// splitKeepEnds is str.splitlines(keepends=True).
func splitKeepEnds(text string) []string {
	var lines []string
	start := 0
	runes := []rune(text)
	var current strings.Builder
	for index := 0; index < len(runes); index++ {
		r := runes[index]
		current.WriteRune(r)
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, current.String())
			current.Reset()
		case '\r':
			if index+1 < len(runes) && runes[index+1] == '\n' {
				current.WriteRune('\n')
				index++
			}
			lines = append(lines, current.String())
			current.Reset()
		}
	}
	_ = start
	if current.Len() > 0 {
		lines = append(lines, current.String())
	}
	return lines
}

// ConfigWithBackend is the mux config text with its top-level backend set: the line replaced in place, or a new line
// before the first table; every other key and comment kept. It refuses a backend outside MuxBackends, text that is
// not valid TOML, and a file it cannot edit line by line (the result must parse to the same keys).
func ConfigWithBackend(text, backend, where string) (string, error) {
	if !slices.Contains(MuxBackends, backend) {
		return "", &MuxError{fmt.Sprintf("backend %s is not one of %s", py.ReprString(backend),
			strings.Join(MuxBackends, ", "))}
	}
	before, err := py.LoadsTOML(text)
	if err != nil {
		return "", &MuxError{fmt.Sprintf("cannot read %s: %v; fix or remove it first", where, err)}
	}
	line := `backend = "` + backend + "\"\n"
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
		lines = slices.Insert(lines, at, line)
	} else {
		lines[found] = line
	}
	updated := strings.Join(lines, "")
	after, err := py.LoadsTOML(updated)
	if err != nil || !py.Equal(after, before.Copy().Set("backend", backend)) {
		return "", &MuxError{fmt.Sprintf("cannot set backend in %s line by line: put `backend = \"%s\"` there by hand",
			where, backend)}
	}
	return updated, nil
}

package lane

// Python's semantics the engine relies on, in one place.

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// stdout and stderr are where the engine prints (Main sets them).
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
)

// osErrorText is str(OSError).
func osErrorText(err error) string { return shared.OSErrorText(err) }

// errText is str(error) as the Python printed the exception it caught.
func errText(err error) string {
	if lane := asLane(err); lane != nil {
		return lane.Message
	}
	return osErrorText(err)
}

// expandUser is Path.expanduser.
func expandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home := os.Getenv("HOME")
		if home == "" {
			home = shared.Home()
		}
		return filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	return path
}

// pyStrip is str.strip().
func pyStrip(text string) string { return strings.TrimSpace(text) }

func utf8Valid(text string) bool { return utf8.ValidString(text) }

// collapseSpaces is " ".join(text.split()).
func collapseSpaces(text string) string { return strings.Join(strings.Fields(text), " ") }

// splitLines is str.splitlines().
func splitLines(text string) []string { return shared.SplitLines(text) }

// replaceInvalid is bytes.decode(errors="replace").
func replaceInvalid(data []byte) string { return strings.ToValidUTF8(string(data), "�") }

// reprAny is repr(value).
func reprAny(value any) string { return pyjson.Repr(value) }

// strOrNone is a string field of a record, nil (None) when it is "".
func strOrNone(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// textOf is value when it is a str, else "".
func textOf(value any) string {
	text, _ := value.(string)
	return text
}

// orDefault is `a or b` on strings.
func orDefault(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// contains is `value in list`.
func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// floatOf is float(value or 0) of a record's number (0 for anything else).
func floatOf(value any) float64 {
	number, _ := pyjson.Float(value)
	return number
}

// lastN is Python's items[-n:] (n 0: every item; n negative: all but the first -n).
func lastN[T any](items []T, n int) []T {
	switch {
	case n == 0:
		return items
	case n > 0:
		return items[max(0, len(items)-n):]
	}
	return items[min(-n, len(items)):]
}

// sortStrings is list.sort() on strings.
func sortStrings(items []string) { sort.Strings(items) }

// sigterm is SIGTERM.
var sigterm = syscall.SIGTERM

// baseName is Path.name.
func baseName(path string) string { return filepath.Base(path) }

// pyRstrip is str.rstrip(): trailing Unicode whitespace removed.
func pyRstrip(text string) string { return strings.TrimRightFunc(text, unicode.IsSpace) }

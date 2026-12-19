// Package py holds the bits of Python's semantics the helpers' ports share, so each command prints and decides what
// the Python it replaces did: str.strip and str.splitlines, pathlib's pure path normalization, an OSError's text,
// shutil.which, a JSON value's truthiness and type name, and the "unexpected" crash a malformed value caused.
package py

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// isSpace is str.isspace() of one character: Unicode White_Space plus the separators \x1c-\x1f.
func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f,
		0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// Strip is str.strip().
func Strip(text string) string { return strings.TrimFunc(text, isSpace) }

// Fields is str.split() (no separator: runs of whitespace).
func Fields(text string) []string { return strings.FieldsFunc(text, isSpace) }

// SplitN is str.split(None, maxsplit): at most maxsplit splits, the rest one last field (leading whitespace
// removed, trailing kept).
func SplitN(text string, maxsplit int) []string {
	var fields []string
	rest := strings.TrimLeftFunc(text, isSpace)
	for rest != "" && len(fields) < maxsplit {
		end := strings.IndexFunc(rest, isSpace)
		if end < 0 {
			break
		}
		fields = append(fields, rest[:end])
		rest = strings.TrimLeftFunc(rest[end:], isSpace)
	}
	if rest != "" {
		fields = append(fields, rest)
	}
	return fields
}

// isLineBreak is a line boundary of str.splitlines().
func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// Splitlines is str.splitlines(): lines without their ends (\r\n is one end).
func Splitlines(text string) []string {
	var lines []string
	start := 0
	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		if !isLineBreak(runes[index]) {
			continue
		}
		lines = append(lines, string(runes[start:index]))
		if runes[index] == '\r' && index+1 < len(runes) && runes[index+1] == '\n' {
			index++
		}
		start = index + 1
	}
	if start < len(runes) {
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

// PurePath is str(pathlib.PurePosixPath(text)): repeated slashes and "." components dropped (".." kept), no trailing
// slash, exactly two leading slashes kept, "" as ".".
func PurePath(text string) string {
	root := ""
	switch {
	case strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "///"):
		root = "//"
	case strings.HasPrefix(text, "/"):
		root = "/"
	}
	parts := Parts(text)
	if root != "" {
		parts = parts[1:]
	}
	joined := root + strings.Join(parts, "/")
	if joined == "" {
		return "."
	}
	return joined
}

// Parts is PurePosixPath(text).parts: the root ("/" or "//") first when there is one, then the names.
func Parts(text string) []string {
	var parts []string
	switch {
	case strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "///"):
		parts = append(parts, "//")
	case strings.HasPrefix(text, "/"):
		parts = append(parts, "/")
	}
	for _, name := range strings.Split(text, "/") {
		if name != "" && name != "." {
			parts = append(parts, name)
		}
	}
	return parts
}

// Name is PurePosixPath(text).name: the last name ("" for a root or ".").
func Name(text string) string {
	parts := Parts(text)
	if len(parts) == 0 || strings.HasPrefix(parts[len(parts)-1], "/") {
		return ""
	}
	return parts[len(parts)-1]
}

// Suffix is PurePosixPath(text).suffix (Python 3.14): from the name's last dot, when the stem before it holds a
// character other than a dot ("foo." has ".", ".bashrc" none).
func Suffix(text string) string {
	name := Name(text)
	index := strings.LastIndexByte(name, '.')
	if index >= 0 && strings.TrimLeft(name[:index], ".") != "" {
		return name[index:]
	}
	return ""
}

// Errno returns the errno of err, if it carries one.
func Errno(err error) (syscall.Errno, bool) {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno, true
	}
	return 0, false
}

// Strerror is an OSError's strerror as Python prints it ("No such file or directory"): the C library's text, which Go
// keeps lower-case; err's own text when it carries no errno.
func Strerror(err error) string {
	if errno, ok := Errno(err); ok {
		text := errno.Error()
		if text == "" {
			return text
		}
		return strings.ToUpper(text[:1]) + text[1:]
	}
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return pathError.Err.Error()
	}
	return err.Error()
}

// OSError is str() of the OSError Python raises for err on path: "[Errno 2] No such file or directory: 'path'".
func OSError(err error, path string) string {
	if errno, ok := Errno(err); ok {
		return fmt.Sprintf("[Errno %d] %s: %s", int(errno), Strerror(err), jsonvalue.Repr(path))
	}
	return err.Error()
}

// defaultPath is os.confstr("CS_PATH") or os.defpath, shutil.which's search path without PATH.
const defaultPath = "/usr/bin:/bin"

// Which is shutil.which(name) on the PATH of environ (KEY=VALUE entries): a name with a slash is checked as it is;
// otherwise each PATH directory in turn ("" is the current directory). A match is a file (not a directory) this
// process may execute.
func Which(name string, environ []string) string {
	executable := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && !info.IsDir() && syscall.Access(path, 1) == nil // X_OK
	}
	if strings.Contains(name, "/") {
		if executable(name) {
			return name
		}
		return ""
	}
	search, ok := Getenv(environ, "PATH")
	if !ok {
		search = defaultPath
	}
	if search == "" {
		return ""
	}
	seen := map[string]bool{}
	for _, dir := range strings.Split(search, ":") {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		candidate := name
		if dir != "" {
			if strings.HasSuffix(dir, "/") {
				candidate = dir + name
			} else {
				candidate = dir + "/" + name
			}
		}
		if executable(candidate) {
			return candidate
		}
	}
	return ""
}

// Getenv returns key's value in environ (its last entry) and whether it is set.
func Getenv(environ []string, key string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			value, found = v, true
		}
	}
	return value, found
}

// Unexpected is what the Python would have raised as another exception on a malformed value (a crash with a
// traceback, exit 1): the port panics with it and Main prints "<prog>: unexpected <Kind>: <Message>".
type Unexpected struct{ Kind, Message string }

func (e *Unexpected) Error() string { return e.Kind + ": " + e.Message }

// Raise panics with an Unexpected.
func Raise(kind, format string, args ...any) {
	panic(&Unexpected{Kind: kind, Message: fmt.Sprintf(format, args...)})
}

// TypeName is Python's type(value).__name__ of a JSON value.
func TypeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case jsonvalue.Number:
		if v.IsInt() {
			return "int"
		}
		return "float"
	case int, int64:
		return "int"
	case float64:
		return "float"
	case []any, []string:
		return "list"
	case *jsonvalue.Object:
		return "dict"
	}
	return fmt.Sprintf("%T", value)
}

// Truthy is Python's bool() of a JSON value.
func Truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case jsonvalue.Number:
		return v.Float64() != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case *jsonvalue.Object:
		return v.Len() > 0
	}
	return true
}

// Or is Python's `value or fallback`.
func Or(value, fallback any) any {
	if Truthy(value) {
		return value
	}
	return fallback
}

// Dict is value as a dict; another type raises what calling .get on it would.
func Dict(value any) *jsonvalue.Object {
	if o, ok := value.(*jsonvalue.Object); ok && o != nil {
		return o
	}
	Raise("AttributeError", "'%s' object has no attribute 'get'", TypeName(value))
	return nil
}

// Get is value.get(key): nil when the key is missing (a non-dict raises).
func Get(value any, key string) any {
	item, _ := Dict(value).Get(key)
	return item
}

// GetOr is value.get(key, fallback).
func GetOr(value any, key string, fallback any) any {
	item, ok := Dict(value).Get(key)
	if !ok {
		return fallback
	}
	return item
}

// Str is Python's str() of a JSON value.
func Str(value any) string { return jsonvalue.Str(value) }

// Repr is Python's repr() of a JSON value.
func Repr(value any) string { return jsonvalue.Repr(value) }

// utf8Fault is the first UTF-8 error at or after from, as CPython's decoder finds it: its start, how many bytes the
// error covers (the lead and the valid continuation bytes after it) and its reason; start is -1 when there is none.
func utf8Fault(data []byte, from int) (start, length int, reason string) {
	for start = from; start < len(data); {
		lead := data[start]
		if lead < 0x80 {
			start++
			continue
		}
		size, low, high := 0, byte(0x80), byte(0xbf)
		switch {
		case lead >= 0xc2 && lead <= 0xdf:
			size = 2
		case lead >= 0xe0 && lead <= 0xef:
			size = 3
			if lead == 0xe0 {
				low = 0xa0
			} else if lead == 0xed {
				high = 0x9f
			}
		case lead >= 0xf0 && lead <= 0xf4:
			size = 4
			if lead == 0xf0 {
				low = 0x90
			} else if lead == 0xf4 {
				high = 0x8f
			}
		default:
			return start, 1, "invalid start byte"
		}
		for index := 1; index < size; index++ {
			switch {
			case start+index >= len(data):
				return start, index, "unexpected end of data"
			case index == 1 && (data[start+1] < low || data[start+1] > high),
				index > 1 && (data[start+index] < 0x80 || data[start+index] > 0xbf):
				return start, index, "invalid continuation byte"
			}
		}
		start += size
	}
	return -1, 0, ""
}

// UTF8Error is str() of the UnicodeDecodeError bytes.decode("utf-8") raises on data, or "" when data is valid UTF-8.
func UTF8Error(data []byte) string {
	start, length, reason := utf8Fault(data, 0)
	switch {
	case start < 0:
		return ""
	case length == 1:
		return fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in position %d: %s", data[start], start, reason)
	}
	return fmt.Sprintf("'utf-8' codec can't decode bytes in position %d-%d: %s", start, start+length-1, reason)
}

// DecodeReplace is bytes.decode("utf-8", errors="replace"): each error CPython's decoder reports read as one U+FFFD.
func DecodeReplace(data []byte) string {
	var out strings.Builder
	for from := 0; ; {
		start, length, _ := utf8Fault(data, from)
		if start < 0 {
			out.Write(data[from:])
			return out.String()
		}
		out.Write(data[from:start])
		out.WriteRune(0xfffd)
		from = start + length
	}
}

// Newlines is universal newlines: "\r\n" and a lone "\r" read as "\n".
func Newlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// Resolve is Path(name).resolve() (not strict) relative to cwd: os.path.realpath's walk, with cwd's own links
// resolved too (Python's getcwd() is the physical directory). Symbolic links are resolved as far as the path exists
// and ".." applied after them; a link met again while it is being resolved is a loop, kept as written, and a link met
// again once resolved takes its recorded value (realpath's seen map), the rest kept as written.
func Resolve(name, cwd string) string {
	if !strings.HasPrefix(name, "/") {
		name = cwd + "/" + name
	}
	// The parts still to walk, last first; a resolved marker is followed by the link whose target it ends.
	type part struct {
		name     string
		resolved bool
	}
	var rest []part
	push := func(text string) {
		split := strings.Split(text, "/")
		for index := len(split) - 1; index >= 0; index-- {
			rest = append(rest, part{name: split[index]})
		}
	}
	push(name)
	path := "/"
	seen := map[string]*string{}
	for len(rest) > 0 {
		next := rest[len(rest)-1]
		rest = rest[:len(rest)-1]
		if next.resolved {
			link := rest[len(rest)-1].name
			rest = rest[:len(rest)-1]
			value := path
			seen[link] = &value
			continue
		}
		if next.name == "" || next.name == "." {
			continue
		}
		if next.name == ".." {
			path = parentOf(path)
			continue
		}
		newpath := strings.TrimSuffix(path, "/") + "/" + next.name
		info, err := os.Lstat(newpath)
		if err != nil || info.Mode()&os.ModeSymlink == 0 { // missing or not a link: kept as it is
			path = newpath
			continue
		}
		if value, ok := seen[newpath]; ok {
			if value == nil { // being resolved: a loop, the link kept as it is
				path = newpath
			} else {
				path = *value
			}
			continue
		}
		target, err := os.Readlink(newpath)
		if err != nil {
			path = newpath
			continue
		}
		if strings.HasPrefix(target, "/") {
			path = "/"
		}
		seen[newpath] = nil
		rest = append(rest, part{name: newpath}, part{resolved: true})
		push(target)
	}
	return path
}

func parentOf(name string) string {
	index := strings.LastIndexByte(name, '/')
	if index <= 0 {
		return "/"
	}
	return name[:index]
}

// ReadText is Path.read_text() of data already read: UTF-8 (a UnicodeDecodeError's text as the error) with universal
// newlines ("\r\n" and a lone "\r" read as "\n").
func ReadText(data []byte) (string, error) {
	if message := UTF8Error(data); message != "" {
		return "", errors.New(message)
	}
	return Newlines(string(data)), nil
}

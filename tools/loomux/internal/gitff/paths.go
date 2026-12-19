package gitff

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// home is Path.home(): $HOME (its trailing slashes dropped, "/" for an empty one), else the user's from the system.
func home() string {
	value, ok := os.LookupEnv("HOME")
	if !ok {
		if dir, err := os.UserHomeDir(); err == nil {
			value = dir
		}
	}
	value = strings.TrimRight(value, "/")
	if value == "" {
		return "/"
	}
	return value
}

// expandUser is os.path.expanduser for "~" and "~/..." (another user's ~name is left as it is: no user database
// without cgo).
func expandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		joined := strings.TrimRight(home(), "/") + path[1:]
		if joined == "" {
			return "/"
		}
		return joined
	}
	return path
}

// purePath is str(pathlib.Path(text)): repeated slashes and "." components dropped, no trailing slash, "." for
// nothing; ".." kept (pathlib never resolves it). Two leading slashes stay two, as POSIX allows.
func purePath(text string) string {
	if text == "" {
		return "."
	}
	prefix := ""
	switch {
	case strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "///"):
		prefix = "//"
	case strings.HasPrefix(text, "/"):
		prefix = "/"
	}
	var parts []string
	for _, part := range strings.Split(text, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	joined := prefix + strings.Join(parts, "/")
	if joined == "" {
		return "."
	}
	return joined
}

// cwd is os.getcwd(): the physical directory (Go's os.Getwd would answer $PWD's logical name).
func cwd() string {
	dir, err := unix.Getwd()
	if err != nil {
		dir, _ = os.Getwd()
	}
	return dir
}

// absolute is Path(text).expanduser().absolute(): the current directory joined in front of a relative path, nothing
// resolved.
func absolute(text string) string {
	path := purePath(expandUser(purePath(text)))
	if strings.HasPrefix(path, "/") {
		return path
	}
	if path == "." {
		return cwd()
	}
	return purePath(cwd() + "/" + path)
}

// realpath is os.path.realpath (not strict): the absolute, normalized path with every symlink that exists resolved;
// a missing component is kept as it is.
func realpath(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = cwd() + "/" + path
	}
	return resolve("/", path, map[string]bool{}, 0)
}

func resolve(base, rest string, seen map[string]bool, depth int) string {
	resolved := base
	parts := strings.Split(rest, "/")
	for index, name := range parts {
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, name)
		info, err := os.Lstat(next)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		target, err := os.Readlink(next)
		if err != nil || seen[next] || depth > 40 {
			// a loop: realpath keeps the rest unresolved after it
			return filepath.Join(append([]string{next}, parts[index+1:]...)...)
		}
		seen[next] = true
		from := resolved
		if strings.HasPrefix(target, "/") {
			from = "/"
		}
		resolved = resolve(from, target, seen, depth+1)
		delete(seen, next)
	}
	return resolved
}

// inside is whether path (a str, not empty) is top or under it, as realpath resolves it.
func inside(path any, top string) bool {
	text, ok := path.(string)
	if !ok || text == "" {
		return false
	}
	real := realpath(expandUser(text))
	return real == top || strings.HasPrefix(real, strings.TrimRight(top, "/")+"/")
}

// show is a path with the home as ~.
func show(path string) string {
	dir := home()
	if dir != "" && dir != "/" && (path == dir || strings.HasPrefix(path, dir+"/")) {
		return "~" + path[len(dir):]
	}
	return path
}

// unquote is urllib.parse.unquote: %XX escapes decoded as UTF-8 (an invalid byte as U+FFFD), a malformed escape
// kept as it is.
func unquote(text string) string {
	if !strings.Contains(text, "%") {
		return text
	}
	var raw []byte
	for index := 0; index < len(text); index++ {
		if text[index] == '%' && index+2 < len(text) && isHex(text[index+1]) && isHex(text[index+2]) {
			raw = append(raw, unhex(text[index+1])<<4|unhex(text[index+2]))
			index += 2
			continue
		}
		raw = append(raw, text[index])
	}
	var out strings.Builder
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		out.WriteRune(r) // utf8.RuneError for an invalid byte: U+FFFD, as errors="replace"
		raw = raw[size:]
	}
	return out.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// urlPath is urlsplit(text).path: tabs and newlines removed, the scheme and a //netloc dropped, the query and
// fragment cut.
func urlPath(text string) string {
	text = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(strings.TrimLeft(text, "\x00\x01\x02\x03\x04"+
		"\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f "))
	if colon := strings.IndexByte(text, ':'); colon > 0 && schemeName(text[:colon]) {
		text = text[colon+1:]
	}
	if strings.HasPrefix(text, "//") {
		rest := text[2:]
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			return ""
		}
		text = rest[end:]
	}
	if end := strings.IndexAny(text, "?#"); end >= 0 {
		text = text[:end]
	}
	return text
}

func schemeName(text string) bool {
	for index, r := range text {
		letter := 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
		if !letter && (index == 0 || !('0' <= r && r <= '9' || r == '+' || r == '-' || r == '.')) {
			return false
		}
	}
	return true
}

// Package contracts renders the root contracts from contracts/ (shared fragments + one template per harness) and a
// user profile (the Python's render_contracts.py).
//
// A template line {{common/<name>.md}} is replaced by that fragment. {{<table>.<key>}} takes a profile value; a line
// starting {{if bilingual}} or {{unless bilingual}} is kept, without the prefix, only when the user's and the lane
// language differ, or only when they are the same. The profile is ~/.config/loomatic/profile.toml
// (contracts/profile.example.toml documents it); a missing file, table or key takes Defaults. The committed contracts
// are the render without a profile; the installer renders the installed ones with the machine's profile.
package contracts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// ProfilePath is the profile, relative to the home.
const ProfilePath = ".config/loomatic/profile.toml"

// Profile is every profile value: table -> key -> value.
type Profile map[string]map[string]string

// defaultTables keeps Defaults' order (the Python dict's) for the error messages.
var defaultTables = []struct {
	Table string
	Keys  []string
}{{"language", []string{"user", "lane"}}, {"runtime", []string{"claude", "pi", "antigravity"}}}

// Defaults is every profile value with its default; a profile may set only these.
var Defaults = Profile{
	"language": {"user": "English", "lane": "English"},
	"runtime": {
		"claude":      "model and effort from settings.json",
		"pi":          "the model and thinking level in settings.json",
		"antigravity": "with the model in its settings.json",
	},
}

var (
	include   = regexp.MustCompile(`^\{\{(common/[a-z-]+\.md)\}\}$`)
	condition = regexp.MustCompile(`^\{\{(if|unless) bilingual\}\}`)
	value     = regexp.MustCompile(`\{\{([a-z]+)\.([a-z]+)\}\}`)
)

// Targets is each harness's committed render, a repository path, in the registry's order.
func Targets() [][2]string {
	var out [][2]string
	for _, h := range harness.Harnesses {
		out = append(out, [2]string{h.Key, h.Contract})
	}
	return out
}

func tableNames() string {
	var names []string
	for _, table := range defaultTables {
		names = append(names, table.Table)
	}
	return strings.Join(names, ", ")
}

func keysOf(table string) []string {
	for _, entry := range defaultTables {
		if entry.Table == table {
			return entry.Keys
		}
	}
	return nil
}

// ParseProfile is the profile's values over Defaults; an unknown table or key, or a value that is no non-empty
// string, fails.
func ParseProfile(text, origin string) (Profile, error) {
	data, err := py.LoadsTOML(text)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid TOML (%v)", origin, err)
	}
	profile := Profile{}
	for table, values := range Defaults {
		profile[table] = map[string]string{}
		for key, value := range values {
			profile[table][key] = value
		}
	}
	for _, table := range data.Keys() {
		values, ok := py.AsDict(data.Value(table))
		if keysOf(table) == nil || !ok {
			return nil, fmt.Errorf("%s: unknown table [%s] (known: %s)", origin, table, tableNames())
		}
		for _, key := range values.Keys() {
			if _, known := Defaults[table][key]; !known {
				return nil, fmt.Errorf("%s: unknown key %s.%s (known: %s)", origin, table, key,
					strings.Join(keysOf(table), ", "))
			}
			text, isText := values.Value(key).(string)
			if !isText || strings.TrimSpace(text) == "" || strings.Contains(text, "{{") {
				return nil, fmt.Errorf("%s: %s.%s must be a non-empty string without '{{'", origin, table, key)
			}
			profile[table][key] = text
		}
	}
	return profile, nil
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// LoadProfile is the profile at path, or Defaults when there is none ("" or missing); a link (even a broken one) or
// a non-file fails.
func LoadProfile(path string) (Profile, error) {
	if path == "" || !lexists(path) {
		return ParseProfile("", "profile")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: the profile must be a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Path.read_text(): universal newlines.
	return ParseProfile(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), path)
}

// HomeProfilePath is the home's profile (a link there is refused by LoadProfile).
func HomeProfilePath(home string) string { return filepath.Join(home, ProfilePath) }

// HomeProfile is the home's profile.
func HomeProfile(home string) (Profile, error) { return LoadProfile(HomeProfilePath(home)) }

// Installed is what the installer installs for harness into home: the render of repo's contracts/ with that home's
// profile.
func Installed(repo, home, key string) ([]byte, error) {
	profile, err := HomeProfile(home)
	if err != nil {
		return nil, err
	}
	text, err := Render(key, filepath.Join(repo, "contracts"), profile)
	return []byte(text), err
}

// RenderWith renders from read (a path under contracts/ -> its text): a checkout's files or a Git reference's blobs.
func RenderWith(read func(string) (string, error), key string, profile Profile) (string, error) {
	if profile == nil {
		profile, _ = ParseProfile("", "profile")
	}
	bilingual := profile["language"]["user"] != profile["language"]["lane"]
	template, err := read(key + ".md")
	if err != nil {
		return "", err
	}
	var expanded []string
	for _, line := range splitLines(template) {
		if match := include.FindStringSubmatch(line); match != nil {
			fragment, err := read(match[1])
			if err != nil {
				return "", err
			}
			expanded = append(expanded, strings.Split(strings.TrimRight(fragment, "\n"), "\n")...)
			continue
		}
		expanded = append(expanded, line)
	}
	var lines []string
	for _, line := range expanded {
		if match := condition.FindStringSubmatchIndex(line); match != nil {
			if (line[match[2]:match[3]] == "if") != bilingual {
				continue
			}
			line = line[match[1]:]
		}
		var failure error
		line = value.ReplaceAllStringFunc(line, func(found string) string {
			parts := value.FindStringSubmatch(found)
			text, ok := profile[parts[1]][parts[2]]
			if !ok {
				if failure == nil {
					failure = fmt.Errorf("contracts/%s.md: unknown profile value {{%s.%s}}", key, parts[1], parts[2])
				}
				return found
			}
			return text
		})
		if failure != nil {
			return "", failure
		}
		lines = append(lines, line)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n", nil
}

// splitLines is str.splitlines(): every line boundary Python knows, no trailing empty line.
func splitLines(text string) []string {
	var lines []string
	var current strings.Builder
	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		r := runes[index]
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, current.String())
			current.Reset()
		case '\r':
			lines = append(lines, current.String())
			current.Reset()
			if index+1 < len(runes) && runes[index+1] == '\n' {
				index++
			}
		default:
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		lines = append(lines, current.String())
	}
	return lines
}

// SplitLines is str.splitlines().
func SplitLines(text string) []string { return splitLines(text) }

// ReadText is Path.read_text(): the file's UTF-8 text with universal newlines (\r\n and \r read as \n).
func ReadText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), nil
}

// Render renders a harness's contract from source (contracts/ of a checkout).
func Render(key, source string, profile Profile) (string, error) {
	return RenderWith(func(name string) (string, error) { return ReadText(filepath.Join(source, name)) }, key, profile)
}

// InstalledDrift is the installed contracts under home that differ from their render with that home's profile.
func InstalledDrift(repo, home string) ([]string, error) {
	profile, err := HomeProfile(home)
	if err != nil {
		return nil, err
	}
	var drift []string
	for _, h := range harness.Harnesses {
		path := filepath.Join(home, h.InstalledContract)
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		text, err := Render(h.Key, filepath.Join(repo, "contracts"), profile)
		if err != nil {
			return nil, err
		}
		current, err := ReadText(path)
		if err != nil {
			return nil, err
		}
		if current != text {
			drift = append(drift, h.InstalledContract)
		}
	}
	return drift, nil
}

// ErrNotExist reports a missing file.
func ErrNotExist(err error) bool { return errors.Is(err, os.ErrNotExist) }

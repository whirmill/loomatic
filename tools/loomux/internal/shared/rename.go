package shared

import (
	"os"
	"path/filepath"
	"strings"
)

// The loomux rename (#310, owner decision 2026-12-18): the multiplexer layer was mux until v0.2.0, its compatibility
// release, which still read the former names. Since the release after it only the loomux names are read: LOOMUX_*
// variables, ~/.config/loomux/ and the loomux-* state directories (docs/cleanup.md says what a home may still hold).
const (
	// EnvPrefix is the prefix of every loomux variable.
	EnvPrefix = "LOOMUX_"
	// ConfigDirName is the loomux directory under ${XDG_CONFIG_HOME:-~/.config}.
	ConfigDirName = "loomux"
	// StatePrefix names the state directories (loomux-job, loomux-service, loomux-notify, loomux-ssh).
	StatePrefix = "loomux-"
)

// ConfigHome is ${XDG_CONFIG_HOME:-$HOME/.config}.
func ConfigHome(env Env) string {
	if base := env.Get("XDG_CONFIG_HOME"); base != "" {
		return base
	}
	home := env.Get("HOME")
	if home == "" {
		home = Home()
	}
	return filepath.Join(home, ".config")
}

// ConfigFile is the loomux configuration file name (config.toml, notify.toml, routing.toml), read and written.
func ConfigFile(env Env, name string) string {
	return filepath.Join(ConfigHome(env), ConfigDirName, name)
}

// StateDir is the loomux state directory of a tool (job, service, notify, ssh) under the state home: loomux-<tool>.
func StateDir(env Env, tool string) string { return filepath.Join(StateHome(env), StatePrefix+tool) }

// StateDirs are the record directories of home joined with parts, for StateFile and StateGlob: that one directory
// (the former mux-<tool> ones v0.2.0 read beside it are no longer read).
func StateDirs(home string, parts ...string) []string {
	return []string{filepath.Join(append([]string{home}, parts...)...)}
}

// StateFile is name in the first of dirs where it exists (a dangling link counts), else in the first one: a record's
// own file.
func StateFile(dirs []string, name string) string {
	for _, directory := range dirs {
		path := filepath.Join(directory, name)
		if _, err := os.Lstat(path); err == nil {
			return path
		}
	}
	return filepath.Join(dirs[0], name)
}

// StateGlob is every file of dirs matching pattern (relative to each), one per relative path, the first directory's
// winning; in dirs' order, each directory's matches sorted.
func StateGlob(dirs []string, pattern string) []string {
	seen := map[string]bool{}
	var paths []string
	for _, directory := range dirs {
		matches, _ := filepath.Glob(filepath.Join(GlobEscape(directory), pattern))
		for _, path := range matches {
			if name, err := filepath.Rel(directory, path); err == nil && !seen[name] {
				seen[name] = true
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// GlobEscape is path with filepath.Glob's metacharacters escaped.
func GlobEscape(path string) string {
	var out strings.Builder
	for _, r := range path {
		if strings.ContainsRune(`*?[\`, r) {
			out.WriteRune('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}

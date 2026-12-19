package shared

import (
	"os"
	"path/filepath"
	"strings"
)

// The loomux rename (#310, owner decision 2026-12-18): the multiplexer layer was mux until this release. For one
// release the former names keep working: a MUX_* variable stands in for its unset LOOMUX_* one, a configuration file
// under the former name is read while the loomux one does not exist, and a state directory under the former name is
// read beside the loomux one (StateDirs): a job or service started before the switch stays listed, waitable and
// stoppable after new ones are recorded under loomux-*; a record is updated where it is, a new one is written under
// loomux-*. Nothing is moved by hand (docs/cleanup.md says what is left after the release).
const (
	// EnvPrefix is the prefix of every loomux variable; LegacyEnvPrefix the former one, read for one release.
	EnvPrefix       = "LOOMUX_"
	LegacyEnvPrefix = "MUX_"
	// ConfigDirName is the loomux directory under ${XDG_CONFIG_HOME:-~/.config}; LegacyConfigDirName the former one.
	ConfigDirName       = "loomux"
	LegacyConfigDirName = "mux"
	// LegacyStatePrefix and StatePrefix name the state directories (mux-job -> loomux-job, ...).
	StatePrefix       = "loomux-"
	LegacyStatePrefix = "mux-"
)

// AdoptLegacyEnv gives every former MUX_<X> variable of the process to its LOOMUX_<X> name when that one is not set
// (an empty LOOMUX_<X> stays: it is set). The binary calls it once at its start, so every reader asks for the loomux
// name only and every child inherits both.
func AdoptLegacyEnv() {
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(key, LegacyEnvPrefix) || len(key) == len(LegacyEnvPrefix) {
			continue
		}
		name := EnvPrefix + strings.TrimPrefix(key, LegacyEnvPrefix)
		if _, set := os.LookupEnv(name); !set {
			os.Setenv(name, value)
		}
	}
}

// AdoptLegacy is env (a copy) with every former MUX_<X> given to its unset LOOMUX_<X> name; nil stays nil (the
// process's environment, adopted by AdoptLegacyEnv).
func (e Env) AdoptLegacy() Env {
	if e == nil {
		return nil
	}
	out := Env{}
	for key, value := range e {
		out[key] = value
	}
	for key, value := range e {
		if strings.HasPrefix(key, LegacyEnvPrefix) && len(key) > len(LegacyEnvPrefix) {
			name := EnvPrefix + strings.TrimPrefix(key, LegacyEnvPrefix)
			if _, set := e[name]; !set {
				out[name] = value
			}
		}
	}
	return out
}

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

// ConfigFile is the loomux configuration file name (config.toml, notify.toml, routing.toml) to read: the loomux one
// when it exists, else the former mux one when that exists, else the loomux one.
func ConfigFile(env Env, name string) string {
	return renamed(filepath.Join(ConfigHome(env), ConfigDirName, name),
		filepath.Join(ConfigHome(env), LegacyConfigDirName, name))
}

// ConfigWriteFile is where the loomux configuration file name is written: always the loomux directory (the former
// file is left as it is, no longer read once this one exists).
func ConfigWriteFile(env Env, name string) string {
	return filepath.Join(ConfigHome(env), ConfigDirName, name)
}

// StateDir is the loomux state directory of a tool (job, service, notify, ssh) under the state home, the one written:
// loomux-<tool> (StateDirs adds the former one, read beside it).
func StateDir(env Env, tool string) string { return filepath.Join(StateHome(env), StatePrefix+tool) }

// StateDirs are home joined with parts, the loomux directory first; where the first part is loomux-<tool>, the former
// mux-<tool> one follows, read beside it for one release (a record there is updated in place, never a new one written).
func StateDirs(home string, parts ...string) []string {
	dirs := []string{filepath.Join(append([]string{home}, parts...)...)}
	if len(parts) > 0 {
		if tool, ok := strings.CutPrefix(parts[0], StatePrefix); ok && tool != "" {
			dirs = append(dirs, filepath.Join(append([]string{home, LegacyStatePrefix + tool}, parts[1:]...)...))
		}
	}
	return dirs
}

// StateFile is name in the first of dirs where it exists (a dangling link counts), else in the first one: a record's
// own file, the loomux one winning over a former one of the same name.
func StateFile(dirs []string, name string) string {
	for _, directory := range dirs {
		path := filepath.Join(directory, name)
		if _, err := os.Lstat(path); err == nil {
			return path
		}
	}
	return filepath.Join(dirs[0], name)
}

// StateGlob is every file of dirs matching pattern (relative to each), one per relative path: the loomux one wins over
// a former one of the same name; in dirs' order, each directory's matches sorted.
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

// renamed is path when it exists (a dangling link counts), else legacy when that exists, else path.
func renamed(path, legacy string) string {
	if _, err := os.Lstat(path); err == nil {
		return path
	}
	if _, err := os.Lstat(legacy); err == nil {
		return legacy
	}
	return path
}

package shared

import (
	"os"
	"path/filepath"
	"strings"
)

// The loomux rename (#310, owner decision 2026-12-18): the multiplexer layer was mux until this release. For one
// release the former names keep working: a MUX_* variable stands in for its unset LOOMUX_* one, and a configuration
// file or state directory under the former name is read while the loomux one does not exist. Nothing is moved or
// deleted: a home whose jobs and services were started before the switch keeps one state directory, shared by the
// runners of either release (docs/cleanup.md says what to move by hand after the release).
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

// StateDir is the loomux state directory of a tool (job, service, notify, ssh) under the state home: loomux-<tool>
// when it exists, else the former mux-<tool> when that exists, else loomux-<tool>.
func StateDir(env Env, tool string) string { return StatePath(StateHome(env), StatePrefix+tool) }

// StatePath is home joined with parts, where a first part named loomux-<tool> is the former mux-<tool> while only
// that one exists (StateDir's rule).
func StatePath(home string, parts ...string) string {
	if len(parts) == 0 {
		return home
	}
	first := filepath.Join(home, parts[0])
	if tool, ok := strings.CutPrefix(parts[0], StatePrefix); ok && tool != "" {
		first = renamed(first, filepath.Join(home, LegacyStatePrefix+tool))
	}
	return filepath.Join(append([]string{first}, parts[1:]...)...)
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

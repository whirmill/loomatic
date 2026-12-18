// Package paths holds Loomatic's home paths, file names and operator knobs, shared by the installer and its probes
// (the Python's loomatic_paths).
//
// State lives in ~/.local/state/loomatic (State): the install record, the opt-in markers (<component>.installed), the
// backup runs and the install lock. Ownership receipts are named ReceiptName and the Pi lock stamp LockStampName. A
// managed CLI shim (~/.local/bin/pi, ~/.local/bin/playwright-cli) starts with ShimHeader. Operator knobs are
// LOOMATIC_<NAME> environment variables (Knob).
package paths

import (
	"os"
	"regexp"
	"strings"
)

const (
	State           = ".local/state/loomatic" // relative to the home
	InstallRecord   = State + "/installed.json"
	Backups         = "backups"
	InstallLockName = "install.lock"
	MarkerSuffix    = ".installed"
	KnobPrefix      = "LOOMATIC_"
	ReceiptName     = ".loomatic-managed.json"
	LockStampName   = ".loomatic-lock-sha256"
)

// RunName is a backup run directory's name (backups.RunName): a timestamp, an optional label, a clash counter.
var RunName = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}(?:-[A-Za-z0-9._-]+)?$`)

var managedShim = regexp.MustCompile(`^#!/usr/bin/env bash\n# Managed ([A-Za-z ]+) CLI shim by loomatic bootstrap\.\n`)

// ShimHeader is the first two lines a managed CLI shim is written with (kind: "Pi", "browser").
func ShimHeader(kind string) string {
	return "#!/usr/bin/env bash\n# Managed " + kind + " CLI shim by loomatic bootstrap.\n"
}

// IsManagedShim reports whether text starts with a managed CLI shim header (of that kind, unless kind is "").
func IsManagedShim(text, kind string) bool {
	match := managedShim.FindStringSubmatch(text)
	return match != nil && (kind == "" || match[1] == kind)
}

// KnobName is LOOMATIC_<name>: the environment variable of an operator knob.
func KnobName(name string) string { return KnobPrefix + name }

// Environ looks a variable up; nil is the process environment.
type Environ func(string) (string, bool)

func (e Environ) lookup(key string) (string, bool) {
	if e == nil {
		return os.LookupEnv(key)
	}
	return e(key)
}

// MapEnviron looks variables up in a map.
func MapEnviron(values map[string]string) Environ {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

// Knob returns (variable, value) of KnobName(name) when it is set to a non-empty value.
func Knob(name string, environ Environ) (variable, value string, ok bool) {
	variable = KnobName(name)
	value, _ = environ.lookup(variable)
	return variable, value, value != ""
}

// KnobValue is the knob's value ("" when unset or empty).
func KnobValue(name string, environ Environ) string {
	_, value, _ := Knob(name, environ)
	return value
}

// OSEnviron is the process environment.
func OSEnviron(key string) (string, bool) { return os.LookupEnv(key) }

// Lookup looks key up in environ (nil: the process environment).
func Lookup(environ Environ, key string) (string, bool) { return environ.lookup(key) }

// ListEnviron is the lookup of env, a KEY=VALUE list whose last entry of a key wins (as a child's environment); nil is
// this process's.
func ListEnviron(env []string) Environ {
	if env == nil {
		return nil
	}
	return func(key string) (string, bool) {
		for index := len(env) - 1; index >= 0; index-- {
			if name, value, ok := strings.Cut(env[index], "="); ok && name == key {
				return value, true
			}
		}
		return "", false
	}
}

// ExpandUser is Path.expanduser for ~ and ~/... (the process's HOME; another user's ~name is left as it is).
func ExpandUser(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return home + path[1:]
}

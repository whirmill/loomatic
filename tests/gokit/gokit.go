// Package gokit is what every Go test suite of the repository shares (the one test kit since #312 retired the Python
// one, tests/testkit): a hermetic environment, a temporary home and a PATH with only the system directories.
//
// Every Go test package opts in (tests/repo/go_module_test.go checks it) with a TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }
//
// Main scrubs the process environment (Scrub: no lane markers, no XDG base directories, no lane-heavy variable, no
// multiplexer session or harness home of the caller, no test constants, no credential; the source settings set) and
// points HOME at a temporary directory for the package's run, removed at its end (LOOMATIC_TEST_HOME names it,
// LANE_HEAVY_DIR is inside it); Go's build and module caches stay the caller's (GOCACHE, GOMODCACHE: a go build a test
// starts finds the modules offline) and its telemetry is off (GoTelemetryDir: a real go writes none into a test's home,
// #340; an environment built from scratch adds GoTelemetry). A test that needs a home of its own takes Home(t); a
// process it starts gets
// Env(t) (immutable, safe with t.Parallel()), its PATH built with SystemPath, and Constants for the test constants
// seam. ReadTOML reads a TOML file with github.com/BurntSushi/toml.
package gokit

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// TestHome names the run's temporary HOME (LOOMATIC_TEST_HOME): the test constants seam reads TestConstants only
// while it is set.
const TestHome = "LOOMATIC_TEST_HOME"

// TestConstants is the test constants seam: a JSON object of "<module>.<CONSTANT>" overrides, never a setting. A
// caller's never reaches a test (Scrub drops it); Constants sets a test's own.
const TestConstants = "LOOMATIC_TEST_CONSTANTS"

// HeavyPrefix starts every lane-heavy variable (loomux's heavy package): a caller's never reaches a test.
const HeavyPrefix = "LANE_HEAVY_"

// SystemDirs and SbinDirs are the system directories SystemPath appends.
var (
	SystemDirs = []string{"/usr/bin", "/bin"}
	SbinDirs   = []string{"/usr/sbin", "/sbin"}
)

// CallerVariables are the caller's multiplexer session, harness homes, sources root and the test constants: never
// inherited (LOOMATIC_TEST_CONSTANTS among them; SOURCES_ROOT would point a clone test at the real clones: a test
// that needs one passes its own).
var CallerVariables = []string{
	"HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER", "REX_BIN_DIR",
	"REX_APP", "LOOMUX_BACKEND", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME",
	"LOOMATIC_TEST_CONSTANTS", "SOURCES_ROOT",
}

// harnessPrefixes begin the variables a harness session (Claude Code, Codex, Antigravity) sets for what it runs, with
// CLAUDECODE: a caller's never reaches a test, which reads them to tell the harness it runs below. A test sets its own.
var harnessPrefixes = []string{"CLAUDE_CODE_", "CODEX_", "ANTIGRAVITY_"}

// isHarnessVariable reports CLAUDECODE or a name that one of harnessPrefixes begins.
func isHarnessVariable(key string) bool {
	return key == "CLAUDECODE" || slices.ContainsFunc(harnessPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) })
}

// SecretVariables are the credentials the repository's code reads from the environment: a caller's (a lane's shell
// often exports them from ~/.config/zsh/secrets.zsh) never reaches a test, which could otherwise send a real one to a
// fake or print it. Scrub also drops any other *_TOKEN or *_API_KEY variable (isSecretVariable).
var SecretVariables = []string{
	"DISCORD_BOT_TOKEN",                         // tools/discord (loomcord)
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", // installer billing_config.py, pi_config.py
	"OPENROUTER_API_KEY", "OPENROUTER_ALT_API_KEY", "ZAI_API_KEY", // installer pi_config.py (Pi providers)
	"OPENAI_API_KEY",                    // tools/engram (never forwarded)
	"HF_TOKEN",                          // tools/gpu (gated Hugging Face repositories)
	"VAST_API_KEY", "CONTAINER_API_KEY", // tools/gpu Vast.ai launcher and its remote guard
	"NTFY_TOKEN",                  // tools/loomux (loomux-notify)
	"RAILWAY_API_TOKEN",           // dotfiles/codex config.local env_vars
	"CLAUDE_CODE_MESSAGING_TOKEN", // installer/checks/check_claude_runtime.py
	"GH_TOKEN", "GITHUB_TOKEN",    // the gh CLI the forge tooling runs
}

// isSecretVariable reports a credential: one of SecretVariables, or any name ending in _TOKEN or _API_KEY.
func isSecretVariable(key string) bool {
	return slices.Contains(SecretVariables, key) || strings.HasSuffix(key, "_TOKEN") || strings.HasSuffix(key, "_API_KEY")
}

// XDGVariables are the XDG base directories a caller (a CI runner) may set: they would point readers back at the
// real home.
var XDGVariables = []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"}

// SourceSettings are set for every test: no bytecode (the GPU kits' remote scripts some tests run with python3 leave
// no __pycache__ in the checkout), no global Git config, no Rex or Herdr agent setup, no terminal notice.
var SourceSettings = map[string]string{
	"PYTHONDONTWRITEBYTECODE":    "1",
	"GIT_CONFIG_GLOBAL":          "/dev/null",
	"LOOMATIC_REX_AGENT_SETUP":   "0",
	"LOOMATIC_HERDR_AGENT_SETUP": "0",
	"LOOMUX_NOTICE_TTY":          "none", // loomux's (#310)
}

// laneShimMarker marks a former lane's shim directory on PATH (lane_markers.SHIM_MARKER).
const laneShimMarker = "lane-shim.sh"

var (
	lanePrefixes = []string{"LOOMATIC_LANE", "DOTFILES_LANE"}
	guardHooks   = []string{"hook.loomatic-lane-guard.", "hook.dotfiles-lane-guard."}
)

// isLaneVariable reports LOOMATIC_LANE, every LOOMATIC_LANE_* variable and the former DOTFILES_LANE ones.
func isLaneVariable(key string) bool {
	for _, prefix := range lanePrefixes {
		if key == prefix || strings.HasPrefix(key, prefix+"_") {
			return true
		}
	}
	return false
}

func split(entry string) (string, string) {
	key, value, _ := strings.Cut(entry, "=")
	return key, value
}

// WithoutLaneMarkers returns environ (KEY=VALUE entries) without the lane variables, the PATH entries of a lane's
// shim directory and the lane guard's Git config pairs (GIT_CONFIG_KEY_n/VALUE_n, the others renumbered), as
// tests/pi-testkit's lane_markers.mjs does (TestGoAndNodeLaneMarkersAgree).
func WithoutLaneMarkers(environ []string) []string {
	env := map[string]string{}
	var order []string
	for _, entry := range environ {
		key, value := split(entry)
		if isLaneVariable(key) {
			continue
		}
		if _, seen := env[key]; !seen {
			order = append(order, key)
		}
		env[key] = value
	}
	if path, ok := env["PATH"]; ok {
		var kept []string
		for _, entry := range filepath.SplitList(path) {
			if entry != "" {
				if info, err := os.Stat(filepath.Join(entry, laneShimMarker)); err == nil && info.Mode().IsRegular() {
					continue
				}
			}
			kept = append(kept, entry)
		}
		env["PATH"] = strings.Join(kept, string(os.PathListSeparator))
	}
	if count, err := strconv.Atoi(env["GIT_CONFIG_COUNT"]); err == nil && count >= 0 && count <= 1000 {
		type pair struct {
			key, value       string
			hasKey, hasValue bool
		}
		var pairs []pair
		for index := range count {
			key, hasKey := env["GIT_CONFIG_KEY_"+strconv.Itoa(index)]
			value, hasValue := env["GIT_CONFIG_VALUE_"+strconv.Itoa(index)]
			if hasKey && hasGuardPrefix(key) {
				continue
			}
			pairs = append(pairs, pair{key, value, hasKey, hasValue})
		}
		for key := range env {
			if isGitConfigPair(key) {
				delete(env, key)
			}
		}
		if len(pairs) > 0 {
			env["GIT_CONFIG_COUNT"] = strconv.Itoa(len(pairs))
			for index, item := range pairs {
				if item.hasKey {
					env["GIT_CONFIG_KEY_"+strconv.Itoa(index)] = item.key
				}
				if item.hasValue {
					env["GIT_CONFIG_VALUE_"+strconv.Itoa(index)] = item.value
				}
			}
		} else {
			delete(env, "GIT_CONFIG_COUNT")
		}
	}
	return entries(env, order)
}

func hasGuardPrefix(key string) bool {
	for _, prefix := range guardHooks {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func isGitConfigPair(key string) bool {
	for _, prefix := range []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"} {
		if rest, ok := strings.CutPrefix(key, prefix); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

// entries returns env as KEY=VALUE entries: the keys of order first, in that order, then the others sorted.
func entries(env map[string]string, order []string) []string {
	result := make([]string, 0, len(env))
	done := map[string]bool{}
	for _, key := range order {
		if value, ok := env[key]; ok && !done[key] {
			result = append(result, key+"="+value)
			done[key] = true
		}
	}
	var rest []string
	for key := range env {
		if !done[key] {
			rest = append(rest, key)
		}
	}
	slices.Sort(rest)
	for _, key := range rest {
		result = append(result, key+"="+env[key])
	}
	return result
}

// Scrub returns the hermetic environment of environ: the source settings set, then the lane markers
// (WithoutLaneMarkers), the XDG base directories, every lane-heavy variable, the caller variables, a harness session's
// (isHarnessVariable) and the credentials (SecretVariables, any *_TOKEN or *_API_KEY) dropped.
// HOME is left as it is: Main and Env point it at a temporary home.
func Scrub(environ []string) []string {
	var env []string
	for _, entry := range environ {
		if _, set := SourceSettings[keyOf(entry)]; !set {
			env = append(env, entry)
		}
	}
	for _, key := range sortedKeys(SourceSettings) {
		env = append(env, key+"="+SourceSettings[key])
	}
	dropped := map[string]bool{}
	for _, key := range append(append([]string{}, XDGVariables...), CallerVariables...) {
		dropped[key] = true
	}
	var result []string
	for _, entry := range WithoutLaneMarkers(env) {
		key := keyOf(entry)
		if dropped[key] || strings.HasPrefix(key, HeavyPrefix) || isHarnessVariable(key) || isSecretVariable(key) {
			continue
		}
		result = append(result, entry)
	}
	return result
}

func keyOf(entry string) string {
	key, _ := split(entry)
	return key
}

func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// SystemPath returns a PATH of the given directories, then only the system ones (/usr/bin, /bin): what a test that
// starts fakes passes, never the caller's PATH.
func SystemPath(front ...string) string {
	return strings.Join(append(append([]string{}, front...), SystemDirs...), string(os.PathListSeparator))
}

// SystemPathSbin is SystemPath with the sbin directories after the system ones.
func SystemPathSbin(front ...string) string {
	return SystemPath(front...) + string(os.PathListSeparator) + strings.Join(SbinDirs, string(os.PathListSeparator))
}

// Home returns a new temporary home for one test, removed when it ends.
func Home(t testing.TB) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("gokit: resolve the temporary home: %v", err)
	}
	return home
}

// Env returns the hermetic environment (Scrub of this process's) for a process a test starts, with HOME and its
// LANE_HEAVY_DIR in a new temporary home (Home), LOOMATIC_TEST_HOME the run's (Main's, else that home), and the extra
// KEY=VALUE entries last (they win). It returns a new slice and changes no process state: safe with t.Parallel().
func Env(t testing.TB, extra ...string) []string {
	t.Helper()
	home := Home(t)
	marker := os.Getenv(TestHome)
	if marker == "" {
		marker = home
	}
	base := []string{"HOME=" + home, "LANE_HEAVY_DIR=" + filepath.Join(home, "lane-heavy"), TestHome + "=" + marker}
	return With(With(Scrub(os.Environ()), base...), extra...)
}

// Constants returns environ with overrides ("<module>.<CONSTANT>": value) set through the test constants seam: on
// top of those environ's TestConstants already sets, and with the test marker (environ's, else this process's). Its JSON
// has sorted keys.
func Constants(environ []string, overrides map[string]any) ([]string, error) {
	merged := map[string]any{}
	if current, ok := Lookup(environ, TestConstants); ok && current != "" {
		if err := json.Unmarshal([]byte(current), &merged); err != nil {
			return nil, fmt.Errorf("gokit: %s is no JSON object: %w", TestConstants, err)
		}
	}
	maps.Copy(merged, overrides)
	data, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	marker, ok := Lookup(environ, TestHome)
	if !ok || marker == "" {
		marker = os.Getenv(TestHome)
	}
	return With(environ, TestConstants+"="+string(data), TestHome+"="+marker), nil
}

// With returns environ with each KEY=VALUE entry of extra set (replacing that key's earlier entries, in environ and in
// extra: one entry per key of extra, its last).
func With(environ []string, extra ...string) []string {
	last := map[string]int{}
	for index, entry := range extra {
		last[keyOf(entry)] = index
	}
	var result []string
	for _, entry := range environ {
		if _, replaced := last[keyOf(entry)]; !replaced {
			result = append(result, entry)
		}
	}
	for index, entry := range extra {
		if last[keyOf(entry)] == index {
			result = append(result, entry)
		}
	}
	return result
}

// Lookup returns the value of key in environ and whether it is set (its last entry wins, as for exec.Cmd).
func Lookup(environ []string, key string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if k, v := split(entry); k == key {
			value, found = v, true
		}
	}
	return value, found
}

// goCaches returns GOCACHE and GOMODCACHE as KEY=VALUE entries for the caller's environ on goos, before Main moves
// HOME: each one environ sets as it is, else Go's default there (GOCACHE: the user cache directory's go-build,
// $HOME/Library/Caches on darwin, else $XDG_CACHE_HOME or $HOME/.cache; GOMODCACHE: the first GOPATH entry's pkg/mod,
// else $HOME/go/pkg/mod). A setting of the user's go env file is not read. Without HOME, none it would derive.
func goCaches(environ []string, goos string) []string {
	home, _ := Lookup(environ, "HOME")
	var entries []string
	if value, ok := Lookup(environ, "GOCACHE"); ok && value != "" {
		entries = append(entries, "GOCACHE="+value)
	} else if cache, ok := Lookup(environ, "XDG_CACHE_HOME"); goos != "darwin" && ok && filepath.IsAbs(cache) {
		entries = append(entries, "GOCACHE="+filepath.Join(cache, "go-build"))
	} else if home != "" && goos == "darwin" {
		entries = append(entries, "GOCACHE="+filepath.Join(home, "Library/Caches/go-build"))
	} else if home != "" {
		entries = append(entries, "GOCACHE="+filepath.Join(home, ".cache/go-build"))
	}
	if value, ok := Lookup(environ, "GOMODCACHE"); ok && value != "" {
		entries = append(entries, "GOMODCACHE="+value)
	} else if path, ok := Lookup(environ, "GOPATH"); ok && path != "" {
		entries = append(entries, "GOMODCACHE="+filepath.Join(filepath.SplitList(path)[0], "pkg/mod"))
	} else if home != "" {
		entries = append(entries, "GOMODCACHE="+filepath.Join(home, "go/pkg/mod"))
	}
	return entries
}

// GoTelemetryDir is the go command's telemetry directory for tests (TEST_TELEMETRY_DIR: cmd/go, compile, link, vet
// and asm read it through cmd/internal/telemetry in place of the user configuration directory's go/telemetry). Main
// points it at a directory of the run, outside every home, whose mode file says off: a real go a test starts then
// writes no telemetry and starts no telemetry child. Otherwise every go command but `go telemetry off` writes under
// $HOME/.config/go/telemetry and leaves a detached child writing there after it exits, which races the removal of a
// temporary home ("directory not empty", #340).
const GoTelemetryDir = "TEST_TELEMETRY_DIR"

// GoTelemetry is the run's GoTelemetryDir entry (KEY=VALUE), for an environment a test builds from scratch to start a
// real go: Env and this process's environment already carry it.
func GoTelemetry() string {
	return GoTelemetryDir + "=" + os.Getenv(GoTelemetryDir)
}

// GoTelemetryIn returns the go telemetry directories a go started with HOME at home would write without
// GoTelemetryDir (the user configuration directory's go/telemetry: ~/.config on Linux, ~/Library/Application Support
// on darwin) that exist.
func GoTelemetryIn(home string) []string {
	var found []string
	for _, config := range []string{".config", "Library/Application Support"} {
		dir := filepath.Join(home, config, "go/telemetry")
		if _, err := os.Lstat(dir); err == nil {
			found = append(found, dir)
		}
	}
	return found
}

// NoGoTelemetry fails the test when a go it started with HOME at home wrote telemetry there (GoTelemetryIn): the
// telemetry child that goes with it would race the home's removal.
func NoGoTelemetry(t testing.TB, home string) {
	t.Helper()
	if found := GoTelemetryIn(home); len(found) > 0 {
		t.Errorf("a go wrote telemetry into the test home: %s", strings.Join(found, ", "))
	}
}

// tempDir is a new owner-only directory of the system's temporary directory, its symbolic links resolved.
func tempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// Main runs a package's tests in the hermetic environment: the process environment scrubbed (Scrub), HOME,
// LOOMATIC_TEST_HOME and LANE_HEAVY_DIR in a temporary home made for the run and removed after it, the go telemetry
// off in a directory of the run (GoTelemetryDir), Go's caches the caller's (goCaches), and in a -race build the race
// detector's exit pause off for the processes it starts (RaceExit). It returns the exit code for os.Exit.
func Main(m *testing.M) int {
	home, err := tempDir("loomatic-test-home-")
	if err != nil {
		os.Stderr.WriteString("gokit: cannot make the temporary home: " + err.Error() + "\n")
		return 1
	}
	defer os.RemoveAll(home)
	telemetry, err := tempDir("loomatic-go-telemetry-")
	if err == nil {
		defer os.RemoveAll(telemetry)
		err = os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off"), 0o600)
	}
	if err != nil {
		os.Stderr.WriteString("gokit: cannot turn the go telemetry off: " + err.Error() + "\n")
		return 1
	}
	caches := goCaches(os.Environ(), runtime.GOOS)
	if err := apply(RaceExit(With(Scrub(os.Environ()), append(caches, "HOME="+home, TestHome+"="+home,
		"LANE_HEAVY_DIR="+filepath.Join(home, "lane-heavy"), GoTelemetryDir+"="+telemetry)...), raceEnabled)); err != nil {
		os.Stderr.WriteString("gokit: cannot set the hermetic environment: " + err.Error() + "\n")
		return 1
	}
	return m.Run()
}

// RaceAtExit is the race detector's option for its pause at a clean exit: a binary built with -race that exits 0
// sleeps atexit_sleep_ms (1000 by default) for its other threads' race reports. A test binary that starts itself as
// its fakes and commands (the lane package's thousands of children) spent most of its -race run in that sleep (#425:
// the go-loomux-lane-race job passed its 100 minutes).
const RaceAtExit = "atexit_sleep_ms"

// RaceExit returns environ with the race detector's exit pause off (GORACE gets atexit_sleep_ms=0 before the caller's
// own options: the runtime takes the last of an option, so the caller's choice wins however it is written) when race
// is set (this binary is built with -race) and the caller's GORACE does not choose one; it returns environ unchanged
// otherwise. A race found still fails the child (its exit code 66); only the wait for a report another thread may be
// writing as the process exits goes. Main applies it, so every process a test starts with this process's environment
// (Env included) inherits it.
func RaceExit(environ []string, race bool) []string {
	if !race {
		return environ
	}
	options, _ := Lookup(environ, "GORACE")
	if slices.Contains(raceOptions(options), RaceAtExit) {
		return environ
	}
	return With(environ, "GORACE="+strings.TrimSpace(RaceAtExit+"=0 "+options))
}

// raceOptions are the names of GORACE's options, read as the race runtime's flag parser reads them: options separated
// by spaces, tabs, newlines, commas or colons, each name=value, a value in single or double quotes running to its
// closing quote. It stops at what that parser refuses (the child then dies on it, whatever RaceExit adds).
func raceOptions(options string) []string {
	separator := func(c byte) bool { return strings.IndexByte(" \t\n\r,:", c) >= 0 }
	var names []string
	for at := 0; ; {
		for at < len(options) && separator(options[at]) {
			at++
		}
		if at == len(options) {
			return names
		}
		start := at
		for at < len(options) && options[at] != '=' && !separator(options[at]) {
			at++
		}
		if at == len(options) || options[at] != '=' {
			return names
		}
		names = append(names, options[start:at])
		at++
		if at < len(options) && (options[at] == '\'' || options[at] == '"') {
			end := strings.IndexByte(options[at+1:], options[at])
			if end < 0 {
				return names
			}
			at += end + 2
			continue
		}
		for at < len(options) && !separator(options[at]) {
			at++
		}
	}
}

// apply makes environ this process's whole environment.
func apply(environ []string) error {
	os.Clearenv()
	for _, entry := range environ {
		key, value := split(entry)
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	return nil
}

// ReadTOML decodes the TOML file at path into v, failing the test on an error or an undecoded key (a misspelled
// field would otherwise be ignored).
func ReadTOML(t testing.TB, path string, v any) {
	t.Helper()
	meta, err := toml.DecodeFile(path, v)
	if err != nil {
		t.Fatalf("gokit: read %s: %v", path, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		t.Fatalf("gokit: %s has keys the value does not decode: %v", path, undecoded)
	}
}

// Module is the repository's Go module path (go.mod's module line): RepoPath finds the checkout by it.
const Module = "github.com/whirmill/loomatic"

// RepoPath returns the absolute path of rel (slash-separated, relative to the repository root) in the checkout the
// test runs from: the nearest directory above the working directory (a package's, under go test) whose go.mod
// declares Module. It is the one way a Go suite reads a file of the repository in place, so tests/repo/ci_paths_test.go
// (GO_DOC_READ) sees a suite's doc reads and puts the docs in its unit's CI closure: write rel as one literal.
func RepoPath(t testing.TB, rel string) string {
	t.Helper()
	if filepath.IsAbs(rel) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		t.Fatalf("gokit: RepoPath(%q): not a path inside the repository", rel)
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("gokit: RepoPath: the working directory: %v", err)
	}
	for {
		if data, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && declares(string(data), Module) {
			return filepath.Join(dir, filepath.FromSlash(rel))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("gokit: RepoPath(%q): no go.mod of %s above the working directory", rel, Module)
		}
		dir = parent
	}
}

// declares reports whether a go.mod's text declares module path.
func declares(gomod, path string) bool {
	for _, line := range strings.Split(gomod, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "module" && strings.Trim(fields[1], `"`) == path {
			return true
		}
	}
	return false
}

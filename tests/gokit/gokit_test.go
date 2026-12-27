package gokit

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

func TestScrub(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		absent  []string
		want    map[string]string
	}{
		{
			name: "drops the caller's multiplexer session, harness homes and test constants",
			environ: []string{"REX_BLOCK=block:1", "REX_SESSION=s", "REX_SERVER=unix:///x", "REX_BIN_DIR=/x",
				"REX_APP=/x", "HERDR_ENV=1", "HERDR_SOCKET_PATH=/x", "HERDR_PANE_ID=p", "LOOMUX_BACKEND=rex",
				"CODEX_HOME=/x", "CLAUDE_CONFIG_DIR=/x", "PI_CODING_AGENT_DIR=/x", "PI_ENGRAM_HOME=/x",
				"LOOMATIC_TEST_CONSTANTS={}", "KEEP=1"},
			absent: CallerVariables,
			want:   map[string]string{"KEEP": "1"},
		},
		{
			name: "drops what a harness session sets for the commands it runs",
			environ: []string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=s", "CLAUDE_CODE_ENTRYPOINT=cli", "CODEX_THREAD_ID=t",
				"CODEX_SANDBOX=x", "ANTIGRAVITY_CONVERSATION_ID=c", "ANTIGRAVITY_AGENT=1", "CLAUDECODER=1", "MY_CODEX_HOME=/x"},
			absent: []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT", "CODEX_THREAD_ID", "CODEX_SANDBOX",
				"ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_AGENT"},
			want: map[string]string{"CLAUDECODER": "1", "MY_CODEX_HOME": "/x"},
		},
		{
			name:    "drops the caller's sources root: a clone test never reaches the real clones",
			environ: []string{"SOURCES_ROOT=/Volumes/Sources", "KEEP=1"},
			absent:  []string{"SOURCES_ROOT"},
			want:    map[string]string{"KEEP": "1"},
		},
		{
			name: "drops the credentials the repository reads and any other *_TOKEN or *_API_KEY",
			environ: append(prefixed(SecretVariables, "=secret"), "SOME_SERVICE_TOKEN=x", "OTHER_API_KEY=y",
				"TOKENIZERS_PARALLELISM=false", "KEY_FILE=/x", "TOKEN_COUNT=3"),
			absent: append(append([]string{}, SecretVariables...), "SOME_SERVICE_TOKEN", "OTHER_API_KEY"),
			want:   map[string]string{"TOKENIZERS_PARALLELISM": "false", "KEY_FILE": "/x", "TOKEN_COUNT": "3"},
		},
		{
			name: "drops the lane markers, former ones included",
			environ: []string{"LOOMATIC_LANE=go", "LOOMATIC_LANE_ROLE=writer", "DOTFILES_LANE=x",
				"DOTFILES_LANE_SHIMS=/x", "LOOMATIC_LANEX=kept"},
			absent: []string{"LOOMATIC_LANE", "LOOMATIC_LANE_ROLE", "DOTFILES_LANE", "DOTFILES_LANE_SHIMS"},
			want:   map[string]string{"LOOMATIC_LANEX": "kept"},
		},
		{
			name:    "drops the XDG base directories and every lane-heavy variable",
			environ: []string{"XDG_CONFIG_HOME=/x", "XDG_DATA_HOME=/x", "XDG_STATE_HOME=/x", "XDG_CACHE_HOME=/x", "LANE_HEAVY_DIR=/x", "LANE_HEAVY_SLOT=1"},
			absent:  []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "LANE_HEAVY_DIR", "LANE_HEAVY_SLOT"},
		},
		{
			name:    "sets the source settings over the caller's",
			environ: []string{"GIT_CONFIG_GLOBAL=/home/me/.gitconfig", "LOOMUX_NOTICE_TTY=/dev/tty"},
			want:    SourceSettings,
		},
		{
			name: "drops only the lane guard's Git config pairs and renumbers the rest",
			environ: []string{"GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=hook.loomatic-lane-guard.command",
				"GIT_CONFIG_VALUE_0=guard", "GIT_CONFIG_KEY_1=core.pager", "GIT_CONFIG_VALUE_1=cat",
				"GIT_CONFIG_KEY_2=hook.dotfiles-lane-guard.event", "GIT_CONFIG_VALUE_2=pre-commit"},
			absent: []string{"GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1", "GIT_CONFIG_KEY_2", "GIT_CONFIG_VALUE_2"},
			want:   map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "core.pager", "GIT_CONFIG_VALUE_0": "cat"},
		},
		{
			name:    "drops the count when only guard pairs were set",
			environ: []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=hook.loomatic-lane-guard.command", "GIT_CONFIG_VALUE_0=guard"},
			absent:  []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := Scrub(test.environ)
			for _, key := range test.absent {
				if value, ok := Lookup(got, key); ok {
					t.Errorf("%s=%s survived", key, value)
				}
			}
			for key, want := range test.want {
				if value, _ := Lookup(got, key); value != want {
					t.Errorf("%s = %q, want %q", key, value, want)
				}
			}
		})
	}
}

// prefixed is each name with suffix appended (KEY=value entries).
func prefixed(names []string, suffix string) []string {
	out := make([]string, len(names))
	for index, name := range names {
		out[index] = name + suffix
	}
	return out
}

// A credential the caller exports never reaches a started process either.
func TestEnvCarriesNoCredential(t *testing.T) {
	t.Setenv("DISCORD_BOT_TOKEN", "caller-secret")
	for _, entry := range Env(t) {
		if strings.HasPrefix(entry, "DISCORD_BOT_TOKEN=") {
			t.Fatalf("Env kept the caller's %s", entry)
		}
	}
	// A test's own fake credential, given explicitly, is kept (applied after the scrub).
	if got, ok := Lookup(Env(t, "DISCORD_BOT_TOKEN=fake"), "DISCORD_BOT_TOKEN"); !ok || got != "fake" {
		t.Fatalf("Env(t, \"DISCORD_BOT_TOKEN=fake\") gave %q, %v; want the fake", got, ok)
	}
}

func TestScrubDropsALaneShimDirectoryFromPath(t *testing.T) {
	shims, other := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(shims, laneShimMarker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	path := strings.Join([]string{shims, other, shims, "/usr/bin"}, string(os.PathListSeparator))
	got, _ := Lookup(Scrub([]string{"PATH=" + path}), "PATH")
	if want := strings.Join([]string{other, "/usr/bin"}, string(os.PathListSeparator)); got != want {
		t.Fatalf("PATH = %q, want %q", got, want)
	}
}

func TestSystemPath(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want []string
	}{
		{"system directories only", SystemPath(), []string{"/usr/bin", "/bin"}},
		{"the given directories first", SystemPath("/fakes", "/more"), []string{"/fakes", "/more", "/usr/bin", "/bin"}},
		{"sbin after the system directories", SystemPathSbin("/fakes"), []string{"/fakes", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := filepath.SplitList(test.got); !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestMainIsolatesThePackagesRun(t *testing.T) {
	home := os.Getenv("HOME")
	if home == "" || os.Getenv(TestHome) != home {
		t.Fatalf("HOME %q is not the run's temporary home %q", home, os.Getenv(TestHome))
	}
	if !strings.HasPrefix(filepath.Base(home), "loomatic-test-home-") {
		t.Fatalf("HOME %q is not a temporary home", home)
	}
	if got := os.Getenv("LANE_HEAVY_DIR"); got != filepath.Join(home, "lane-heavy") {
		t.Fatalf("LANE_HEAVY_DIR = %q", got)
	}
	for _, key := range append(append([]string{}, CallerVariables...), XDGVariables...) {
		if value, ok := os.LookupEnv(key); ok {
			t.Errorf("%s=%s reached the tests", key, value)
		}
	}
	for key, want := range SourceSettings {
		if got := os.Getenv(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

// A real go a test starts, with Env's home or a from-scratch environment with GoTelemetry, writes no telemetry into
// the home (its telemetry child would race the home's removal, #340) nor into the run's telemetry directory.
func TestARealGoWritesNoTelemetryIntoATestHome(t *testing.T) {
	goBinary, err := exec.LookPath("go")
	if err != nil {
		goBinary = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	telemetry := os.Getenv(GoTelemetryDir)
	if telemetry == "" || strings.HasPrefix(telemetry, os.Getenv("HOME")+string(filepath.Separator)) {
		t.Fatalf("%s %q is not a directory of the run outside its home", GoTelemetryDir, telemetry)
	}
	if mode, err := os.ReadFile(filepath.Join(telemetry, "mode")); err != nil || string(mode) != "off" {
		t.Fatalf("the run's go telemetry mode: %q %v", mode, err)
	}
	scratch := Home(t)
	for name, env := range map[string][]string{
		"Env":          Env(t, "PATH="+SystemPath()),
		"from scratch": {"HOME=" + scratch, "PATH=" + SystemPath(), "GOTOOLCHAIN=local", GoTelemetry()},
	} {
		home, _ := Lookup(env, "HOME")
		command := exec.Command(goBinary, "env", "GOVERSION")
		command.Env, command.Dir = env, home
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s: go env: %v\n%s", name, err, output)
		}
		if found := GoTelemetryIn(home); len(found) > 0 {
			t.Errorf("%s: a real go wrote telemetry into the test home: %v", name, found)
		}
	}
	if entries, err := os.ReadDir(telemetry); err != nil || len(entries) != 1 || entries[0].Name() != "mode" {
		t.Errorf("the run's telemetry directory holds more than its mode: %v %v", entries, err)
	}
}

func TestGoTelemetryInFindsTheUserConfigurationDirectorysTelemetry(t *testing.T) {
	home := Home(t)
	if found := GoTelemetryIn(home); found != nil {
		t.Fatalf("an empty home: %v", found)
	}
	var want []string
	for _, config := range []string{".config", "Library/Application Support"} {
		dir := filepath.Join(home, config, "go/telemetry")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		want = append(want, dir)
		if found := GoTelemetryIn(home); !slices.Equal(found, want) {
			t.Fatalf("found %v, want %v", found, want)
		}
	}
}

func TestEnvGivesAStartedProcessItsOwnHome(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:caller")
	env := Env(t, "EXTRA=1", "PATH="+SystemPath())
	cmd := exec.Command("/bin/sh", "-c", `printf '%s|%s|%s|%s' "$HOME" "${REX_BLOCK-unset}" "$EXTRA" "$PATH"`)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(out), "|")
	if len(parts) != 4 {
		t.Fatalf("output %q", out)
	}
	if parts[0] == os.Getenv("HOME") || !filepath.IsAbs(parts[0]) {
		t.Errorf("HOME %q is not a home of its own", parts[0])
	}
	if info, err := os.Stat(parts[0]); err != nil || !info.IsDir() {
		t.Errorf("HOME %q is no directory: %v", parts[0], err)
	}
	if parts[1] != "unset" || parts[2] != "1" || parts[3] != SystemPath() {
		t.Errorf("REX_BLOCK %q, EXTRA %q, PATH %q", parts[1], parts[2], parts[3])
	}
}

func TestEnvIsParallelSafeAndCarriesTheRunsMarker(t *testing.T) {
	t.Parallel()
	first, second := Env(t), Env(t)
	firstHome, _ := Lookup(first, "HOME")
	secondHome, _ := Lookup(second, "HOME")
	if firstHome == secondHome {
		t.Fatal("two calls share a home")
	}
	if marker, _ := Lookup(first, TestHome); marker != os.Getenv(TestHome) || marker == "" {
		t.Fatalf("%s = %q, want the run's %q", TestHome, marker, os.Getenv(TestHome))
	}
	if heavy, _ := Lookup(first, "LANE_HEAVY_DIR"); heavy != filepath.Join(firstHome, "lane-heavy") {
		t.Fatalf("LANE_HEAVY_DIR = %q", heavy)
	}
}

func TestConstantsMergeOverTheEnvironmentsOwn(t *testing.T) {
	env, err := Constants([]string{TestConstants + `={"mux.A": 1, "mux.B": 2}`, TestHome + "=/run"},
		map[string]any{"mux.B": 3, "lane.C": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Lookup(env, TestConstants); got != `{"lane.C":"x","mux.A":1,"mux.B":3}` {
		t.Fatalf("%s = %s", TestConstants, got)
	}
	if got, _ := Lookup(env, TestHome); got != "/run" {
		t.Fatalf("%s = %s", TestHome, got)
	}
	// Without a marker of its own the environment gets the run's (Main's).
	env, err = Constants(nil, map[string]any{"a.B": true})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := Lookup(env, TestHome); got != os.Getenv(TestHome) {
		t.Fatalf("%s = %s", TestHome, got)
	}
	if _, err := Constants([]string{TestConstants + "=[1]"}, nil); err == nil {
		t.Fatal("a constants value that is no object was accepted")
	}
}

func TestWithReplacesEarlierEntries(t *testing.T) {
	got := With([]string{"A=1", "B=2", "A=3"}, "A=4", "C=5")
	if want := []string{"B=2", "A=4", "C=5"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestWithAndEnvKeepOneEntryPerKey(t *testing.T) {
	got := With([]string{"A=1"}, "B=1", "A=2", "B=3")
	if want := []string{"A=2", "B=3"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	env := Env(t, "HOME=/custom", "EXTRA=1")
	for _, key := range []string{"HOME", "EXTRA", "LANE_HEAVY_DIR"} {
		count := 0
		for _, entry := range env {
			if strings.HasPrefix(entry, key+"=") {
				count++
			}
		}
		if count != 1 {
			t.Errorf("%s: %d entries in %q", key, count, env)
		}
	}
	if home, _ := Lookup(env, "HOME"); home != "/custom" {
		t.Errorf("HOME = %q, want the extra entry's", home)
	}
}

func TestGoCachesFollowGosDefaults(t *testing.T) {
	tests := []struct {
		environ []string
		goos    string
		want    []string
	}{
		{[]string{"HOME=/h"}, "darwin", []string{"GOCACHE=/h/Library/Caches/go-build", "GOMODCACHE=/h/go/pkg/mod"}},
		{[]string{"HOME=/h"}, "linux", []string{"GOCACHE=/h/.cache/go-build", "GOMODCACHE=/h/go/pkg/mod"}},
		{[]string{"HOME=/h", "XDG_CACHE_HOME=/x", "GOPATH=/p:/q"}, "linux",
			[]string{"GOCACHE=/x/go-build", "GOMODCACHE=/p/pkg/mod"}},
		{[]string{"HOME=/h", "XDG_CACHE_HOME=/x"}, "darwin", []string{"GOCACHE=/h/Library/Caches/go-build",
			"GOMODCACHE=/h/go/pkg/mod"}},
		{[]string{"HOME=/h", "GOCACHE=/c", "GOMODCACHE=/m", "GOPATH=/p"}, "linux", []string{"GOCACHE=/c", "GOMODCACHE=/m"}},
		{nil, "linux", nil},
	}
	for _, test := range tests {
		if got := goCaches(test.environ, test.goos); !slices.Equal(got, test.want) {
			t.Errorf("%q on %s: %q, want %q", test.environ, test.goos, got, test.want)
		}
	}
}

func TestMainKeepsTheCallersGoCaches(t *testing.T) {
	home := os.Getenv("HOME")
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		value := os.Getenv(key)
		if !filepath.IsAbs(value) || strings.HasPrefix(value, home+string(filepath.Separator)) {
			t.Errorf("%s = %q, want the caller's cache (absolute, outside the temporary home %q)", key, value, home)
		}
	}
}

func TestReadTOML(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "unit.toml")
	if err := os.WriteFile(good, []byte("uses = [\"mux\"]\nreads = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var unit struct {
		Uses  []string `toml:"uses"`
		Reads []string `toml:"reads"`
	}
	ReadTOML(t, good, &unit)
	if !slices.Equal(unit.Uses, []string{"mux"}) || len(unit.Reads) != 0 {
		t.Fatalf("decoded %+v", unit)
	}

	tests := []struct{ name, content string }{
		{"a syntax error", "uses = [\n"},
		{"a key the value does not decode", "uses = []\nreed = []\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(dir, "bad.toml")
			if err := os.WriteFile(path, []byte(test.content), 0o644); err != nil {
				t.Fatal(err)
			}
			probe := &recorder{TB: t}
			func() {
				defer func() { _ = recover() }()
				var target struct {
					Uses []string `toml:"uses"`
				}
				ReadTOML(probe, path, &target)
			}()
			if !probe.failed {
				t.Fatal("ReadTOML accepted it")
			}
		})
	}
}

// recorder records a Fatalf instead of ending the test, so a failure of the code under test can be asserted.
type recorder struct {
	testing.TB
	failed bool
}

func (r *recorder) Helper() {}

func (r *recorder) Fatalf(string, ...any) {
	r.failed = true
	panic("fatal")
}

func TestRepoPathFindsTheCheckoutFromAPackageDirectory(t *testing.T) {
	path := RepoPath(t, "docs/loomux.md")
	if !filepath.IsAbs(path) || !strings.HasSuffix(filepath.ToSlash(path), "/docs/loomux.md") {
		t.Fatalf("RepoPath = %q", path)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(path)), "go.mod"))
	if err != nil || !declares(string(data), Module) {
		t.Fatalf("the root RepoPath found has no go.mod of %s: %v", Module, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("docs/loomux.md not found in the checkout: %v", err)
	}
}

func TestRepoPathSkipsAnotherModulesGoMod(t *testing.T) {
	// A nested go.mod of another module (a fixture's) is not the repository's root: the walk goes on above it.
	root := Home(t)
	write := func(rel, text string) {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "// the repository\nmodule \"github.com/whirmill/loomatic\"\n\ngo 1.27\n")
	write("fixture/go.mod", "module example.com/other\n")
	write("fixture/pkg/x_test.go", "package pkg\n")
	t.Chdir(filepath.Join(root, "fixture/pkg"))
	if got, want := RepoPath(t, "docs/loomux.md"), filepath.Join(root, "docs", "loomux.md"); got != want {
		t.Fatalf("RepoPath = %q, want %q", got, want)
	}
}

// fatalRecorder is a testing.TB whose Fatalf records the message and stops the goroutine as t.Fatalf would.
type fatalRecorder struct {
	testing.TB
	message string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestRepoPathRefusesAPathOutsideTheRepositoryAndAMissingCheckout(t *testing.T) {
	fails := func(rel string) string {
		recorder := &fatalRecorder{TB: t}
		done := make(chan struct{})
		go func() { defer close(done); RepoPath(recorder, rel) }()
		<-done
		return recorder.message
	}
	for _, rel := range []string{"../outside", "/etc/passwd", "docs/../../x"} {
		if message := fails(rel); !strings.Contains(message, "not a path inside the repository") {
			t.Errorf("RepoPath(%q) message %q", rel, message)
		}
	}
	t.Chdir(Home(t))
	if message := fails("docs/loomux.md"); !strings.Contains(message, "no go.mod of github.com/whirmill/loomatic") {
		t.Errorf("outside a checkout: %q", message)
	}
}

// A -race build turns the race detector's exit pause off for what it starts, before the caller's own options and never
// over the caller's choice, however its GORACE separates or quotes them (as the race runtime reads it: a quoted value
// is no option, the last of an option wins); any other build leaves GORACE alone.
func TestRaceExitTurnsTheExitPauseOffOnlyInARaceBuild(t *testing.T) {
	for _, test := range []struct {
		name    string
		environ []string
		race    bool
		want    []string
	}{
		{"not a race build", []string{"A=1"}, false, []string{"A=1"}},
		{"not a race build, caller's GORACE", []string{"GORACE=halt_on_error=1"}, false, []string{"GORACE=halt_on_error=1"}},
		{"no GORACE", []string{"A=1"}, true, []string{"A=1", "GORACE=atexit_sleep_ms=0"}},
		{"empty GORACE", []string{"GORACE="}, true, []string{"GORACE=atexit_sleep_ms=0"}},
		{"caller's options kept", []string{"GORACE=halt_on_error=1", "B=2"}, true,
			[]string{"B=2", "GORACE=atexit_sleep_ms=0 halt_on_error=1"}},
		{"caller's pause kept", []string{"GORACE=log_path=/tmp/r atexit_sleep_ms=50"}, true,
			[]string{"GORACE=log_path=/tmp/r atexit_sleep_ms=50"}},
		{"caller's pause after a comma", []string{"GORACE=halt_on_error=1,atexit_sleep_ms=50"}, true,
			[]string{"GORACE=halt_on_error=1,atexit_sleep_ms=50"}},
		{"caller's pause after a colon", []string{"GORACE=halt_on_error=1:atexit_sleep_ms=50"}, true,
			[]string{"GORACE=halt_on_error=1:atexit_sleep_ms=50"}},
		{"caller's pause after a tab", []string{"GORACE=halt_on_error=1\tatexit_sleep_ms=50"}, true,
			[]string{"GORACE=halt_on_error=1\tatexit_sleep_ms=50"}},
		{"caller's pause right after a quoted value", []string{"GORACE=log_path='/tmp/r'atexit_sleep_ms=50"}, true,
			[]string{"GORACE=log_path='/tmp/r'atexit_sleep_ms=50"}},
		{"a pause inside a quoted value is no option", []string{`GORACE=log_path="/tmp/r,atexit_sleep_ms=50"`}, true,
			[]string{`GORACE=atexit_sleep_ms=0 log_path="/tmp/r,atexit_sleep_ms=50"`}},
		{"a value that only starts like the option", []string{"GORACE=halt_on_error=atexit_sleep_ms=50"}, true,
			[]string{"GORACE=atexit_sleep_ms=0 halt_on_error=atexit_sleep_ms=50"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := RaceExit(test.environ, test.race); !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

// Main applies RaceExit: in a -race build (go test -race ./tests/gokit), every process a test starts gets a GORACE
// that sets the exit pause; a child of this binary that exits 0 then ends without the 1 s sleep.
func TestMainTurnsTheRaceExitPauseOffForWhatATestStarts(t *testing.T) {
	if raceEnabled && !slices.Contains(raceOptions(os.Getenv("GORACE")), RaceAtExit) {
		t.Fatalf("a -race build's GORACE %q sets no %s", os.Getenv("GORACE"), RaceAtExit)
	}
	if got, _ := Lookup(Env(t), "GORACE"); got != os.Getenv("GORACE") {
		t.Fatalf("Env's GORACE %q, not the run's %q", got, os.Getenv("GORACE"))
	}
}

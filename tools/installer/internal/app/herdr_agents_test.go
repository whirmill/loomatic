package app

// test_herdr_agent_setup.py: the herdr component's `herdr integration install` step. A fake herdr on PATH answers
// `integration status` from $FAKE_HERDR_STATUS and records every call (its arguments, the HOME it saw and the leaked
// harness variables); `integration install` writes a marker file and exits $FAKE_HERDR_INSTALL_EXIT.

import (
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/herdragents"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const fakeHerdr = `#!/bin/sh
leaked=""
[ -n "${CLAUDE_CONFIG_DIR+x}" ] && leaked="CLAUDE_CONFIG_DIR"
[ -n "${CODEX_HOME+x}" ] && leaked="$leaked CODEX_HOME"
printf '%s|%s|%s\n' "$*" "$HOME" "$leaked" >> "$FAKE_HERDR_LOG"
if [ "$1 $2" = "integration status" ]; then
  printf '%s\n' "$FAKE_HERDR_STATUS"
  exit "${FAKE_HERDR_STATUS_EXIT:-0}"
fi
if [ "$1 $2" = "integration install" ]; then
  printf x > "$HOME/installed-$3"
  exit "${FAKE_HERDR_INSTALL_EXIT:-0}"
fi
exit 0
`

const herdrStatus = `pi: not installed (/h/.pi/agent/extensions/herdr-agent-state.ts)
omp: not installed (/h/.omp/agent/extensions/herdr-omp-agent-state.ts)
claude: current (v11) (/h/.claude/hooks/herdr-agent-state.sh)
codex: outdated (v9) (/h/.codex/herdr-agent-state.sh)
antigravity-cli: not installed (/h/.gemini/config/hooks/herdr-agent-state.sh)
letta (experimental): not installed (/h/.letta/hooks/herdr-agent-session.sh)`

type herdrFixture struct {
	home, log string
}

type herdrCall struct{ argv, home, leaked string }

func newHerdrFixture(t *testing.T) *herdrFixture {
	root := tempHome(t)
	f := &herdrFixture{filepath.Join(root, "home"), filepath.Join(root, "calls.log")}
	for _, h := range harness.Harnesses { // every default harness set up here
		if err := os.MkdirAll(filepath.Join(f.home, h.HerdrHome), 0o777); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(root, "fake-bin/herdr"), []byte(fakeHerdr), 0o755)
	t.Setenv("PATH", gokit.SystemPath(filepath.Join(root, "fake-bin")))
	t.Setenv("FAKE_HERDR_LOG", f.log)
	t.Setenv("FAKE_HERDR_STATUS", herdrStatus)
	t.Setenv("CODEX_HOME", filepath.Join(root, "elsewhere"))
	t.Setenv("LOOMATIC_PROBE_TIMEOUT", "20")
	for _, name := range []string{"FAKE_HERDR_STATUS_EXIT", "FAKE_HERDR_INSTALL_EXIT", "CLAUDE_CONFIG_DIR",
		herdragents.Switch} {
		unsetenv(t, name)
	}
	return f
}

// unsetenv removes name for the test, restoring it after.
func unsetenv(t *testing.T, name string) {
	t.Helper()
	if value, ok := os.LookupEnv(name); ok {
		t.Cleanup(func() { os.Setenv(name, value) })
	}
	os.Unsetenv(name)
}

func (f *herdrFixture) setup(t *testing.T, dryRun bool) string {
	a := newTestApp(t, fixtureRepo(t), f.home, dryRun, nil)
	if err := a.SetupHerdrAgents(); err != nil {
		t.Fatal(err)
	}
	return a.out.String()
}

func (f *herdrFixture) calls() []herdrCall {
	data, err := os.ReadFile(f.log)
	if err != nil {
		return nil
	}
	var out []herdrCall
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		parts := strings.SplitN(line, "|", 3)
		out = append(out, herdrCall{parts[0], parts[1], strings.TrimSpace(parts[2])})
	}
	return out
}

func (f *herdrFixture) argvs() []string {
	var out []string
	for _, call := range f.calls() {
		out = append(out, call.argv)
	}
	return out
}

func logLines(output string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, "[bootstrap] $") {
			out = append(out, line)
		}
	}
	return out
}

func TestInstallsOnlyWhatIsMissingOrOutdatedForTheHarnessesHere(t *testing.T) {
	f := newHerdrFixture(t)
	output := f.setup(t, false)
	if got := f.argvs(); !reflect.DeepEqual(got, []string{"integration status", "integration install codex",
		"integration install pi", "integration install antigravity-cli"}) {
		t.Fatalf("calls %v", got)
	}
	for _, call := range f.calls() {
		if call.home != f.home || call.leaked != "" {
			t.Fatalf("call %+v", call)
		}
	}
	if got := logLines(output); !reflect.DeepEqual(got, []string{"[bootstrap] Herdr agent setup: installed codex, pi, " +
		"antigravity-cli; Codex asks once to review the new hook, and approving it is yours"}) {
		t.Fatalf("output %q", got)
	}
	// A harness not set up here gets nothing; every current one is never rewritten.
	os.Remove(f.log)
	if err := os.Remove(filepath.Join(f.home, ".gemini/config")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_HERDR_STATUS", strings.ReplaceAll(strings.ReplaceAll(herdrStatus, "outdated (v9)", "current (v10)"),
		"pi: not installed", "pi: current (v9)"))
	if got := logLines(f.setup(t, false)); !reflect.DeepEqual(got, []string{"[bootstrap] Herdr agent setup: nothing to " +
		"do (each harness here has Herdr's current integration)"}) {
		t.Fatalf("output %q", got)
	}
	if got := f.argvs(); !reflect.DeepEqual(got, []string{"integration status"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestStatusLinesParseWithAndWithoutVersions(t *testing.T) {
	f := newHerdrFixture(t)
	if got := herdragents.States(herdrStatus); !reflect.DeepEqual(got, map[string]string{"pi": "not installed",
		"omp": "not installed", "claude": "current", "codex": "outdated", "antigravity-cli": "not installed",
		"letta": "not installed"}) {
		t.Fatalf("states %v", got)
	}
	// A target this Herdr does not list is left alone.
	if got := herdragents.Wanted(f.home, "claude: not installed (/x)"); !reflect.DeepEqual(got, []string{"claude"}) {
		t.Fatalf("wanted %v", got)
	}
}

func TestHerdrDryRunAsksTheStatusAndInstallsNothing(t *testing.T) {
	f := newHerdrFixture(t)
	output := f.setup(t, true)
	if got := f.argvs(); !reflect.DeepEqual(got, []string{"integration status"}) {
		t.Fatalf("calls %v", got)
	}
	if !strings.Contains(output, "[bootstrap] Herdr agent setup (dry run): would install codex, pi, antigravity-cli") {
		t.Fatal(output)
	}
	if found, _ := filepath.Glob(filepath.Join(f.home, "installed-*")); len(found) > 0 {
		t.Fatalf("installed %v", found)
	}
}

func TestTheSwitchAndNoHerdrSkipTheStep(t *testing.T) {
	f := newHerdrFixture(t)
	for _, value := range []string{"0", ""} {
		t.Setenv(herdragents.Switch, value)
		if output := f.setup(t, false); !strings.Contains(output, "Herdr agent setup skipped: "+herdragents.Switch+"="+
			value+"\n") {
			t.Fatalf("%q: %s", value, output)
		}
	}
	unsetenv(t, herdragents.Switch)
	t.Setenv("PATH", gokit.SystemPath())
	if output := f.setup(t, false); !strings.Contains(output, "Herdr agent setup skipped: herdr is not on PATH") {
		t.Fatal(output)
	}
	if len(f.calls()) > 0 {
		t.Fatalf("calls %v", f.calls())
	}
}

func TestHerdrErrorsAreWarnings(t *testing.T) {
	f := newHerdrFixture(t)
	t.Setenv("FAKE_HERDR_STATUS_EXIT", "1")
	if output := f.setup(t, false); !strings.Contains(output, "Warning: herdr integration status failed (exit 1)") {
		t.Fatal(output)
	}
	unsetenv(t, "FAKE_HERDR_STATUS_EXIT")
	t.Setenv("FAKE_HERDR_INSTALL_EXIT", "3")
	if output := f.setup(t, false); !strings.Contains(output, "Warning: herdr integration install failed for codex, pi, "+
		"antigravity-cli; run it by hand: herdr integration install codex;") {
		t.Fatal(output)
	}
}

func TestSymlinkedTargetsAreRefusedBeforeHerdrInstalls(t *testing.T) {
	f := newHerdrFixture(t)
	outside := filepath.Join(filepath.Dir(f.home), "outside")
	if err := os.Mkdir(outside, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "hooks.json"), filepath.Join(f.home, ".codex/hooks.json")); err != nil {
		t.Fatal(err)
	}
	if output := f.setup(t, false); !strings.Contains(output, "Warning: herdr integration install not run:") {
		t.Fatal(output)
	}
	if got := f.argvs(); !reflect.DeepEqual(got, []string{"integration status"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestTheHerdrComponentRunsTheStepAfterItsSync(t *testing.T) {
	f := newHerdrFixture(t)
	// via-egress is a Go command (#308): the pinned Go, stood in for.
	if _, err := fixture.ProvideFakeGo(f.home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), f.home, false, nil)
	installComponents(t, a, "herdr")
	if !strings.Contains(a.out.String(), "[bootstrap] Herdr agent setup: installed codex, pi, antigravity-cli") {
		t.Fatal(a.out.String())
	}
	consequences, _ := py.StringList(py.Dict(py.Dict(a.Manifest.Value("components")).Value("herdr")).Value("consequences"))
	if !slices.ContainsFunc(consequences, func(line string) bool {
		return strings.Contains(line, "herdr integration install")
	}) {
		t.Fatal("the herdr component's consequences do not name herdr integration install")
	}
}

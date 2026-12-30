package checks

// test_check_rex_runtime.py: the Rex probe against a fake rex and a temporary HOME. Every call passes
// --autostart=false; a broken init.lua, a stale mux_rex, a lost CLI flag or (on Linux) another version than the pin
// fails; the skill status, a stale shared tools/mux/lib module and (on macOS) a Rex.app past the pin only warn.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// fakeRex logs each call's arguments (tab-separated, one line a call) and answers from the FAKE_REX_* variables.
const fakeRex = `#!/bin/sh
printf '%s\t' "$@" >> "$FAKE_REX_LOG"
printf '\n' >> "$FAKE_REX_LOG"
[ "$1" = "--autostart=false" ] || exit 99
shift
last=""
for arg in "$@"; do last=$arg; done
if [ "$last" = "--help" ]; then
  printf '%s\n' "$FAKE_REX_HELP" | grep -vxF -e "${FAKE_REX_LOST:-}"
  exit 0
fi
case "$1 $2" in
  "version "*) printf '{"rex_version": "%s"}\n' "${FAKE_REX_VERSION:-1.0.1}" ;;
  "config check")
    if [ "${FAKE_REX_CONFIG:-}" = error ]; then
      echo '{"exists": true, "bindings": 3, "actions": [], "diagnostics": [{"severity": "error", "message": "syntax error"}]}'
      exit 1
    fi
    echo '{"exists": true, "bindings": 3, "actions": [], "diagnostics": []}' ;;
  "skill status")
    s=${FAKE_REX_SKILL:-current}
    printf '{"harnesses": [{"id": "claude", "detected": true, "items": [{"kind": "skill", "state": "%s"}, {"kind": "hook", "state": "current"}]}, {"id": "codex", "detected": true, "items": [{"kind": "skill", "state": "current"}, {"kind": "hook", "state": "%s"}]}, {"id": "pi", "detected": false, "items": []}]}\n' "$s" "$s" ;;
  *) exit 2 ;;
esac
`

// rexHelp lists every flag the helpers pass (FAKE_REX_LOST drops one).
func rexHelp() string {
	set := map[string]bool{}
	for _, entry := range RexCLI {
		for _, flag := range entry.Flags {
			set[flag] = true
		}
	}
	var flags []string
	for flag := range set {
		flags = append(flags, flag)
	}
	sort.Strings(flags)
	return strings.Join(flags, "\n")
}

func shortTemp(t *testing.T) string {
	t.Helper()
	raw, err := os.MkdirTemp("", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func copyFile(t *testing.T, source, target string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// installLoomux puts the loomux binary and the mux component's names of it into home, as the mux component installs
// them (#310).
func installLoomux(t *testing.T, home string) {
	bin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(bin, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "loomux"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range RexLoomuxLinks {
		if err := os.Symlink("loomux", filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
}

type rexRun struct {
	code           int
	stdout, stderr string
	calls          [][]string
}

func withEnv(environ []string, values map[string]string) []string {
	var out []string
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[name]; !replaced {
			out = append(out, entry)
		}
	}
	for name, value := range values {
		out = append(out, name+"="+value)
	}
	return out
}

func runRexCheck(t *testing.T, options map[string]string) rexRun {
	t.Helper()
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	base := shortTemp(t)
	home, bin := filepath.Join(base, "home"), filepath.Join(base, "bin")
	if err := os.MkdirAll(bin, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "rex"), []byte(fakeRex), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(repo, "dotfiles/rex/.config/rex/init.lua"), filepath.Join(home, ".config/rex/init.lua"))
	installLoomux(t, home)
	env := map[string]string{}
	write := func(relative, text string) {
		if err := os.WriteFile(filepath.Join(home, relative), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range options {
		switch key {
		case "former_launcher":
			os.Remove(filepath.Join(home, ".local/bin", value))
			write(".local/bin/"+value, "#!/usr/bin/env python3\n# the former launcher\n")
		case "no_loomux":
			os.RemoveAll(filepath.Join(home, ".local/bin"))
		default:
			env[key] = value
		}
	}
	if record, ok := options["record"]; ok {
		delete(env, "record")
		if err := os.MkdirAll(filepath.Join(home, ".local/state/loomatic"), 0o777); err != nil {
			t.Fatal(err)
		}
		write(".local/state/loomatic/installed.json", record)
	}
	log := filepath.Join(base, "calls.log")
	env["HOME"], env["PATH"], env["FAKE_REX_LOG"], env["FAKE_REX_HELP"] = home, gokit.SystemPath(bin), log, rexHelp()
	var stdout, stderr bytes.Buffer
	code := RexRuntime(nil, Deps{Root: repo, Stdout: &stdout, Stderr: &stderr, Environ: withEnv(os.Environ(), env)})
	var calls [][]string
	if data, err := os.ReadFile(log); err == nil {
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			calls = append(calls, strings.Split(strings.TrimSuffix(line, "\t"), "\t"))
		}
	}
	return rexRun{code, stdout.String(), stderr.String(), calls}
}

func report(t *testing.T, stdout string) *py.Object {
	t.Helper()
	value, err := py.Loads(stdout)
	if err != nil {
		t.Fatalf("%v: %q", err, stdout)
	}
	return py.Dict(value)
}

func TestRexPassesAndNeverAutostarts(t *testing.T) {
	done := runRexCheck(t, nil)
	if done.code != 0 {
		t.Fatal(done.stderr)
	}
	result := report(t, done.stdout)
	checks := py.Dict(result.Value("checks"))
	if !py.Equal(result.Value("status"), "PASS") || !py.Equal(result.Value("warnings"), int64(0)) ||
		!py.Equal(checks.Value("version"), "1.0.1") {
		t.Fatal(done.stdout)
	}
	if !py.Equal(py.Dict(checks.Value("skill")).Value("pi"), "not detected") {
		t.Fatal(done.stdout)
	}
	var plain, help [][]string
	for _, call := range done.calls {
		if call[0] != "--autostart=false" {
			t.Fatalf("call %q autostarts", call)
		}
		if call[len(call)-1] == "--help" {
			help = append(help, call[1:len(call)-1])
		} else {
			plain = append(plain, call[1:3])
		}
	}
	if !reflect.DeepEqual(plain, [][]string{{"version", "--json"}, {"config", "check"}, {"skill", "status"}}) {
		t.Fatalf("calls %q", plain)
	}
	var want [][]string
	for _, entry := range RexCLI {
		want = append(want, entry.Command)
	}
	if !reflect.DeepEqual(help, want) {
		t.Fatalf("help calls %q", help)
	}
	if !py.Equal(checks.Value("cli"), strconv.Itoa(len(RexCLI))+" commands") {
		t.Fatal(done.stdout)
	}
}

func expectRex(t *testing.T, done rexRun, code int, texts ...string) {
	t.Helper()
	if done.code != code {
		t.Fatalf("exit %d, want %d: %s%s", done.code, code, done.stdout, done.stderr)
	}
	for _, text := range texts {
		if !strings.Contains(done.stderr, text) {
			t.Fatalf("missing %q in %s", text, done.stderr)
		}
	}
}

func TestRexConfigErrorFails(t *testing.T) {
	expectRex(t, runRexCheck(t, map[string]string{"FAKE_REX_CONFIG": "error"}), 1, "syntax error")
}

// test_check_rex_runtime.py::...::test_a_missing_loomux_or_a_name_that_is_no_link_to_it_fails (#310).
func TestAMissingLoomuxOrANameThatIsNoLinkToItFails(t *testing.T) {
	expectRex(t, runRexCheck(t, map[string]string{"no_loomux": "1"}), 1,
		"loomux is missing or not an executable file: install the mux component")
	expectRex(t, runRexCheck(t, map[string]string{"former_launcher": "loomux-service"}), 1,
		"loomux-service is not a link to loomux: install the mux component")
	// mux-job and mux-service are no names of the mux component since their compatibility releases (#310, #334):
	// whatever is there is not checked.
	for _, former := range []string{"mux-job", "mux-service"} {
		expectRex(t, runRexCheck(t, map[string]string{"former_launcher": former}), 0)
	}
}

func TestAnAccessOnlyHomeWithoutTheMuxComponentPasses(t *testing.T) {
	accessOnly := `{"format": 1, "profile": "access-only", "components": ["bash-login", "zsh"]}`
	for option, value := range map[string]string{"no_loomux": "1", "former_launcher": "lane"} {
		done := runRexCheck(t, map[string]string{"record": accessOnly, option: value})
		expectRex(t, done, 0)
		if checks := py.Dict(report(t, done.stdout).Value("checks")); !strings.Contains(py.Str(checks.Value("loomux")),
			"lists no mux component") {
			t.Fatalf("%s: %s", option, done.stdout)
		}
	}
	// A record that lists the mux component still checks it.
	expectRex(t, runRexCheck(t, map[string]string{"record": `{"format": 1, "components": ["mux", "rex"]}`,
		"no_loomux": "1"}), 1, "is missing or not an executable file")
}

func TestAFlagTheHelpersPassLostFromItsHelpFails(t *testing.T) {
	expectRex(t, runRexCheck(t, map[string]string{"FAKE_REX_LOST": "--unwrap"}), 1, "rex capture lost --unwrap")
	expectRex(t, runRexCheck(t, map[string]string{"FAKE_REX_LOST": "--split"}), 1, "rex split lost --split") // #640
}

func TestTheEnvAndKeepOpenFlagsOfNewBlocksAreChecked(t *testing.T) {
	for _, entry := range RexCLI {
		if command := strings.Join(entry.Command, " "); command == "new" || command == "window new" {
			for _, flag := range []string{"--env", "--keep-open"} {
				found := false
				for _, have := range entry.Flags {
					found = found || have == flag
				}
				if !found {
					t.Fatalf("rex %s does not check %s", command, flag)
				}
			}
		}
	}
	for _, flag := range []string{"--env", "--keep-open"} {
		expectRex(t, runRexCheck(t, map[string]string{"FAKE_REX_LOST": flag}), 1, "rex new lost "+flag)
	}
}

func TestAVersionPastThePinFailsOnLinuxAndWarnsOnMacOS(t *testing.T) {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	base := shortTemp(t)
	fake := filepath.Join(base, "rex")
	if err := os.WriteFile(fake, []byte(fakeRex), 0o755); err != nil {
		t.Fatal(err)
	}
	pin, err := misePin(repo, "http:rex")
	if err != nil {
		t.Fatal(err)
	}
	environ := withEnv(os.Environ(), map[string]string{"FAKE_REX_LOG": filepath.Join(base, "calls.log"),
		"FAKE_REX_VERSION": "9.9.9"})
	var warnings []string
	if version, err := checkRexVersion(fake, Deps{Root: repo, Environ: environ, GOOS: "darwin"}, &warnings); err != nil ||
		version != "9.9.9" {
		t.Fatalf("%q, %v", version, err)
	}
	if !reflect.DeepEqual(warnings, []string{"Rex.app reports rex 9.9.9, the Linux pin is " + pin + ": move the pin " +
		"with it (docs/rex.md)"}) {
		t.Fatalf("warnings %q", warnings)
	}
	if _, err := checkRexVersion(fake, Deps{Root: repo, Environ: environ, GOOS: "linux"}, &[]string{}); err == nil ||
		!strings.Contains(err.Error(), "rex 9.9.9 is not the pinned rex") {
		t.Fatalf("got %v", err)
	}
	environ = withEnv(environ, map[string]string{"FAKE_REX_VERSION": pin})
	if version, err := checkRexVersion(fake, Deps{Root: repo, Environ: environ, GOOS: "linux"}, &warnings); err != nil ||
		version != pin || len(warnings) != 1 {
		t.Fatalf("%q, %v, %q", version, err, warnings)
	}
}

func TestOutdatedSkillOnlyWarns(t *testing.T) {
	done := runRexCheck(t, map[string]string{"FAKE_REX_SKILL": "outdated"})
	expectRex(t, done, 0, "claude skill is outdated", "codex hook is outdated")
	if !py.Equal(report(t, done.stdout).Value("warnings"), int64(2)) {
		t.Fatal(done.stdout)
	}
}

func TestMissingRexFails(t *testing.T) {
	repo, _ := fixture.FixtureRepo()
	base := shortTemp(t)
	var stdout, stderr bytes.Buffer
	code := RexRuntime(nil, Deps{Root: repo, Stdout: &stdout, Stderr: &stderr,
		Environ: withEnv(os.Environ(), map[string]string{"HOME": base, "PATH": base})})
	expectRex(t, rexRun{code, stdout.String(), stderr.String(), nil}, 1, "rex is not on PATH",
		"Rex.app from the rex-app cask (installer/sync install --yes --components rex)")
}

func TestTheShimWithoutRexAppIsAMissingRexCLI(t *testing.T) {
	repo, _ := fixture.FixtureRepo()
	base := shortTemp(t)
	shim := filepath.Join(base, "rex")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\necho 'rex: no Rex CLI found; install Rex.app' >&2\nexit 127\n"),
		0o755); err != nil {
		t.Fatal(err)
	}
	var environ []string
	for _, entry := range withEnv(os.Environ(), map[string]string{"HOME": filepath.Join(base, "home"),
		"PATH": gokit.SystemPath(base)}) {
		if name, _, _ := strings.Cut(entry, "="); name != "REX_BIN_DIR" && name != "REX_APP" {
			environ = append(environ, entry)
		}
	}
	deps := Deps{Root: repo, Environ: environ}
	why := MissingRexCLI("", deps)
	if !strings.Contains(why, "the rex on PATH ("+shim+") finds no Rex CLI: Rex.app is not installed") {
		t.Fatalf("why %q", why)
	}
	if MissingRexCLI(shim, deps) != why {
		t.Fatal("the explicit binary differs")
	}
	var stdout, stderr bytes.Buffer
	deps.Stdout, deps.Stderr = &stdout, &stderr
	expectRex(t, rexRun{RexRuntime(nil, deps), stdout.String(), stderr.String(), nil}, 1, "found no Rex CLI (exit 127)")
	// A working rex (the fake) is not missing; no rex at all is.
	if err := os.WriteFile(shim, []byte(fakeRex), 0o755); err != nil {
		t.Fatal(err)
	}
	deps.Environ = withEnv(deps.Environ, map[string]string{"FAKE_REX_LOG": filepath.Join(base, "calls.log")})
	if got := MissingRexCLI("", deps); got != "" {
		t.Fatalf("a working rex is missing: %q", got)
	}
	os.Remove(shim)
	if got := MissingRexCLI("", deps); got != "rex is not installed" {
		t.Fatalf("got %q", got)
	}
}

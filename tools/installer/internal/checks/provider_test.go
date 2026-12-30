package checks

// test_check_provider_smoke.py (ported with the probe, #311; the Python fakes are sh scripts and a Go Unix socket):
// the provider smoke and its offline Herdr part against fakes. --provider herdr against a fake herdr and a fake Herdr
// socket: inside Herdr, outside Herdr through the server `herdr status server --json` finds running, or the CLI help
// only when none runs; never a server start or stop; the Herdr provider's input commands pinned to their usage;
// offline, in a temporary HOME, `herdr config check` on the managed config.toml, the installed loomux binary and the
// herdr component's links. --provider rex against a fake rex. The provider calls and --write's commands run in a fake
// loomux (GivenLoomux): the probe hands it the right workspace and pane, closes what --write opened on a failure too,
// and gives a ready pattern that never matches the typed command.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

// fakeHerdr logs each call; --version prints the pin, --help help.txt, anything else the answer file named by its
// arguments (joined with _, without -), else exits 2.
const fakeHerdr = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_HERDR_DIR/calls.log"
if [ "$*" = "--version" ]; then echo "herdr $FAKE_HERDR_PIN"; exit 0; fi
last=""
for arg in "$@"; do last=$arg; done
if [ "$last" = "--help" ]; then cat "$FAKE_HERDR_DIR/help.txt"; exit 0; fi
name=$(printf '%s_' "$@" | sed -e 's/_$//' -e 's/-//g')
[ -f "$FAKE_HERDR_DIR/$name.json" ] || exit 2
cat "$FAKE_HERDR_DIR/$name.json"
`

// fakeLoomux is the multi-call loomux the probe runs: its provider smoke says what it was given; loomux-job and
// loomux-service log each call with the backend (FAKE_TOOLS_LOG) and the call named in FAKE_TOOLS_FAIL exits 1.
const fakeLoomux = `#!/bin/sh
tool=${0##*/}
if [ "$1" = "--as=provider-smoke" ]; then
  provider=$2; shift 2
  rest="$*"; [ -n "$rest" ] || rest="no pane"
  echo "$provider provider primitives (fake: $rest)"
  exit "${FAKE_SMOKE_EXIT:-0}"
fi
printf '%s %s\n' "$LOOMUX_BACKEND" "$tool $*" >> "$FAKE_TOOLS_LOG"
[ "$tool $1" = "${FAKE_TOOLS_FAIL:-}" ] && exit 1
case "$tool $1" in
  "loomux-job wait") printf '%s-job\nRESULT: done\n' "$2" ;;
  "loomux-job status") echo '{"jobs": [{"state": "done"}]}' ;;
  "loomux-service list") echo "$FAKE_TOOLS_TAG" ;;
esac
exit 0
`

// fakeRexSmoke answers whoami (FAKE_REX_UP) and the read-only calls.
const fakeRexSmoke = `#!/bin/sh
echo "rex $*" >> "$FAKE_REX_LOG"
case "$*" in
  *"whoami --json") [ -n "$FAKE_REX_UP" ] || { echo "Error: no Rex server" >&2; exit 4; }
    echo '{"session_id": "session:01", "block_id": "block:01"}' ;;
  *) exit 2 ;;
esac
`

var (
	testPane = map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": "/home/example-user",
		"foreground_cwd": "/home/example-user", "agent_status": "unknown"}
	testTab = map[string]any{"tab_id": "w1:t1", "label": "1", "workspace_id": "w1"}
)

// herdrHelp lists every flag the helpers pass, each with every value the check looks for, and every usage line.
func herdrHelp() string {
	var values []string
	for _, entry := range HerdrValues {
		for _, value := range entry.Values {
			if !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
	}
	slices.Sort(values)
	var flags []string
	for _, entry := range HerdrCLI {
		for _, flag := range entry.Flags {
			if !slices.Contains(flags, flag) {
				flags = append(flags, flag)
			}
		}
	}
	slices.Sort(flags)
	var help strings.Builder
	for _, flag := range flags {
		help.WriteString(flag + " <X>\n  possible values: " + strings.Join(values, ", ") + "\n\n")
	}
	for _, usage := range []string{"pane send-text", "pane send-keys", "pane read", "pane split"} {
		help.WriteString(HerdrUsage[usage] + "\n\n")
	}
	return help.String()
}

// fakeServer is a Herdr socket answering events.subscribe; it records each method and its parameters.
type fakeServer struct {
	mu    sync.Mutex
	calls []map[string]any
}

func startServer(t *testing.T, path string) *fakeServer {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	server := &fakeServer{}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(connection).ReadString('\n')
			var request map[string]any
			_ = json.Unmarshal([]byte(line), &request)
			server.mu.Lock()
			server.calls = append(server.calls, request)
			server.mu.Unlock()
			result := map[string]any{}
			if request["method"] == "events.subscribe" {
				result["type"] = "subscription_started"
			}
			answer, _ := json.Marshal(map[string]any{"id": request["id"], "result": result})
			_, _ = connection.Write(append(answer, '\n'))
			connection.Close()
		}
	}()
	return server
}

func (s *fakeServer) methods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, call := range s.calls {
		out = append(out, call["method"].(string))
	}
	return out
}

type herdrFixture struct {
	repo, dir, home, socket, pin, installed, loomux string
	server                                          *fakeServer
}

func writeExecutable(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newHerdrFixture(t *testing.T) *herdrFixture {
	t.Helper()
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("/tmp", "hrc-") // a short path: AF_UNIX limits its length
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pin, err := misePin(repo, "github:herdrdev/herdr")
	if err != nil {
		t.Fatal(err)
	}
	f := &herdrFixture{repo: repo, dir: dir, home: filepath.Join(dir, "home"), socket: filepath.Join(dir, "herdr.sock"),
		pin: pin}
	writeExecutable(t, filepath.Join(dir, "bin/herdr"), fakeHerdr)
	f.write(t, "help.txt", herdrHelp())
	f.server = startServer(t, f.socket)
	f.answer(t, "pane_list", map[string]any{"result": map[string]any{"panes": []any{testPane}}})
	f.answer(t, "tab_list", map[string]any{"result": map[string]any{"tabs": []any{testTab}}})
	f.answer(t, "plugin_list_json", map[string]any{"result": map[string]any{"plugins": []any{
		map[string]any{"plugin_id": "loomatic.autoname", "enabled": true},
		map[string]any{"plugin_id": "loomatic.laneguard", "enabled": true}}}})
	f.status(t, true, true)
	f.write(t, "config_check.json", "config: ok")
	config, err := os.ReadFile(filepath.Join(repo, herdrConfigSrc))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.home, ".config/herdr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, herdrConfig), config, 0o644); err != nil {
		t.Fatal(err)
	}
	f.installed = writeExecutable(t, filepath.Join(f.home, loomuxBinary), fakeLoomux)
	f.loomux = writeExecutable(t, filepath.Join(dir, "checkout-loomux/loomux"), fakeLoomux)
	return f
}

func (f *herdrFixture) write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *herdrFixture) answer(t *testing.T, name string, data any) {
	t.Helper()
	text, _ := json.Marshal(data)
	f.write(t, name+".json", string(text))
}

func (f *herdrFixture) status(t *testing.T, running, compatible bool) {
	t.Helper()
	status := map[string]any{"status": "not_running", "running": running, "version": nil, "compatible": nil,
		"endpoint_compatible": nil, "socket": f.socket}
	if running {
		status["status"], status["version"], status["compatible"], status["endpoint_compatible"] = "running", f.pin,
			compatible, compatible
	}
	f.answer(t, "status_server_json", status)
}

type probeRun struct {
	code           int
	stdout, stderr string
}

// run runs probe (argv) in process with this fixture's PATH, HOME and fakes, and extra.
func (f *herdrFixture) run(t *testing.T, probe func([]string, Deps) int, argv []string, extra ...string) probeRun {
	t.Helper()
	env := gokit.Env(t, append([]string{"PATH=" + gokit.SystemPath(filepath.Join(f.dir, "bin")), "HOME=" + f.home,
		"FAKE_HERDR_DIR=" + f.dir, "FAKE_HERDR_PIN=" + f.pin, GivenLoomux + "=" + f.loomux}, extra...)...)
	var stdout, stderr bytes.Buffer
	code := probe(argv, Deps{Root: f.repo, Stdout: &stdout, Stderr: &stderr, Environ: env})
	return probeRun{code, stdout.String(), stderr.String()}
}

func (f *herdrFixture) smoke(t *testing.T, extra ...string) probeRun {
	return f.run(t, ProviderSmoke, []string{"--provider", "herdr"}, extra...)
}

func (f *herdrFixture) calls(t *testing.T) []string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "calls.log"))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (f *herdrFixture) neverStartsOrStopsAServer(t *testing.T) {
	t.Helper()
	allowed := []string{"status server --json", "pane list", "tab list", "pane current --current", "plugin list --json",
		"config check"}
	for _, call := range f.calls(t) {
		if call != "--version" && !strings.HasSuffix(call, "--help") && !slices.Contains(allowed, call) {
			t.Fatalf("a call beyond the read-only ones: %q", call)
		}
	}
}

func TestOutsideHerdrWithoutAServerChecksTheCLIHelpOnlyAndSaysSo(t *testing.T) {
	f := newHerdrFixture(t)
	f.status(t, false, true)
	result := f.smoke(t)
	if result.code != 0 || !strings.Contains(result.stdout, "herdr "+f.pin+": CLI help; outside Herdr, no Herdr server "+
		"running at "+f.socket+": JSON and socket skipped (the expected state on a Rex-only machine") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	if slices.Contains(f.calls(t), "pane list") || len(f.server.methods()) > 0 {
		t.Fatal("the server was contacted")
	}
	f.neverStartsOrStopsAServer(t)
}

func TestOutsideHerdrWithAServerChecksItThroughItsSocket(t *testing.T) {
	f := newHerdrFixture(t)
	result := f.smoke(t)
	for _, text := range []string{"outside Herdr, through the running server (" + f.pin + ")",
		"pane list label, pane list agent_session not checked (no row has one)",
		"herdr provider primitives (fake: w1 w1:p1)", "events.subscribe", "autoname plugin linked without warnings"} {
		if result.code != 0 || !strings.Contains(result.stdout, text) {
			t.Fatalf("missing %q: %d %s %s", text, result.code, result.stdout, result.stderr)
		}
	}
	if methods := f.server.methods(); !slices.Equal(methods, []string{"events.subscribe"}) {
		t.Fatalf("methods %v", methods)
	}
	subscriptions := f.server.calls[0]["params"].(map[string]any)["subscriptions"].([]any)
	first := subscriptions[0].(map[string]any)
	if first["type"] != "pane.agent_status_changed" || first["pane_id"] != "w1:p1" {
		t.Fatalf("subscriptions %v", subscriptions)
	}
	if slices.Contains(f.calls(t), "pane current --current") {
		t.Fatal("asked for a current pane outside Herdr")
	}
	f.neverStartsOrStopsAServer(t)
}

func TestTheOfflineHerdrRuntimeCheckContactsNoServer(t *testing.T) {
	f := newHerdrFixture(t)
	result := f.run(t, HerdrRuntime, nil, "HERDR_ENV=1", "HERDR_SOCKET_PATH="+f.socket)
	want := "[check_herdr_runtime] herdr " + f.pin + ": CLI help; herdr config check; installed helpers: " + f.installed
	if result.code != 0 || !strings.Contains(result.stdout, want) {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	var commands []string
	for _, call := range f.calls(t) {
		if !strings.HasSuffix(call, "--help") {
			commands = append(commands, call)
		}
	}
	if !slices.Equal(commands, []string{"--version", "config check"}) || len(f.server.methods()) > 0 {
		t.Fatalf("calls %v, server %v", commands, f.server.methods())
	}
}

func TestTheKindsLanesStartIncludeAntigravity(t *testing.T) {
	if got := HerdrValues[3]; got.Flag != "--kind" || !slices.Equal(got.Values, []string{"claude", "codex", "pi", "agy"}) {
		t.Fatalf("%v", got)
	}
	for _, command := range []string{"machine list", "machine status", "status server", "config check"} {
		if !slices.ContainsFunc(HerdrCLI, func(entry struct {
			Command []string
			Flags   []string
		}) bool {
			return strings.Join(entry.Command, " ") == command
		}) {
			t.Fatalf("%s is not checked", command)
		}
	}
	f := newHerdrFixture(t)
	f.write(t, "help.txt", strings.ReplaceAll(herdrHelp(), "agy, ", ""))
	if result := f.smoke(t); result.code != 1 || !strings.Contains(result.stderr, "herdr agent start --kind no longer accepts agy") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

func TestTheHerdrProvidersInputCommandsArePinnedToTheirUsage(t *testing.T) {
	if HerdrUsage["pane send-text"] != "Usage: herdr pane send-text <PANE_ID> <TEXT>" ||
		HerdrUsage["pane send-keys"] != "Usage: herdr pane send-keys <PANE_ID> <KEY>..." ||
		HerdrUsage["pane read"] != "Usage: herdr pane read [OPTIONS] <PANE_ID>" ||
		HerdrUsage["pane split"] != "Usage: herdr pane split [OPTIONS] [PANE_ID]" || len(HerdrUsage) != 4 {
		t.Fatalf("%v", HerdrUsage)
	}
	if got := HerdrValues[4]; got.Verb != "split" || got.Flag != "--direction" || !slices.Equal(got.Values, []string{"right", "down"}) {
		t.Fatalf("lane splits an advisor's pane right or down (#640): %v", got)
	}
	f := newHerdrFixture(t)
	f.status(t, false, true)
	if result := f.smoke(t); result.code != 0 || !slices.Contains(f.calls(t), "pane send-text --help") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
	for usage, changed := range map[string]string{"pane send-text": "--pane <PANE_ID> <TEXT>",
		"pane read": "pane read <PANE_ID> [OPTIONS]"} {
		original := map[string]string{"pane send-text": "<PANE_ID> <TEXT>", "pane read": "pane read [OPTIONS] <PANE_ID>"}
		f.write(t, "help.txt", strings.ReplaceAll(herdrHelp(), original[usage], changed))
		result := f.smoke(t)
		if result.code != 1 || !strings.Contains(result.stderr, "herdr "+usage+" no longer takes its arguments as the "+
			"Herdr provider passes them") {
			t.Fatalf("%s: %d %s", usage, result.code, result.stderr)
		}
	}
}

func TestTheWorkspaceTabAgentAndSessionCommandsTheHelpersCallAreChecked(t *testing.T) {
	expected := map[string][]string{"workspace create": {"--label", "--cwd", "--env", "--no-focus"}, "workspace list": nil,
		"tab create": {"--workspace", "--label", "--cwd", "--env", "--no-focus"}, "tab focus": nil, "agent rename": nil,
		"pane split": {"--direction", "--cwd", "--env", "--no-focus"}, "agent send-keys": nil, "session list": {"--json"}}
	for command, flags := range expected {
		found := false
		for _, entry := range HerdrCLI {
			if strings.Join(entry.Command, " ") == command {
				found = true
				for _, flag := range flags {
					if !slices.Contains(entry.Flags, flag) {
						t.Errorf("%s: %s", command, flag)
					}
				}
			}
		}
		if !found {
			t.Errorf("%s is not checked", command)
		}
	}
	f := newHerdrFixture(t)
	f.status(t, false, true)
	f.write(t, "help.txt", strings.ReplaceAll(herdrHelp(), "--env <X>", "--other <X>"))
	if result := f.smoke(t); result.code != 1 || !strings.Contains(result.stderr, "herdr workspace create lost --env") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

func TestConfigCheckRunsOfflineAndItsIssuesFail(t *testing.T) {
	f := newHerdrFixture(t)
	f.status(t, false, true)
	if result := f.smoke(t); result.code != 0 || !strings.Contains(result.stdout, "; herdr config check; installed helpers: ") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	os.Remove(filepath.Join(f.dir, "config_check.json")) // the fake exits 2: issues found
	result := f.smoke(t)
	if result.code != 1 || !strings.Contains(result.stderr, "herdr config check "+filepath.Join(f.home, herdrConfig)+
		" failed (exit 2)") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
	f.write(t, "config_check.json", "config: ok")
	if err := os.WriteFile(filepath.Join(f.home, herdrConfig), []byte("[ui]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result = f.smoke(t)
	if result.code != 0 || !strings.Contains(result.stderr, "config.toml differs from "+herdrConfigSrc+"; sync it") ||
		!strings.Contains(result.stdout, "passed with 1 warning") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	os.Remove(filepath.Join(f.home, herdrConfig))
	f.smoke(t)
	count := 0
	for _, call := range f.calls(t) {
		if call == "config check" {
			count++
		}
	}
	if count != 3 {
		t.Fatalf("config check ran %d times", count)
	}
	f.neverStartsOrStopsAServer(t)
}

// #334 (v0.4.0): herdr-service and herdr-job are no names of the herdr component any more: whatever is there (a link
// elsewhere, a former launcher) is not checked; a missing loomux binary fails.
func TestAMissingLoomuxBinaryFailsAndAFormerHerdrNameIsNotChecked(t *testing.T) {
	f := newHerdrFixture(t)
	f.status(t, false, true)
	link := filepath.Join(f.home, ".local/bin/herdr-job")
	if err := os.Symlink("/elsewhere/herdr-job", link); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(f.home, ".local/bin/herdr-service"), "#!/usr/bin/env python3\n# the former launcher\n")
	if result := f.smoke(t); result.code != 0 || !strings.Contains(result.stdout, "installed helpers: "+f.installed) {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	os.Remove(f.installed)
	if result := f.smoke(t); result.code != 1 || !strings.Contains(result.stderr, f.installed+" is missing or not an "+
		"executable file: install the mux component") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

func TestAHomeWhoseInstallRecordHasNoMuxComponentSkipsTheInstalledHelpers(t *testing.T) {
	f := newHerdrFixture(t)
	f.status(t, false, true)
	os.RemoveAll(filepath.Join(f.home, ".local/bin"))
	record := filepath.Join(f.home, ".local/state/loomatic/installed.json")
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, []byte(`{"format": 1, "profile": "access-only", "components": ["bash-login", "zsh"]}`), 0o644)
	if result := f.smoke(t); result.code != 0 || !strings.Contains(result.stdout, "installed helpers skipped: the install record") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	os.WriteFile(record, []byte(`{"format": 1, "components": ["herdr", "mux"]}`), 0o644)
	if result := f.smoke(t); result.code != 1 || !strings.Contains(result.stderr, "is missing or not an executable file: "+
		"install the mux component") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

func TestAPluginNotLinkedIsReportedBesideALinkedOne(t *testing.T) {
	f := newHerdrFixture(t)
	f.answer(t, "plugin_list_json", map[string]any{"result": map[string]any{"plugins": []any{
		map[string]any{"plugin_id": "loomatic.laneguard"}}}})
	if result := f.smoke(t); result.code != 0 || !strings.Contains(result.stdout, "autoname plugin not linked; laneguard "+
		"plugin linked without warnings") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	f.neverStartsOrStopsAServer(t)
}

func TestOutsideHerdrALostFieldOrAnIncompatibleServerFails(t *testing.T) {
	f := newHerdrFixture(t)
	pane := map[string]any{}
	for key, value := range testPane {
		if key != "foreground_cwd" {
			pane[key] = value
		}
	}
	f.answer(t, "pane_list", map[string]any{"result": map[string]any{"panes": []any{pane}}})
	if result := f.smoke(t); result.code != 1 || !strings.Contains(result.stderr, "herdr pane list JSON lost one of") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
	f.status(t, true, false)
	if result := f.smoke(t); result.code != 1 || !strings.Contains(result.stderr, "the running Herdr server ("+f.pin+
		") is not compatible with herdr "+f.pin) {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
	f.neverStartsOrStopsAServer(t)
}

func TestInsideHerdrItsOwnPaneMustCarryALabelAndAnAgentSession(t *testing.T) {
	f := newHerdrFixture(t)
	current := map[string]any{"label": "root", "agent_session": map[string]any{"agent": "claude"}}
	for key, value := range testPane {
		current[key] = value
	}
	f.answer(t, "pane_current_current", map[string]any{"result": map[string]any{"pane": current}})
	f.answer(t, "pane_list", map[string]any{"result": map[string]any{"panes": []any{testPane, current}}})
	result := f.smoke(t, "HERDR_ENV=1", "HERDR_SOCKET_PATH="+f.socket)
	if result.code != 0 || strings.Contains(result.stdout, "outside Herdr") || slices.Contains(f.calls(t), "status server --json") ||
		!slices.Contains(f.calls(t), "pane current --current") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	f.answer(t, "pane_list", map[string]any{"result": map[string]any{"panes": []any{testPane}}})
	if result := f.smoke(t, "HERDR_ENV=1", "HERDR_SOCKET_PATH="+f.socket); result.code != 1 ||
		!strings.Contains(result.stderr, "herdr pane list JSON lost one of") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

type rexFixture struct{ dir, log, loomux string }

func newRexFixture(t *testing.T) *rexFixture {
	t.Helper()
	dir := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "bin/rex"), fakeRexSmoke)
	return &rexFixture{dir, filepath.Join(dir, "calls.log"),
		writeExecutable(t, filepath.Join(dir, "checkout-loomux/loomux"), fakeLoomux)}
}

func (f *rexFixture) run(t *testing.T, argv []string, extra ...string) probeRun {
	t.Helper()
	env := gokit.Env(t, append([]string{"PATH=" + gokit.SystemPath(filepath.Join(f.dir, "bin")), "HOME=" + f.dir,
		"FAKE_REX_LOG=" + f.log, GivenLoomux + "=" + f.loomux}, extra...)...)
	var stdout, stderr bytes.Buffer
	code := ProviderSmoke(argv, Deps{Root: f.dir, Stdout: &stdout, Stderr: &stderr, Environ: env})
	return probeRun{code, stdout.String(), stderr.String()}
}

func TestWithoutAReachableServerItSaysSoAndPassesWithoutStartingOne(t *testing.T) {
	f := newRexFixture(t)
	result := f.run(t, []string{"--provider", "rex"})
	if result.code != 0 || !strings.Contains(result.stdout, "rex: no Rex server reachable (Error: no Rex server): primitives skipped") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	data, _ := os.ReadFile(f.log)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.Contains(line, "--autostart=false") {
			t.Fatalf("a call without --autostart=false: %s", line)
		}
	}
}

func TestInARexTerminalItRunsTheReadOnlyPrimitives(t *testing.T) {
	f := newRexFixture(t)
	result := f.run(t, []string{"--provider", "rex"}, "FAKE_REX_UP=1", "REX_BLOCK=block:01")
	if result.code != 0 || !strings.Contains(result.stdout, "rex: rex provider primitives (fake: session:01 block:01) passed") {
		t.Fatalf("%d %s %s", result.code, result.stdout, result.stderr)
	}
	data, _ := os.ReadFile(f.log)
	if strings.Contains(string(data), " new") || strings.Contains(string(data), " close") {
		t.Fatalf("a write call: %s", data)
	}
	result = f.run(t, []string{"--provider", "rex"}, "FAKE_REX_UP=1", "FAKE_SMOKE_EXIT=1")
	if result.code != 1 || !strings.Contains(result.stderr, "rex provider primitives (fake: no pane)") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

func TestTheProviderIsRequired(t *testing.T) {
	f := newRexFixture(t)
	if result := f.run(t, nil); result.code != 2 || !strings.Contains(result.stderr, "--provider") {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
}

// ProviderWriteTerminalGuardTests: the direct --write guard uses the providers' terminal identity before opening
// anything (the read-only smoke and the write stood in for).
func TestTheDirectWriteGuardOpensNothingOutsideItsTerminal(t *testing.T) {
	saved := providerWrite
	t.Cleanup(func() { providerWrite = saved })
	for _, item := range []struct {
		provider string
		environ  []string
		reason   string // "": the write runs
	}{
		{"herdr", []string{"HERDR_ENV=1"}, "HERDR_PANE_ID is unset"},
		{"herdr", []string{"HERDR_PANE_ID=w1:p1", "REX_BLOCK=block:01"}, ""},
		{"rex", []string{"HERDR_PANE_ID=w1:p1", "REX_BLOCK=block:01"}, "current Herdr pane owns it"},
		{"rex", []string{"HERDR_ENV=1", "REX_BLOCK=block:01"}, ""},
	} {
		var wrote []string
		providerWrite = func(_ *providerSmoke, name string) string { wrote = append(wrote, name); return "write smoke" }
		getenv := func(key string) string {
			for _, entry := range item.environ {
				if value, ok := strings.CutPrefix(entry, key+"="); ok {
					return value
				}
			}
			return ""
		}
		reason := ProviderWriteTerminalReason(item.provider, getenv)
		if item.reason == "" && reason != "" || !strings.Contains(reason, item.reason) {
			t.Fatalf("%v: reason %q", item, reason)
		}
		// Through the command: the read-only part is the rex fake's (no server), then the guard.
		f := newRexFixture(t)
		if item.provider == "herdr" {
			continue // the herdr smoke's read-only part needs the herdr fixture: the guard itself is checked above
		}
		result := f.run(t, []string{"--provider", item.provider, "--write"}, item.environ...)
		if item.reason != "" && (result.code != 1 || !strings.Contains(result.stderr, item.reason) || len(wrote) > 0) {
			t.Fatalf("%v: %d %s %v", item, result.code, result.stderr, wrote)
		}
		if item.reason == "" && (result.code != 0 || !slices.Equal(wrote, []string{item.provider})) {
			t.Fatalf("%v: %d %s %v", item, result.code, result.stderr, wrote)
		}
	}
}

// writeFixture is --write against the fake loomux on the Rex provider (its own session from the fake rex).
func writeFixture(t *testing.T, extra ...string) ([]string, probeRun) {
	t.Helper()
	f := newRexFixture(t)
	log := filepath.Join(f.dir, "tools.log")
	tag := "smoke-" + strconv.Itoa(os.Getpid())
	result := f.run(t, []string{"--provider", "rex", "--write"}, append([]string{"FAKE_REX_UP=1", "REX_BLOCK=block:01",
		"FAKE_TOOLS_LOG=" + log, "FAKE_TOOLS_TAG=" + tag}, extra...)...)
	data, _ := os.ReadFile(log)
	var calls []string
	if text := strings.TrimSpace(string(data)); text != "" {
		calls = strings.Split(text, "\n")
	}
	return calls, result
}

func TestItRunsJobAndServiceOnItsProviderAndAReadyPatternOffTheCommandLine(t *testing.T) {
	calls, result := writeFixture(t)
	if result.code != 0 {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
	var steps []string
	for _, call := range calls {
		fields := strings.Fields(call)
		if fields[0] != "rex" {
			t.Fatalf("not on the rex backend: %s", call)
		}
		steps = append(steps, fields[1]+" "+fields[2])
	}
	if !slices.Equal(steps, []string{"loomux-job run", "loomux-job wait", "loomux-job status", "loomux-job clean",
		"loomux-service start", "loomux-service list", "loomux-service stop"}) {
		t.Fatalf("%v", steps)
	}
	start := calls[4]
	if !strings.Contains(start, "--workspace session:01") {
		t.Fatalf("not its own session: %s", start)
	}
	tag := "smoke-" + strconv.Itoa(os.Getpid())
	ready := regexp.MustCompile(regexp.QuoteMeta(tag + "-up"))
	command := start[strings.Index(start, " -- ")+4:]
	if ready.MatchString(command) {
		t.Fatalf("the ready pattern matches the typed command: %s", command)
	}
	script := strings.TrimPrefix(command, "sh -c ")
	printed, err := exec.Command("sh", "-c", strings.Replace(script, "exec sleep 600", "exit 0", 1)).Output()
	if err != nil || string(printed) != tag+"-up\n" {
		t.Fatalf("%q %v", printed, err)
	}
}

func TestAFailedServiceStepStillStopsTheServiceItStarted(t *testing.T) {
	calls, result := writeFixture(t, "FAKE_TOOLS_FAIL=loomux-service list")
	tag := "smoke-" + strconv.Itoa(os.Getpid())
	if result.code != 1 || calls[len(calls)-1] != "rex loomux-service stop "+tag || slices.Contains(calls, "rex loomux-job stop "+tag) {
		t.Fatalf("%d %v", result.code, calls)
	}
}

func TestAFailedJobStepStopsAndCleansTheJobAndStartsNoService(t *testing.T) {
	calls, result := writeFixture(t, "FAKE_TOOLS_FAIL=loomux-job wait")
	tag := "smoke-" + strconv.Itoa(os.Getpid())
	if result.code != 1 || len(calls) < 2 || calls[len(calls)-2] != "rex loomux-job stop "+tag ||
		calls[len(calls)-1] != "rex loomux-job clean "+tag {
		t.Fatalf("%d %v", result.code, calls)
	}
	for _, call := range calls {
		if strings.Contains(call, "loomux-service") {
			t.Fatalf("a service was started: %v", calls)
		}
	}
}

// #334: --write runs loomux-job and loomux-service beside the checkout's loomux, which run either backend's entry in
// their own process: it links only those two there, no herdr-job or herdr-service.
func TestTheWriteSmokeLinksOnlyTheLoomuxCommandsBesideTheCheckoutBinary(t *testing.T) {
	f := newRexFixture(t)
	result := f.run(t, []string{"--provider", "rex", "--write"}, "FAKE_REX_UP=1", "REX_BLOCK=block:01",
		"FAKE_TOOLS_LOG="+filepath.Join(f.dir, "tools.log"), "FAKE_TOOLS_TAG=smoke-"+strconv.Itoa(os.Getpid()))
	if result.code != 0 {
		t.Fatalf("%d %s", result.code, result.stderr)
	}
	entries, err := os.ReadDir(filepath.Dir(f.loomux))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{"loomux", "loomux-job", "loomux-service"}) {
		t.Fatalf("beside the checkout's loomux: %v", names)
	}
}

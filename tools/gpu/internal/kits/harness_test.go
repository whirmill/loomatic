package kits

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/gpu/internal/gputest"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/pyjson"
)

// closedPort is a port on 127.0.0.1 where nothing listens, held for the test: a bound socket that never listens
// refuses every connection, and no other process can bind the port meanwhile (a port freed and reused races).
func closedPort(t testing.TB) int {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	address, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return address.(*syscall.SockaddrInet4).Port
}

// raises is whether fn raises the Python exception kind (a *py.Exception panic); another panic goes on.
func raises(kind string, fn func()) bool {
	err := py.Catch(fn)
	exception, ok := err.(*py.Exception)
	return ok && exception.Kind == kind
}

// at is the object at a path of keys (an int key indexes a list).
func at(value any, path ...any) py.Object {
	for _, key := range path {
		switch k := key.(type) {
		case string:
			value = py.Get(value, k)
		case int:
			value = value.([]any)[k]
		}
	}
	object, _ := value.(py.Object)
	return object
}

// list is the list at a path of keys.
func list(value any, path ...any) []any {
	for _, key := range path {
		switch k := key.(type) {
		case string:
			value = py.Get(value, k)
		case int:
			value = value.([]any)[k]
		}
	}
	items, _ := value.([]any)
	return items
}

// number is a JSON number value as the decoder gives it.
func number(text string) pyjson.Number { return pyjson.Number(text) }

// mutated is the JSON text of doc (decoded afresh from text) after mutate.
func mutated(t testing.TB, text string, mutate func(doc py.Object)) string {
	t.Helper()
	doc := gputest.Object(t, text)
	mutate(doc)
	return gputest.Dumps(t, doc)
}

// clone is a deep copy of a JSON value.
func clone(t testing.TB, value any) any {
	t.Helper()
	return gputest.Loads(t, gputest.Dumps(t, value))
}

// rowsOf are the table lines of a launcher's output that start with a digit, split on whitespace.
func rowsOf(output string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && trimmed[0] >= '0' && trimmed[0] <= '9' {
			rows = append(rows, strings.Fields(line))
		}
	}
	return rows
}

func firstColumn(rows [][]string) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row[0])
	}
	return out
}

// stateFile reads a KEY=VALUE record ({} when absent).
func stateFile(t testing.TB, path string) map[string]string {
	t.Helper()
	out := map[string]string{}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return out
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range py.SplitLines(string(data)) {
		key, value, _ := strings.Cut(line, "=")
		out[key] = value
	}
	return out
}

// runLauncher runs a launcher with exactly environ (the Python suites' env dict), stdin and a 60 s limit.
func runLauncher(t testing.TB, environ []string, stdin string, argv ...string) gputest.Result {
	t.Helper()
	return gputest.Run(t, environ, stdin, "", 60*time.Second, argv...)
}

// withEnv is environ with KEY=VALUE entries set (replacing earlier ones).
func withEnv(environ []string, extra ...string) []string {
	keys := map[string]bool{}
	for _, entry := range extra {
		key, _, _ := strings.Cut(entry, "=")
		keys[key] = true
	}
	var out []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[key] {
			out = append(out, entry)
		}
	}
	return append(out, extra...)
}

// withoutEnv is environ without the named variables.
func withoutEnv(environ []string, names ...string) []string {
	var out []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		drop := false
		for _, name := range names {
			drop = drop || key == name
		}
		if !drop {
			out = append(out, entry)
		}
	}
	return out
}

func envValue(environ []string, name string) string {
	value := ""
	for _, entry := range environ {
		if key, rest, ok := strings.Cut(entry, "="); ok && key == name {
			value = rest
		}
	}
	return value
}

func mkdir(t testing.TB, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func contains(t testing.TB, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("missing %q in:\n%s", want, text)
	}
}

func lacks(t testing.TB, text, unwanted string) {
	t.Helper()
	if strings.Contains(text, unwanted) {
		t.Errorf("unexpected %q in:\n%s", unwanted, text)
	}
}

func ok(t testing.TB, result gputest.Result) {
	t.Helper()
	if result.Code != 0 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", result.Code, result.Stdout, result.Stderr)
	}
}

func failed(t testing.TB, result gputest.Result) {
	t.Helper()
	if result.Code == 0 {
		t.Errorf("exit 0, want a failure\nstdout:\n%s\nstderr:\n%s", result.Stdout, result.Stderr)
	}
}

var _ = filepath.Join

// systemPath is the PATH a launcher gets besides the shim: the system directories and sbin (ssh-keygen, sed, awk).
func systemPath() string { return gokit.SystemPathSbin() }

// realPython is python3 for the remote scripts, which stay Python (they run on the rented machine): the test skips
// where it is absent.
func realPython(t testing.TB) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed: the remote scripts stay Python")
	}
	return python
}

// nodeBinary is node for the Pi extension's offline tests (skipped where it is absent).
func nodeBinary(t testing.TB) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node runs the Pi extension offline")
	}
	return node
}

// raisesWith is whether fn raises the Python exception kind with text in its message.
func raisesWith(kind, text string, fn func()) bool {
	err := py.Catch(fn)
	exception, ok := err.(*py.Exception)
	return ok && exception.Kind == kind && strings.Contains(exception.Message, text)
}

func regexpMust(pattern string) *regexp.Regexp { return regexp.MustCompile(pattern) }

// jsonMarshal is json.Marshal as text.
func jsonMarshal(value any) (string, error) {
	data, err := json.Marshal(value)
	return string(data), err
}

// installerDriver runs the installer's own engine (still Python until the installer is ported, stage 7) on a home,
// as the Python suites ran it: "opt-in" prints its installed opt-in components as JSON, "record COMPONENTS" writes
// the install record, "install COMPONENTS" applies them with every subprocess (and, for a GPU kit, every credential read) refused.
const installerDriver = `
import contextlib, io, json, sys, tomllib
from pathlib import Path
from unittest.mock import patch
repo, home, action = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
sys.path[:0] = [str(repo / "installer/lib/loomatic_installer"), str(repo / "tools/gpu/install"), str(repo / "tools/gpu/lib")]
sys.dont_write_bytecode = True
from bootstrap import BootstrapApp
manifest = tomllib.loads((repo / "installer/manifest.toml").read_text())
app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
if action == "opt-in":
    print(json.dumps(sorted(app.installed_opt_in_components())))
elif action == "record":
    with contextlib.redirect_stdout(io.StringIO()):
        app.write_install_record(components=json.loads(sys.argv[4]))
else:
    components = json.loads(sys.argv[4])
    # A GPU kit reads no credential; the Pi component reads its API keys (none here), as the Python suites ran it.
    keys = contextlib.nullcontext() if "pi" in components else patch.object(
        BootstrapApp, "pi_api_keys", side_effect=AssertionError("credential read"))
    with contextlib.redirect_stdout(io.StringIO()), keys, \
            patch("subprocess.run", side_effect=AssertionError("external bootstrap command")):
        app.apply_install(components=components, dependencies=[], skip_dependency_install=True,
                          deps_only=False)
`

// installer runs installerDriver ACTION [ARG] for the component home; it returns the driver's stdout.
func installer(t *testing.T, python string, h *componentHome, action string, args ...string) string {
	t.Helper()
	environ := []string{"PATH=" + systemPath()}
	for key, value := range h.environ {
		if key != "PATH" {
			environ = append(environ, key+"="+value)
		}
	}
	result := runLauncher(t, environ, "", append([]string{python, "-I", "-B", "-c", installerDriver, gputest.Repo(), h.home, action}, args...)...)
	ok(t, result)
	return result.Stdout
}

// fakeMetrics serves a Prometheus text a test changes while a watcher reads it.
type fakeMetrics struct {
	mutex sync.Mutex
	text  string
}

func (f *fakeMetrics) set(text string) {
	f.mutex.Lock()
	f.text = text
	f.mutex.Unlock()
}

func (f *fakeMetrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mutex.Lock()
	text := f.text
	f.mutex.Unlock()
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(200)
	_, _ = io.WriteString(w, text)
}

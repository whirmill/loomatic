package viaegress

// The Python suite's tests (tools/helpers/tests/test_via_egress.py), one to one: the command runs as a process (this
// test binary, made the via-egress command by runMain) against a local fake forward.

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// runMain makes this test binary the via-egress command when a test starts it with the variable set.
const runMain = "VIA_EGRESS_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

// fakeForward is a listener on 127.0.0.1 that answers each SOCKS5 greeting with answer and closes.
func fakeForward(t *testing.T, answer []byte) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			greeting := make([]byte, 3)
			if _, err := readFull(conn, greeting); err == nil && bytes.Equal(greeting, []byte{5, 1, 0}) {
				conn.Write(answer)
			}
			conn.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func readFull(conn net.Conn, buffer []byte) (int, error) {
	read := 0
	for read < len(buffer) {
		count, err := conn.Read(buffer[read:])
		read += count
		if err != nil {
			return read, err
		}
	}
	return read, nil
}

// closedPort is a port on 127.0.0.1 where nothing listens, held for the test: a bound socket that never listens
// refuses every connection, and no other process can bind the port meanwhile.
func closedPort(t *testing.T) int {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return name.(*syscall.SockaddrInet4).Port
}

type result struct {
	code           int
	stdout, stderr string
}

// run starts the command with args; extra KEY=VALUE entries win over the hermetic environment, from which the proxy
// and via-egress variables are dropped.
func run(t *testing.T, args []string, extra ...string) result {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var base []string
	for _, entry := range gokit.Env(t) {
		key, _, _ := strings.Cut(entry, "=")
		lower := strings.ToLower(key)
		if lower == "https_proxy" || lower == "all_proxy" || strings.HasPrefix(key, "VIA_EGRESS_") ||
			strings.HasPrefix(key, "VIA_MAC_EGRESS_") {
			continue
		}
		base = append(base, entry)
	}
	command := exec.Command(self, args...)
	command.Env = gokit.With(base, append([]string{runMain + "=1"}, extra...)...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

func port(number int) string { return "VIA_EGRESS_PORT=" + strconv.Itoa(number) }

func TestUpSetsTheProxyForThatCommandOnly(t *testing.T) {
	forward := fakeForward(t, []byte{5, 0})
	got := run(t, []string{"sh", "-c", `printf "%s|%s|%s|%s|%s\n" "$HTTPS_PROXY" "$https_proxy" "$ALL_PROXY" "$all_proxy" "${HTTP_PROXY:-none}"`},
		port(forward), "PATH="+gokit.SystemPath())
	proxy := "socks5h://127.0.0.1:" + strconv.Itoa(forward)
	if got.code != 0 || got.stdout != strings.Repeat(proxy+"|", 4)+"none\n" {
		t.Errorf("proxied command: %+v", got)
	}
	if got := run(t, []string{"sh", "-c", "exit 7"}, port(forward), "PATH="+gokit.SystemPath()); got.code != 7 {
		t.Errorf("exit status not passed through: %+v", got)
	}
	check := run(t, []string{"--check"}, port(forward), "VIA_EGRESS_SERVICE=egress-x")
	if check.code != 0 || check.stdout != "via-egress: forward up on 127.0.0.1:"+strconv.Itoa(forward)+
		" (loomux-service egress-x on the egress machine)\n" {
		t.Errorf("--check: %+v", check)
	}
	missing := run(t, []string{"no-such-command-xyz"}, port(forward), "PATH="+gokit.SystemPath())
	if missing.code != 127 || !strings.Contains(missing.stderr, "cannot run no-such-command-xyz") {
		t.Errorf("missing command: %+v", missing)
	}
}

func TestTheFormerVariableNamesAreNoLongerRead(t *testing.T) {
	forward := fakeForward(t, []byte{5, 0})
	// The forward is up on the new port name; the former service name alone must not be picked up.
	got := run(t, []string{"--check"}, port(forward), "VIA_MAC_EGRESS_SERVICE=egress-old")
	if got.code != 0 || !strings.Contains(got.stdout, "127.0.0.1:"+strconv.Itoa(forward)) ||
		strings.Contains(got.stdout+got.stderr, "egress-old") {
		t.Errorf("%+v", got)
	}
}

func TestDownNamesTheRestartOnTheEgressMachineAndRunsNothing(t *testing.T) {
	closed := closedPort(t)
	marker := filepath.Join(t.TempDir(), "via-egress-ran")
	got := run(t, []string{"touch", marker}, port(closed), "VIA_EGRESS_SERVICE=egress-socks-box", "PATH="+gokit.SystemPath())
	if got.code != Unavailable {
		t.Errorf("exit %d, want 69: %+v", got.code, got)
	}
	for _, want := range []string{
		"forward on 127.0.0.1:" + strconv.Itoa(closed) + " is down",
		"Ask the coordinator to bring it back on the egress machine: `loomux-service restart egress-socks-box` if " +
			"`loomux-service list` there still shows it",
		"else start the forward again as it was set up on the egress machine (a reverse SOCKS forward kept by a " +
			"loomux-service there; its setup is machine-local, see docs/orchestration.md, \"Borrowed network egress\")",
	} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, got.stderr)
		}
	}
	if strings.Contains(got.stderr, "herdr-service") || strings.Contains(got.stderr, "Mac") {
		t.Errorf("stale wording: %q", got.stderr)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although the forward is down")
	}
	// Without VIA_EGRESS_SERVICE the name is never guessed from this host's name.
	fallback := run(t, []string{"--check"}, port(closed))
	if fallback.code != Unavailable || !strings.Contains(fallback.stderr,
		"`loomux-service restart <the service forwarding this port (loomux-service list there)>`") {
		t.Errorf("%+v", fallback)
	}
}

func TestAStoppedRecordDoesNotMakeAMissingForwardUsable(t *testing.T) {
	state := t.TempDir()
	closed := closedPort(t)
	record, _ := json.Marshal(map[string]any{"stopped_at": 1, "command": []string{"ssh", "-N", "-R",
		"127.0.0.1:" + strconv.Itoa(closed), "box"}})
	if err := os.MkdirAll(filepath.Join(state, "herdr-service"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "herdr-service", "egress-x.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
	got := run(t, []string{"--check"}, "XDG_STATE_HOME="+state, port(closed), "VIA_EGRESS_SERVICE=egress-x")
	if got.code != Unavailable || !strings.Contains(got.stderr, "`loomux-service restart egress-x` if `loomux-service list` "+
		"there still shows it (including stopped or gone)") {
		t.Errorf("%+v", got)
	}
}

func TestAListenerThatIsNotSOCKS5IsDown(t *testing.T) {
	forward := fakeForward(t, []byte("HTTP/1.1 400\r\n"))
	got := run(t, []string{"--check"}, port(forward))
	if got.code != Unavailable || !strings.Contains(got.stderr, "is not a SOCKS5 forward") {
		t.Errorf("%+v", got)
	}
}

func TestUsage(t *testing.T) {
	if got := run(t, nil); got.code != 2 {
		t.Errorf("no arguments: %+v", got)
	}
	help := run(t, []string{"--help"})
	if help.code != 0 || !strings.Contains(help.stdout, "via-egress <command>") ||
		!strings.Contains(help.stdout, "including stopped or\ngone") || strings.Contains(help.stdout, "Mac") {
		t.Errorf("--help: %+v", help)
	}
	if got := run(t, []string{"--check"}, "VIA_EGRESS_PORT=nope"); got.code == 0 ||
		got.stderr != "via-egress: VIA_EGRESS_PORT='nope' is not a port\n" {
		t.Errorf("bad port: %+v", got)
	}
}

// execvpe searches env's PATH as os.execvpe does: a slash runs the file as it is; a directory's error other than a
// missing file (a permission denied) wins over a later missing file.
func TestExecSearchesThePathLikeExecvpe(t *testing.T) {
	var tried []string
	fail := func(errno syscall.Errno) func(string, []string, []string) error {
		return func(path string, argv, env []string) error {
			tried = append(tried, path)
			if strings.HasPrefix(path, "/denied") {
				return syscall.EACCES
			}
			return errno
		}
	}
	err := execvpe("tool", []string{"tool"}, []string{"PATH=/a:/denied/:/b:"}, fail(syscall.ENOENT))
	if !errors.Is(err, syscall.EACCES) || strings.Join(tried, ",") != "/a/tool,/denied/tool,/b/tool,tool" {
		t.Errorf("err %v, tried %q", err, tried)
	}
	tried = nil
	if err := execvpe("./x", nil, nil, fail(syscall.ENOENT)); !errors.Is(err, syscall.ENOENT) || len(tried) != 1 {
		t.Errorf("slash: err %v, tried %q", err, tried)
	}
	tried = nil
	execvpe("tool", nil, []string{"HOME=/h"}, fail(syscall.ENOENT))
	if strings.Join(tried, ",") != "/bin/tool,/usr/bin/tool" {
		t.Errorf("no PATH: tried %q", tried)
	}
}

// Package viaegress runs one command with its HTTPS traffic leaving from the egress machine (borrowed network egress,
// docs/orchestration.md), the port of tools/helpers/bin/via-egress: it checks that the reverse SOCKS forward on
// 127.0.0.1 answers a SOCKS5 greeting, then execs the command with the proxy variables set for it alone. A forward
// that is down runs nothing (exit 69) and names how the coordinator brings it back.
package viaegress

import (
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// Unavailable is EX_UNAVAILABLE: the forward is down.
const Unavailable = 69

// greetingTimeout bounds the connection and the greeting's answer (the Python's socket timeout).
const greetingTimeout = 3 * time.Second

// defaultPath is os.defpath, execvpe's search path without PATH.
const defaultPath = "/bin:/usr/bin"

const doc = "Run one command with its HTTPS traffic leaving from the egress machine (borrowed network egress).\n" +
	"\n" +
	"  via-egress <command> [args...]\n" +
	"  via-egress --check\n" +
	"\n" +
	"The egress machine's loomux-service (Rex or Herdr) opens a reverse SOCKS forward on this machine's\n" +
	"127.0.0.1:1080 (docs/orchestration.md, \"Borrowed network egress\"). This\n" +
	"helper first checks that the forward answers a SOCKS5 greeting. When it does\n" +
	"not, it exits 69 and says how the coordinator brings it back on the egress machine:\n" +
	"`loomux-service restart` if the service is listed there (including stopped or\n" +
	"gone), else starting the forward again as it was set up there (the setup is\n" +
	"machine-local and the user's; that docs section documents none). A lane asks\n" +
	"the coordinator to do either. When the forward answers, the helper runs the command with\n" +
	"HTTPS_PROXY, https_proxy, ALL_PROXY and all_proxy set to\n" +
	"socks5h://127.0.0.1:<port> for that command only: never export these in a shell\n" +
	"or profile, since every other host would then go through the egress machine too,\n" +
	"and its forward opens only the hosts on its allowlist.\n" +
	"\n" +
	"--check only checks the forward and says so (exit 0 up, 69 down).\n" +
	"\n" +
	"Environment: VIA_EGRESS_PORT (default 1080) and VIA_EGRESS_SERVICE, the\n" +
	"forward's loomux-service name on the egress machine, used in messages (not\n" +
	"guessed: without it they point at `loomux-service list` there).\n" +
	"\n" +
	"The greeting proves only that the forward is up. Whether the egress machine is\n" +
	"on the expected network shows in the egress IP:\n" +
	"`via-egress curl -s https://ifconfig.me`.\n"

// Deps are the command's seams; the zero value is the real process (its environment, stdio and execve).
type Deps struct {
	Environ        []string
	Stdout, Stderr io.Writer
	Exec           func(path string, argv, env []string) error // replaces the process; returns only on failure
}

func (d *Deps) fill() {
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Exec == nil {
		d.Exec = syscall.Exec
	}
}

// exitError ends the run with Python's SystemExit(message): the message on stderr, exit 1.
type exitError struct{ message string }

func (e *exitError) Error() string { return e.message }

// setting is VIA_EGRESS_<name> and its value ("" when unset).
func setting(environ []string, name string) (string, string) {
	key := "VIA_EGRESS_" + name
	value, _ := py.Getenv(environ, key)
	return key, value
}

// Port is the forward's port: VIA_EGRESS_PORT, default 1080.
func Port(environ []string) (int, error) {
	key, raw := setting(environ, "PORT")
	if raw == "" {
		raw = "1080"
	}
	number, err := strconv.Atoi(raw)
	if strings.Trim(raw, "0123456789") != "" || err != nil || number <= 0 || number >= 65536 {
		return 0, &exitError{fmt.Sprintf("via-egress: %s=%s is not a port", key, py.Repr(raw))}
	}
	return number, nil
}

// service is the forwarding loomux-service's name when VIA_EGRESS_SERVICE says it; never guessed from this host's name.
func service(environ []string) string {
	if _, name := setting(environ, "SERVICE"); name != "" {
		return name
	}
	return "<the service forwarding this port (loomux-service list there)>"
}

// ForwardState is "up" when 127.0.0.1:<port> answers a SOCKS5 greeting (no authentication), else why not.
func ForwardState(port int) string {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), greetingTimeout)
	if err != nil {
		return "down (" + reason(err) + ")"
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(greetingTimeout))
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return "down (" + reason(err) + ")"
	}
	answer := make([]byte, 2)
	count, err := conn.Read(answer) // one recv(2): it may return fewer bytes
	if err != nil && err != io.EOF {
		return "down (" + reason(err) + ")"
	}
	if count == 2 && answer[0] == 5 && answer[1] == 0 {
		return "up"
	}
	return "not a SOCKS5 forward"
}

// reason is an OSError's strerror, or "timed out" for a socket timeout.
func reason(err error) string {
	if netError, ok := err.(net.Error); ok && netError.Timeout() {
		return "timed out"
	}
	return py.Strerror(err)
}

// execvpe is os.execvpe: a file with a slash is run as it is; otherwise each directory of env's PATH in turn, the
// first error other than a missing file or directory winning over the last one.
func execvpe(file string, argv, env []string, run func(string, []string, []string) error) error {
	if strings.Contains(file, "/") {
		return run(file, argv, env)
	}
	search, ok := py.Getenv(env, "PATH")
	if !ok {
		search = defaultPath
	}
	var saved, last error
	for _, dir := range strings.Split(search, ":") {
		full := file
		if dir != "" {
			full = strings.TrimSuffix(dir, "/") + "/" + file
			if dir == "/" {
				full = "/" + file
			}
		}
		err := run(full, argv, env)
		last = err
		if errno, isErrno := py.Errno(err); !isErrno || (errno != syscall.ENOENT && errno != syscall.ENOTDIR) {
			if saved == nil {
				saved = err
			}
		}
	}
	if saved != nil {
		return saved
	}
	return last
}

// Main runs via-egress with argv (without the program name).
func Main(argv []string, deps Deps) int {
	deps.fill()
	if len(argv) == 0 || argv[0] == "-h" || argv[0] == "--help" {
		fmt.Fprintln(deps.Stdout, py.Strip(doc))
		if len(argv) > 0 {
			return 0
		}
		return 2
	}
	port, err := Port(deps.Environ)
	if err != nil {
		fmt.Fprintln(deps.Stderr, err)
		return 1
	}
	if state := ForwardState(port); state != "up" {
		fmt.Fprintf(deps.Stderr, "via-egress: the borrowed-egress forward on 127.0.0.1:%d is %s. Ask the coordinator "+
			"to bring it back on the egress machine: `loomux-service restart %s` if `loomux-service "+
			"list` there still shows it (including stopped or gone), else start the forward again as it was "+
			"set up on the egress machine (a reverse SOCKS forward kept by a loomux-service there; its setup is "+
			"machine-local, see docs/orchestration.md, \"Borrowed network egress\").\n", port, state,
			service(deps.Environ))
		return Unavailable
	}
	if len(argv) == 1 && argv[0] == "--check" {
		fmt.Fprintf(deps.Stdout, "via-egress: forward up on 127.0.0.1:%d (loomux-service %s on the egress machine)\n", port,
			service(deps.Environ))
		return 0
	}
	proxy := "socks5h://127.0.0.1:" + strconv.Itoa(port)
	env := withSet(deps.Environ, "HTTPS_PROXY="+proxy, "https_proxy="+proxy, "ALL_PROXY="+proxy, "all_proxy="+proxy)
	err = execvpe(argv[0], argv, env, deps.Exec)
	fmt.Fprintf(deps.Stderr, "via-egress: cannot run %s: %s\n", argv[0], py.Strerror(err))
	return 127
}

// withSet is environ with each KEY=VALUE of extra set: a key already there keeps its place (a dict's update).
func withSet(environ []string, extra ...string) []string {
	out := append([]string{}, environ...)
	for _, entry := range extra {
		key, _, _ := strings.Cut(entry, "=")
		replaced := false
		for index, existing := range out {
			if existingKey, _, _ := strings.Cut(existing, "="); existingKey == key {
				if !replaced {
					out[index] = entry
					replaced = true
				} else {
					out[index] = ""
				}
			}
		}
		if !replaced {
			out = append(out, entry)
		}
	}
	kept := out[:0]
	for _, entry := range out {
		if entry != "" {
			kept = append(kept, entry)
		}
	}
	return kept
}

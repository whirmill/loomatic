package shared

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// BackendNames are the backends, in no preferred order (alphabetical; neither is a default).
var BackendNames = []string{"herdr", "rex"}

// BackendLabels name them in messages.
var BackendLabels = map[string]string{"herdr": "Herdr", "rex": "Rex"}

// ExUnavailable is a recorded gap (exit 69), never a lane result.
const ExUnavailable = 69

// SelectEnv selects the backend of a mux tool before anything else.
const SelectEnv = "LOOMUX_BACKEND"

// Capability is one row of docs/loomux.md's capability table.
type Capability struct {
	Flag string // the table's Flag column
	Row  string // the start of the row's first cell
	Gap  string // what is missing and what would close it
}

// The capabilities.
var (
	ProgramStatus = Capability{"program-status", "Status of any program in the sidebar",
		"status of any program (jobs, services, waits) in the sidebar; Herdr shows lifecycle only for " +
			"known agents (an upstream request)"}
	PaneStateHook = Capability{"pane-state-hook", "A hook on a pane's state change",
		"a hook on a pane's state change (Herdr's laneguard plugin); Rex runs no server hook on a " +
			"block's state"}
	TimerChecks = Capability{"timer-checks", "Timer-based checks",
		"timer-based checks (a stalled lane, a fallback notice); neither backend runs them"}
	LinuxLocalUI = Capability{"linux-local-ui", "Local interface on Linux",
		"a local interface on Linux; Rex on Linux is a server, driven from its apps or the CLI"}
	NativeApps = Capability{"native-apps", "Apps",
		"native macOS and iOS apps; Herdr's own is its terminal UI"}
	AgentBlockedKind = Capability{"agent-blocked-kind", "agy's sign-in at `lane start`",
		"why an agent is blocked (agy's sign-in, kind auth); Herdr's agent status has no blocked kind"}
	AllCapabilities = []Capability{ProgramStatus, PaneStateHook, TimerChecks, LinuxLocalUI, NativeApps,
		AgentBlockedKind}
)

// Capabilities is which backend has each capability.
var Capabilities = map[string][]Capability{
	"herdr": {PaneStateHook, LinuxLocalUI},
	"rex":   {ProgramStatus, NativeApps, AgentBlockedKind},
}

// HasCapability is whether backend has capability.
func HasCapability(backend string, capability Capability) bool {
	for _, held := range Capabilities[backend] {
		if held == capability {
			return true
		}
	}
	return false
}

// CapabilityGap is the refusal of command on a backend without capability.
func CapabilityGap(backend string, capability Capability, command string) string {
	return fmt.Sprintf("%s needs %s: the %s backend lacks capability %s "+
		"(docs/loomux.md, Capability differences); it is not emulated", command, capability.Gap, BackendLabels[backend],
		capability.Flag)
}

// ExitError is an exit status a command must end with (Python's SystemExit), its lines already printed.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit %d", e.Code) }

// RefuseCapability prints the gap and returns the exit-69 error (nothing changed, not a lane result).
func RefuseCapability(stderr io.Writer, backend string, capability Capability, command, prog string) error {
	lead := ""
	if prog != "" {
		lead = prog + ": "
	}
	fmt.Fprintf(stderr, "%s%s\n", lead, CapabilityGap(backend, capability, command))
	fmt.Fprintf(stderr, "%snothing was changed (not a lane result)\n", lead)
	return &ExitError{ExUnavailable}
}

// RequireCapability returns nil when backend has capability, else RefuseCapability.
func RequireCapability(stderr io.Writer, backend string, capability Capability, command, prog string) error {
	if HasCapability(backend, capability) {
		return nil
	}
	return RefuseCapability(stderr, backend, capability, command, prog)
}

// NotImplemented is the exit-69 placeholder: a second-class combination a subcommand cannot serve yet.
func NotImplemented(stderr io.Writer, feature, target, issue, prog string) error {
	lead := ""
	if prog != "" {
		lead = prog + ": "
	}
	fmt.Fprintf(stderr, "%snot implemented yet on %s: %s\n", lead, target, feature)
	if issue != "" {
		fmt.Fprintf(stderr, "%sissue: %s\n", lead, issue)
	}
	fmt.Fprintf(stderr, "%snothing was changed (not a lane result)\n", lead)
	return &ExitError{ExUnavailable}
}

// Seam is how one tool finds its multiplexer on one backend.
type Seam struct {
	CLI     string   // the multiplexer CLI it calls
	CLIEnv  []string // variables naming that CLI, the first set wins; else CLI on PATH
	PaneEnv []string // variables naming the caller's pane or block
	Records []string // the record directory under XDG_STATE_HOME
}

// Seams is each tool's seam on each backend.
var Seams = map[string]map[string]Seam{
	"lane": {
		"herdr": {CLI: "herdr", PaneEnv: []string{"HERDR_PANE_ID", "HERDR_ENV"}},
		"rex":   {CLI: "rex", CLIEnv: []string{"LANE_REX", "LOOMUX_SERVICE_REX"}, PaneEnv: []string{"REX_BLOCK"}},
	},
	"loomux-job": {
		"herdr": {"herdr", []string{"LOOMUX_JOB_HERDR"}, []string{"HERDR_PANE_ID", "HERDR_ENV"}, []string{"loomux-job", "herdr"}},
		"rex":   {"rex", []string{"LOOMUX_JOB_REX"}, []string{"REX_BLOCK"}, []string{"loomux-job", "rex"}},
	},
	"loomux-service": {
		"herdr": {"herdr", nil, []string{"HERDR_PANE_ID", "HERDR_ENV"}, []string{"herdr-service"}},
		"rex":   {"rex", []string{"LOOMUX_SERVICE_REX"}, []string{"REX_BLOCK"}, []string{"loomux-service", "rex"}},
	},
}

// SeamEnv is the environment that runs tool through its launcher on backend against the multiplexer CLI in binDir:
// env with LOOMUX_BACKEND set, binDir first on PATH (then commandsDir), every CLIEnv variable naming binDir/<cli>, the
// other backend's pane variables removed.
func SeamEnv(tool, backend, binDir string, env Env, commandsDir string) Env {
	base := Env{}
	if env == nil {
		env = ProcessEnv()
	}
	for key, value := range env {
		base[key] = value
	}
	spec := Seams[tool][backend]
	for _, other := range BackendNames {
		if other != backend {
			for _, name := range Seams[tool][other].PaneEnv {
				delete(base, name)
			}
		}
	}
	base[SelectEnv] = backend
	parts := []string{binDir}
	if commandsDir != "" {
		parts = append(parts, commandsDir)
	}
	if base["PATH"] != "" {
		parts = append(parts, base["PATH"])
	}
	base["PATH"] = strings.Join(parts, ":")
	if spec.CLI != "" {
		for _, name := range spec.CLIEnv {
			base[name] = binDir + "/" + spec.CLI
		}
	}
	return base
}

// HostKinds names one saved machine of each backend in messages.
var HostKinds = map[string]string{"rex": "Rex host", "herdr": "Herdr machine"}

// Host is one saved machine of one backend.
type Host struct {
	Backend   string
	Name      string
	ID        *string
	Enabled   bool
	SSHTarget *string
	Unusable  *string
}

// Object is the host as `loomux hosts --json` prints it (dataclasses.asdict).
func (h Host) Object() *jsonvalue.Object {
	optional := func(value *string) any {
		if value == nil {
			return nil
		}
		return *value
	}
	return jsonvalue.NewObject("backend", h.Backend, "name", h.Name, "id", optional(h.ID), "enabled", h.Enabled,
		"ssh_target", optional(h.SSHTarget), "unusable", optional(h.Unusable))
}

// HostListing is one backend's listing: status "listed", "missing" or "failed" (Error says why).
type HostListing struct {
	Backend string
	Command string
	Status  string
	Error   *string
	Hosts   []Host
}

// Ptr is a pointer to a copy of value (an optional field).
func Ptr[T any](value T) *T { return &value }

// MaxListingBytes and StderrKeepBytes bound a listing command's output.
const (
	MaxListingBytes = 4 << 20
	StderrKeepBytes = 4096
)

// ErrOutputTooLarge is a bounded command that printed more than its limit on stdout.
type ErrOutputTooLarge struct{ Limit int }

func (e *ErrOutputTooLarge) Error() string {
	return fmt.Sprintf("its output is over %d bytes", e.Limit)
}

// readBounded reads pipe into buffer until its end: past limit bytes it signals over and stops reading (a flooding
// command holds no more memory); keep instead keeps the first limit bytes and drops the rest.
func readBounded(pipe io.Reader, buffer *bytes.Buffer, limit int, keep bool, over chan<- struct{}) {
	chunk := make([]byte, 65536)
	for {
		n, err := pipe.Read(chunk)
		if n > 0 {
			if keep {
				buffer.Write(chunk[:min(n, max(0, limit-buffer.Len()))])
			} else {
				buffer.Write(chunk[:n])
				if buffer.Len() > limit {
					close(over)
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// BoundedRun is (exit status, stdout, the start of stderr) of argv, stdin closed; ErrTimeout past timeout and
// ErrOutputTooLarge past limit bytes of stdout, the command killed and reaped either way and its pipes closed (a
// child it left behind may still hold them: never waited for); the start's error when it cannot start. The exit
// status is Python's returncode (negative for the signal that ended it).
func BoundedRun(argv []string, timeout float64, env []string, limit int) (int, []byte, []byte, error) {
	command := Command(argv, env)
	// Its own pipes, not exec's copiers: Wait then reaps the process alone, and the reads end when the pipes close.
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return 0, nil, nil, err
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		outRead.Close()
		outWrite.Close()
		return 0, nil, nil, err
	}
	defer outRead.Close()
	defer errRead.Close()
	command.Stdout, command.Stderr = outWrite, errWrite
	err = command.Start()
	outWrite.Close()
	errWrite.Close()
	if err != nil {
		return 0, nil, nil, err
	}
	var stdout, stderr bytes.Buffer
	over := make(chan struct{})
	read := make(chan struct{}, 2)
	go func() { readBounded(outRead, &stdout, limit, false, over); read <- struct{}{} }()
	go func() { readBounded(errRead, &stderr, StderrKeepBytes, true, nil); read <- struct{}{} }()
	exited := make(chan struct{})
	go func() { command.Wait(); close(exited) }()
	reads, running := 2, true
	stop := func(failure error) (int, []byte, []byte, error) {
		command.Process.Kill()
		if running {
			<-exited // reaped: it cannot hold the pipes, only a child of it can
		}
		outRead.Close()
		errRead.Close()
		for ; reads > 0; reads-- {
			<-read
		}
		return 0, nil, nil, failure
	}
	timer := time.After(seconds(timeout))
	for reads > 0 || running {
		select {
		case <-read:
			reads--
		case <-exited:
			running, exited = false, nil
		case <-over:
			return stop(&ErrOutputTooLarge{limit})
		case <-timer:
			return stop(ErrTimeout)
		}
	}
	select {
	case <-over: // it went over and ended before the loop saw it
		return 0, nil, nil, &ErrOutputTooLarge{limit}
	default:
	}
	return ReturnCode(command.ProcessState), stdout.Bytes(), stderr.Bytes(), nil
}

// ReturnCode is a finished process's status as Python's returncode: negative for the signal that ended it.
func ReturnCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return state.ExitCode()
}

// HostListingJSON is the parsed JSON stdout of a listing command, or the HostListing of its failure (non-nil).
// missingStatus (-1: none) is an exit status that means the CLI is not really installed; empty output is empty.
func HostListingJSON(argv []string, backend, command string, timeout float64, env []string, empty any,
	missingStatus int) (any, *HostListing) {
	kind := HostKinds[backend]
	fail := func(status, message string) (any, *HostListing) {
		return nil, &HostListing{Backend: backend, Command: command, Status: status, Error: &message}
	}
	code, stdout, stderr, err := BoundedRun(argv, timeout, env, MaxListingBytes)
	var tooLarge *ErrOutputTooLarge
	switch {
	case err == nil:
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist):
		return fail("missing", argv[0]+" not found")
	case errors.Is(err, ErrTimeout):
		return fail("failed", fmt.Sprintf("cannot list the saved %ss: %s timed out after %s s", kind, command,
			jsonvalue.FormatG(timeout)))
	case errors.As(err, &tooLarge):
		return fail("failed", fmt.Sprintf("%s failed: %v", command, err))
	default:
		return fail("failed", fmt.Sprintf("cannot list the saved %ss: %s", kind, OSErrorText(err)))
	}
	if missingStatus >= 0 && code == missingStatus {
		return fail("missing", fmt.Sprintf("%s exited %d (not installed)", argv[0], missingStatus))
	}
	detail := strings.Join(strings.Fields(strings.ToValidUTF8(string(stderr), "�")), " ")
	if runes := []rune(detail); len(runes) > 200 {
		detail = string(runes[:200])
	}
	if code != 0 {
		if detail == "" {
			detail = fmt.Sprintf("exit %d", code)
		}
		return fail("failed", fmt.Sprintf("%s failed: %s", command, detail))
	}
	if len(bytes.TrimSpace(stdout)) == 0 {
		return empty, nil
	}
	value, err := jsonvalue.Decode(stdout)
	if err != nil {
		return fail("failed", command+" failed: its output is not JSON")
	}
	return value, nil
}

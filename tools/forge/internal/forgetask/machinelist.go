package forgetask

// The saved machines, whichever multiplexer saved them: Rex hosts and Herdr machines, this machine's backend first (the
// former Python's forge/machine_list.py, removed by #307). They come from the machine registry, `mux hosts --json
// --timeout=S` (docs/loomux.md); loomux is checked at this boundary, not trusted: an exit status it never documents, output
// that is not its schema-1 JSON or over maxRegistryBytes is no registry; a host's ssh_target passes usableTarget and
// its enabled must be a boolean, else the host is listed skipped with the reason. Both sources: one entry per SSH
// target (resolved with `ssh -G`, which never connects); the entry of this machine's backend wins.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/forge/internal/pyjson"
)

const (
	maxRegistryBytes = 16 << 20 // mux's output beyond this is a failure
	stderrKeepBytes  = 4096     // the start of mux's stderr kept for the error
)

var (
	muxHostsStatuses = []int{0, 1, 69} // mux hosts' exit statuses with its document
	backends         = []string{"rex", "herdr"}
	machineKind      = map[string]string{"rex": "Rex host", "herdr": "Herdr machine"}
	listingName      = map[string]string{"rex": "rex hosts", "herdr": "herdr machine list"}
)

// SavedMachine is one saved machine.
type SavedMachine struct {
	Label   string
	Source  string // "rex" or "herdr"
	Target  string // the SSH target; "" when it cannot be driven over SSH (see Skipped)
	Enabled bool
	HerdrID string // the `herdr machine status` key, when Herdr saved it (too)
	Skipped string // why it cannot be driven over SSH
	Local   string // this machine's backend: its entries need no source in their name
	Also    string // the other source, when it saved the same SSH target too
}

// Name is the label in output lines, naming the source when it is not this machine's backend.
func (m SavedMachine) Name() string {
	if m.Source == m.Local {
		return m.Label
	}
	return fmt.Sprintf("%s (%s)", m.Label, machineKind[m.Source])
}

// Matches reports whether label names the machine (its label or its Herdr id).
func (m SavedMachine) Matches(label string) bool {
	return label == m.Label || (m.HerdrID != "" && label == m.HerdrID)
}

// MachineList is the saved machines, the listing errors by source and the sources whose CLI is missing.
type MachineList struct {
	Machines   []SavedMachine
	ErrorOrder []string
	Errors     map[string]string
	Missing    map[string]bool
	Local      string
}

func (l *MachineList) addError(source, message string) {
	if l.Errors == nil {
		l.Errors = map[string]string{}
	}
	if _, ok := l.Errors[source]; !ok {
		l.ErrorOrder = append(l.ErrorOrder, source)
	}
	l.Errors[source] = message
}

// order is the sources, this machine's backend first.
func (l *MachineList) order() []string {
	if l.Local == "herdr" {
		return []string{"herdr", "rex"}
	}
	return slices.Clone(backends)
}

// Kinds is `Rex host or Herdr machine`, naming only the sources whose CLI is installed (both when neither is).
func (l *MachineList) Kinds() string { return l.named(machineKind) }

// Listings names the listing commands the same way.
func (l *MachineList) Listings() string {
	return strings.ReplaceAll(l.named(listingName), " or ", ", ")
}

func (l *MachineList) named(names map[string]string) string {
	var present, all []string
	for _, source := range l.order() {
		all = append(all, names[source])
		if !l.Missing[source] {
			present = append(present, names[source])
		}
	}
	if len(present) == 0 {
		present = all
	}
	return strings.Join(present, " or ")
}

var errOutputTooLarge = errors.New("output too large")

// boundedRun is (exit status, stdout, the start of stderr) of argv, stdin closed; the command is killed past timeout
// (context.DeadlineExceeded) or past limit bytes of stdout (errOutputTooLarge), never waiting for pipes a child it
// left behind still holds.
func (a *app) boundedRun(argv []string, timeout time.Duration, environ []string, limit int) (int, []byte, []byte, error) {
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	defer cancel()
	command, err := a.prepare(ctx, "", environ, argv)
	if err != nil {
		return 0, nil, nil, err
	}
	stdout := &cappedBuffer{limit: limit, overflow: cancel}
	stderr := &limitedBuffer{limit: stderrKeepBytes}
	command.Stdout, command.Stderr = stdout, stderr
	command.WaitDelay = 100 * time.Millisecond
	runErr := command.Run()
	switch {
	case stdout.over:
		return 0, nil, nil, errOutputTooLarge
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return 0, nil, nil, context.DeadlineExceeded
	case command.ProcessState == nil:
		return 0, nil, nil, runErr
	}
	return exitCode(command.ProcessState), stdout.Bytes(), stderr.Bytes(), nil
}

// cappedBuffer keeps what is written up to limit bytes; past it, it calls overflow (which kills the command) and
// fails the write. The buffer is a named field, never embedded: an embedded bytes.Buffer's ReadFrom would let
// io.Copy bypass Write and its cap.
type cappedBuffer struct {
	buffer   bytes.Buffer
	limit    int
	over     bool
	overflow func()
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	if b.over {
		return 0, errOutputTooLarge
	}
	if b.buffer.Len()+len(data) > b.limit {
		b.over = true
		b.overflow()
		return 0, errOutputTooLarge
	}
	return b.buffer.Write(data)
}

func (b *cappedBuffer) Bytes() []byte { return b.buffer.Bytes() }

// limitedBuffer keeps the first limit bytes written to it and drops the rest (a named buffer field, as cappedBuffer's).
type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if room := b.limit - b.buffer.Len(); room > 0 {
		b.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.buffer.Bytes() }

// registry is (the `loomux hosts --json` document, "") or (nil, why there is none); bounded in time and size. It runs
// loomux, or its former name mux where only that is installed (a home the loomux switchover, #310, has not reached:
// docs/cleanup.md), and names the one it ran in its errors.
func (a *app) registry(environ []string) (object, string) {
	tool := loomuxCommand("loomux", environ)
	argv := []string{tool, "hosts", "--json", "--timeout=" + fmtG(a.listTimeout)}
	code, stdout, stderr, err := a.boundedRun(argv, seconds(a.listTimeout+a.muxMargin), environ, maxRegistryBytes)
	switch {
	case err == nil:
	case isNotFound(err):
		return nil, "cannot list the saved machines: " + tool + " not found (forge-task reads them from `" + tool +
			" hosts --json`: sync the mux component)"
	case errors.Is(err, context.DeadlineExceeded):
		return nil, "cannot list the saved machines: " + tool + " hosts timed out after " +
			fmtG(a.listTimeout+a.muxMargin) + " s"
	case errors.Is(err, errOutputTooLarge):
		return nil, fmt.Sprintf("%s hosts failed: its output is over %d bytes", tool, maxRegistryBytes)
	default:
		return nil, "cannot list the saved machines: " + pyOSError(err)
	}
	detail := cut(squash(strings.ToValidUTF8(string(stderr), "�")), 200)
	if !slices.Contains(muxHostsStatuses, code) {
		if detail == "" {
			detail = fmt.Sprintf("exit %d", code)
		}
		return nil, tool + " hosts failed: " + detail
	}
	var data any
	if utf8.Valid(stdout) {
		data, err = pyjson.Decode(stdout)
	} else {
		err = errors.New("not UTF-8")
	}
	if err != nil {
		if detail != "" {
			return nil, fmt.Sprintf("%s hosts failed: its output is not JSON (%s)", tool, detail)
		}
		return nil, tool + " hosts failed: its output is not JSON"
	}
	document, ok := data.(object)
	if !ok || !pyEq(get(document, "schema"), int64(1)) {
		return nil, tool + " hosts failed: unexpected JSON"
	}
	if _, ok := get(document, "listings").(object); !ok {
		return nil, tool + " hosts failed: unexpected JSON"
	}
	if _, ok := get(document, "hosts").([]any); !ok {
		return nil, tool + " hosts failed: unexpected JSON"
	}
	return document, ""
}

// isNotFound is the FileNotFoundError (ENOENT) a command raises when it cannot start: not on the PATH, or found but
// its exec fails so (an interpreter its #! names is missing).
func isNotFound(err error) bool {
	var pathErr *fs.PathError
	return errors.As(err, &pathErr) && errors.Is(pathErr.Err, syscall.ENOENT)
}

var unusableCharacter = regexp.MustCompile(`[\s\x00-\x1f\x7f]`)

// usableTarget is target when ssh can take it as its destination argument: a string, stripped, not blank, not
// option-like, without whitespace or a control character; else "".
func usableTarget(target any) string {
	text, ok := target.(string)
	if !ok {
		return ""
	}
	text = pyStrip(text)
	if text == "" || strings.HasPrefix(text, "-") || unusableCharacter.MatchString(text) ||
		strings.IndexFunc(text, isPySpace) >= 0 {
		return ""
	}
	return text
}

// dumps is json.dumps(value) (ensure_ascii, Python's separators).
func dumps(value any) string {
	data, err := pyjson.Dumps(value, jsonout.Options{})
	if err != nil {
		return repr(value)
	}
	return data
}

// sourceMachines is the registry's hosts of one source, in its order.
func sourceMachines(data object, source string) []SavedMachine {
	var machines []SavedMachine
	for _, host := range list(get(data, "hosts")) {
		table, ok := host.(object)
		if !ok || !pyEq(get(table, "backend"), source) || !truthy(get(table, "name")) {
			continue
		}
		raw := get(table, "ssh_target")
		target := usableTarget(raw)
		herdrID := ""
		if source == "herdr" && get(table, "id") != nil {
			herdrID = str(item(table, "id"))
		}
		enabledValue := get(table, "enabled")
		enabled, isBool := enabledValue.(bool)
		skipped := ""
		switch {
		case !isBool: // no target, so never driven; not called disabled, which it may not be
			target, enabled = "", true
			skipped = "its `enabled` from mux hosts is not a boolean: " + cut(dumps(enabledValue), 40)
		case raw == nil:
			skipped = "no SSH target"
			if reason := get(table, "unusable"); truthy(reason) {
				skipped = str(reason)
			}
		case target == "":
			skipped = "its SSH target from mux hosts is not usable: " + cut(dumps(raw), 80)
		}
		machines = append(machines, SavedMachine{Label: str(item(table, "name")), Source: source, Target: target,
			Enabled: enabled, HerdrID: herdrID, Skipped: skipped})
	}
	return machines
}

// resolve is the (user, hostname, port) ssh would use for target (`ssh -G`, no connection); the target's own parts
// when that fails.
func (a *app) resolve(target string) [3]string {
	ctx, cancel := context.WithTimeout(a.ctx, seconds(a.resolveTimeout))
	defer cancel()
	if command, err := a.prepare(ctx, "", a.environ, []string{"ssh", "-G", target}); err == nil {
		var stdout bytes.Buffer
		command.Stdout, command.Stderr = &stdout, io.Discard
		if command.Run() == nil && ctx.Err() == nil {
			config := map[string]string{}
			for _, line := range pySplitLines(translateNewlines(stdout.String())) {
				key, value, _ := strings.Cut(line, " ")
				config[key] = value
			}
			if config["hostname"] != "" {
				port, ok := config["port"]
				if !ok {
					port = "22"
				}
				return [3]string{config["user"], strings.ToLower(config["hostname"]), port}
			}
		}
	}
	raw := target
	if !strings.HasPrefix(raw, "ssh://") {
		raw = "ssh://" + raw
	}
	user, host, port := splitURL(raw)
	if host == "" {
		host = target
	}
	return [3]string{user, strings.ToLower(host), port}
}

// splitURL is urlsplit's username, hostname and port (22 when absent or invalid).
func splitURL(raw string) (string, string, string) {
	rest := strings.TrimPrefix(raw, "ssh://")
	netloc := rest
	if index := strings.IndexAny(rest, "/?#"); index >= 0 {
		netloc = rest[:index]
	}
	user, hostport := "", netloc
	if at := strings.LastIndex(netloc, "@"); at >= 0 {
		user, hostport = netloc[:at], netloc[at+1:]
		if colon := strings.Index(user, ":"); colon >= 0 {
			user = user[:colon]
		}
	}
	host, port := hostport, "22"
	if strings.HasPrefix(hostport, "[") {
		if end := strings.Index(hostport, "]"); end >= 0 {
			host = hostport[1:end]
			hostport = hostport[end+1:]
			if p, ok := strings.CutPrefix(hostport, ":"); ok {
				port = validPort(p)
			}
		}
	} else if colon := strings.LastIndex(hostport, ":"); colon >= 0 {
		host, port = hostport[:colon], validPort(hostport[colon+1:])
	}
	if decoded, err := url.PathUnescape(user); err == nil {
		user = decoded
	}
	return user, host, port
}

func validPort(text string) string {
	if number, err := strconv.Atoi(text); err == nil && number > 0 && number <= 65535 {
		return strconv.Itoa(number)
	}
	return "22"
}

// merged is the first source's machines, then the other source's ones none of them already reaches (same resolved
// SSH target); a winner records the other source in Also, and the Herdr id.
func (a *app) merged(first, then []SavedMachine) []SavedMachine {
	if len(first) == 0 || len(then) == 0 {
		return append(slices.Clone(first), then...)
	}
	var targets []string
	for _, machine := range append(slices.Clone(first), then...) {
		if machine.Target != "" && !slices.Contains(targets, machine.Target) {
			targets = append(targets, machine.Target)
		}
	}
	slices.Sort(targets)
	keys := make(map[string][3]string, len(targets))
	var lock sync.Mutex
	parallel(len(targets), 8, func(index int) {
		key := a.resolve(targets[index])
		lock.Lock()
		keys[targets[index]] = key
		lock.Unlock()
	})
	owner := map[[3]string]int{}
	out := slices.Clone(first)
	for index, machine := range first {
		if machine.Target != "" {
			if _, ok := owner[keys[machine.Target]]; !ok {
				owner[keys[machine.Target]] = index
			}
		}
	}
	for _, machine := range then {
		index, ok := -1, false
		if machine.Target != "" {
			index, ok = owner[keys[machine.Target]]
		}
		if !ok {
			out = append(out, machine)
			continue
		}
		out[index].Also = machine.Source
		if out[index].HerdrID == "" {
			out[index].HerdrID = machine.HerdrID
		}
	}
	return out
}

// parallel runs work(0..n-1) on at most workers goroutines and waits for all of them.
func parallel(n, workers int, work func(int)) {
	var group sync.WaitGroup
	slots := make(chan struct{}, max(1, min(workers, n)))
	for index := range n {
		group.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; group.Done() }()
			work(index)
		}()
	}
	group.Wait()
}

// savedMachines is every saved machine (the machine registry), this machine's backend first when it has one; it
// never fails. environ: the environment mux runs with (nil: this run's).
func (a *app) savedMachines(environ []string) *MachineList {
	if environ == nil {
		environ = a.environ
	}
	data, why := a.registry(environ)
	if data == nil {
		out := &MachineList{Missing: map[string]bool{}}
		if why == "" {
			why = "mux hosts failed"
		}
		out.addError("mux", why)
		return out
	}
	local := ""
	if backend, ok := get(data, "backend").(string); ok && slices.Contains(backends, backend) {
		local = backend
	}
	out := &MachineList{Missing: map[string]bool{}, Local: local}
	found := map[string][]SavedMachine{}
	listings := asObject(get(data, "listings"))
	for _, source := range backends {
		listing, _ := listings.Get(source)
		var status any
		if table, ok := listing.(object); ok {
			status = get(table, "status")
		}
		switch {
		case pyEq(status, "missing"):
			out.Missing[source] = true
		case pyEq(status, "listed"):
			machines := sourceMachines(data, source)
			for index := range machines {
				machines[index].Local = local
			}
			found[source] = machines
		default:
			var reason any
			if table, ok := listing.(object); ok {
				reason = get(table, "error")
			}
			message := listingName[source] + " failed: not in the mux hosts output"
			if truthy(reason) {
				message = str(reason)
			}
			out.addError(source, message)
		}
	}
	order := out.order()
	out.Machines = a.merged(found[order[0]], found[order[1]])
	return out
}

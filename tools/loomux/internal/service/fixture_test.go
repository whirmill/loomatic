package service

// The fixtures of tools/mux/tests/tools/test_mux_service_generic.py: a state home, and the in-memory fake provider
// whose panes start a stand-in runner (RunningFake): a real `sleep` recorded as the runner once the record names the
// pane, marked up when the start waits for --ready; Ctrl-C ends it (recording the stop as the runner does), a close
// hangs it up. Every call goes through one mutex: starts, timers and the stand-in runners run concurrently.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// home is a state home with no lane, service or multiplexer variable of the caller; the process environment is put
// back after the test (the runner adds a lane's markers to its own).
func home(t *testing.T) string {
	t.Helper()
	saved := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, entry := range saved {
			key, value, _ := strings.Cut(entry, "=")
			os.Setenv(key, value)
		}
	})
	root := t.TempDir()
	os.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{"LOOMATIC_LANE", "DOTFILES_LANE", "LOOMUX_SERVICE_", "REX_", "HERDR_"} {
			if strings.HasPrefix(key, prefix) {
				os.Unsetenv(key)
			}
		}
	}
	os.Setenv("LOOMUX_SERVICE_STOP_S", "2")
	os.Setenv("LOOMUX_SERVICE_POLL_S", "0.02")
	os.Setenv("SHELL", "/bin/sh")
	os.Mkdir(filepath.Join(root, "project"), 0o755)
	return root
}

type runningFake struct {
	*fakes.Provider
	mu       sync.Mutex
	svc      *Core
	begin    bool
	ready    bool
	procs    map[string]*exec.Cmd
	failOpen string
	onOpen   func(label string)
	stubborn bool
	name     string
	slow     time.Duration // OpenWorkspace waits this long first
	keysHook func(pane string, keys ...string) error
	close    func(pane string)
	locate   func(ids provider.IDs, label string) (provider.IDs, error)
	reports  []string // each SidebarStatus: state:whether the record had stopped_at then
	onNotify func(title string)
}

func newRunningFake(capabilities ...shared.Capability) *runningFake {
	fake := &runningFake{Provider: fakes.New(capabilities...), begin: true, ready: true,
		procs: map[string]*exec.Cmd{}, name: "fake"}
	fake.Provider.AddWorkspace("ws2", "other")
	return fake
}

// do runs fn on the fake's state under its mutex.
func (f *runningFake) do(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *runningFake) Name() string { return f.name }

func (f *runningFake) workspacesByID() map[string]string {
	out := map[string]string{}
	f.do(func() {
		for _, row := range f.WorkspaceList {
			out[row[0]] = row[1]
		}
	})
	return out
}

func (f *runningFake) dropWorkspace(id string) {
	f.do(func() {
		for index, row := range f.WorkspaceList {
			if row[0] == id {
				f.WorkspaceList = append(f.WorkspaceList[:index], f.WorkspaceList[index+1:]...)
				return
			}
		}
	})
}

func (f *runningFake) calls() [][]any {
	var out [][]any
	f.do(func() { out = append(out, f.Calls...) })
	return out
}

func (f *runningFake) called(items ...any) bool {
	for _, call := range f.calls() {
		if fmt.Sprintf("%v", call) == fmt.Sprintf("%v", items) {
			return true
		}
	}
	return false
}

func (f *runningFake) named(name string) [][]any {
	var out [][]any
	for _, call := range f.calls() {
		if call[0] == name {
			out = append(out, call)
		}
	}
	return out
}

func (f *runningFake) has(pane string) bool {
	found := false
	f.do(func() { _, found = f.Panes[pane] })
	return found
}

func (f *runningFake) panes(label string) []string {
	var out []string
	f.do(func() {
		for _, id := range f.Order {
			if f.Panes[id].Label == label {
				out = append(out, id)
			}
		}
	})
	return out
}

func (f *runningFake) addPane(label, workspace string, fields ...func(*fakes.Pane)) string {
	var id string
	f.do(func() { id = f.Provider.AddPane(label, workspace, fields...) })
	return id
}

func (f *runningFake) vanish(pane string) { f.do(func() { f.Provider.Vanish(pane) }) }

func (f *runningFake) move(pane string) string {
	var moved string
	f.do(func() {
		moved = f.Provider.Move(pane)
		if proc, ok := f.procs[pane]; ok {
			delete(f.procs, pane)
			f.procs[moved] = proc
		}
	})
	return moved
}

func (f *runningFake) setPane(pane string, fn func(*fakes.Pane)) { f.do(func() { fn(f.Panes[pane]) }) }

func (f *runningFake) notices() []fakes.Notice {
	var out []fakes.Notice
	f.do(func() { out = append(out, f.Notices...) })
	return out
}

func (f *runningFake) sidebar() []fakes.Report {
	var out []fakes.Report
	f.do(func() { out = append(out, f.Sidebar...) })
	return out
}

// launched starts the stand-in runner of a pane that runs `... run NAME --token T -- ...`.
func (f *runningFake) launched(ids provider.IDs, argv []string) {
	if !f.begin {
		return
	}
	var name, runToken string
	for index, word := range argv {
		if word == "run" && name == "" {
			name = argv[index+1]
		}
		if word == "--token" {
			runToken = argv[index+1]
		}
	}
	pane := jsonvalue.Str(ids.Value("pane_id"))
	go func() {
		proc := exec.Command("sleep", "60")
		proc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if proc.Start() != nil {
			return
		}
		go proc.Wait()
		f.do(func() { f.procs[pane] = proc })
		deadline := time.Now().Add(5 * time.Second)
		var data Record
		for time.Now().Before(deadline) {
			data = f.svc.Store.Read(name)
			if data != nil && jsonvalue.Eq(data.Value("token"), runToken) && jsonvalue.Eq(data.Value("pane_id"), pane) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		f.svc.Store.Update(name, runToken, "runner_pid", int64(proc.Process.Pid), "runner_started",
			shared.PidStarted(proc.Process.Pid))
		ready := false
		f.do(func() { ready = f.ready })
		if ready && data != nil && data.Truthy("ready") {
			f.svc.MarkUp(name, func(record Record) bool { return jsonvalue.Eq(record.Value("token"), runToken) })
		}
	}()
}

func (f *runningFake) opening(call, workspace, label string) error {
	if f.onOpen != nil {
		f.onOpen(label)
	}
	var err error
	f.do(func() {
		if f.failOpen != "" && (call == "open_pane" || f.failOpen != provider.WorkspaceGone) {
			code := f.failOpen
			f.failOpen = ""
			f.Calls = append(f.Calls, []any{call, workspace, label})
			message := "refused"
			if code == provider.WorkspaceGone {
				message = "no fake workspace " + workspace
			}
			err = provider.Coded(message, code)
		}
	})
	return err
}

func (f *runningFake) OpenPane(workspace, label, cwd string, argv []string, env []provider.KV) (provider.IDs, error) {
	if err := f.opening("open_pane", workspace, label); err != nil {
		return nil, err
	}
	var ids provider.IDs
	var err error
	f.do(func() { ids, err = f.Provider.OpenPane(workspace, label, cwd, argv, env) })
	if err == nil {
		f.launched(ids, argv)
	}
	return ids, err
}

func (f *runningFake) OpenWorkspace(workspaceLabel, label, cwd string, argv []string, env []provider.KV) (
	provider.IDs, error) {
	time.Sleep(f.slow)
	if err := f.opening("open_workspace", workspaceLabel, label); err != nil {
		return nil, err
	}
	var ids provider.IDs
	var err error
	f.do(func() { ids, err = f.Provider.OpenWorkspace(workspaceLabel, label, cwd, argv, env) })
	if err == nil {
		f.launched(ids, argv)
	}
	return ids, err
}

func (f *runningFake) SendKeys(pane string, keys ...string) error {
	if f.keysHook != nil {
		return f.keysHook(pane, keys...)
	}
	return f.sendKeys(pane, keys...)
}

func (f *runningFake) sendKeys(pane string, keys ...string) error {
	var err error
	var proc *exec.Cmd
	f.do(func() {
		err = f.Provider.SendKeys(pane, keys...)
		proc = f.procs[pane]
	})
	if err != nil || proc == nil || f.stubborn || len(keys) == 0 || keys[0] != "ctrl+c" || !alive(proc) {
		return err
	}
	proc.Process.Kill()
	waitGone(proc)
	for _, name := range f.svc.Store.Names() { // the runner records the stop it was asked for
		data := f.svc.Store.Read(name)
		if data != nil && jsonvalue.Eq(data.Value("pane_id"), pane) && f.svc.Stopping(data) {
			data.Set("stopped_at", Now())
			data.Pop("runner_pid")
			data.Pop("runner_started")
			f.svc.Store.Write(name, data)
		}
	}
	return nil
}

func (f *runningFake) ClosePane(pane string) error {
	if f.close != nil {
		f.close(pane)
		return nil
	}
	return f.closePane(pane)
}

func (f *runningFake) closePane(pane string) error {
	var proc *exec.Cmd
	f.do(func() {
		f.Provider.ClosePane(pane)
		proc = f.procs[pane]
	})
	if proc != nil && alive(proc) {
		proc.Process.Kill()
		waitGone(proc)
	}
	return nil
}

func (f *runningFake) Locate(ids provider.IDs, label string) (provider.IDs, error) {
	if f.locate != nil {
		return f.locate(ids, label)
	}
	return f.locateNow(ids, label)
}

func (f *runningFake) locateNow(ids provider.IDs, label string) (found provider.IDs, err error) {
	f.do(func() { found, err = f.Provider.Locate(ids, label) })
	return
}

func (f *runningFake) Workspaces() (out []provider.Workspace, err error) {
	f.do(func() { out, err = f.Provider.Workspaces() })
	return
}

func (f *runningFake) ListPanes(workspace *string) (out []provider.Pane, err error) {
	f.do(func() { out, err = f.Provider.ListPanes(workspace) })
	return
}

func (f *runningFake) PaneAlive(pane string) (alive bool, err error) {
	f.do(func() { alive, err = f.Provider.PaneAlive(pane) })
	return
}

func (f *runningFake) PaneBusy(pane string) (busy bool, err error) {
	f.do(func() { busy, err = f.Provider.PaneBusy(pane) })
	return
}

func (f *runningFake) Capture(pane string, lines int) (text string, err error) {
	f.do(func() { text, err = f.Provider.Capture(pane, lines) })
	return
}

func (f *runningFake) Notify(title, body, sound string, here, whole bool) {
	f.do(func() { f.Provider.Notify(title, body, sound, here, whole) })
	if f.onNotify != nil {
		f.onNotify(title)
	}
}

func (f *runningFake) SidebarStatus(ids provider.IDs, label, source, state, text string, opts provider.StatusOptions) {
	f.do(func() { f.Provider.SidebarStatus(ids, label, source, state, text, opts) })
}

func (f *runningFake) cleanup() {
	f.do(func() {
		for _, proc := range f.procs {
			if alive(proc) {
				proc.Process.Kill()
			}
		}
	})
}

func alive(proc *exec.Cmd) bool { return syscall.Kill(proc.Process.Pid, 0) == nil && procState(proc) }

// procState is whether the process is not a zombie (its waiter has not reaped it yet).
func procState(proc *exec.Cmd) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(proc.Process.Pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func waitGone(proc *exec.Cmd) {
	deadline := time.Now().Add(5 * time.Second)
	for alive(proc) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

var testEntry = Entry{Prog: "loomux-service", Doc: "Run a service.\n\nMore.", Runner: []string{"/lib/loomux-service-runner"},
	StateParts: []string{"svc"}}

type captured struct{ out, err bytes.Buffer }

func (c *captured) take() (string, string) {
	out, err := c.out.String(), c.err.String()
	c.out.Reset()
	c.err.Reset()
	return out, err
}

// service is a core over a running fake whose own pane is `caller`.
func service(t *testing.T, capabilities ...shared.Capability) (*Core, *runningFake, *captured) {
	return serviceOf(t, testEntry, capabilities...)
}

func serviceOf(t *testing.T, entry Entry, capabilities ...shared.Capability) (*Core, *runningFake, *captured) {
	fake := newRunningFake(capabilities...)
	fake.Own = fake.addPane("caller", "")
	svc := New(fake, entry)
	output := &captured{}
	svc.Stdout, svc.Stderr = &output.out, &output.err
	fake.svc = svc
	t.Cleanup(fake.cleanup)
	return svc, fake, output
}

type startOptions struct {
	ready     *string
	respawn   any
	workspace *string
	timeoutS  any
	cwd       string
	lane      Record
}

func ptr(text string) *string { return &text }

func start(svc *Core, root, name string, command []string, options startOptions) (int, error) {
	if len(command) == 0 {
		command = []string{"sleep", "60"}
	}
	if options.timeoutS == nil {
		options.timeoutS = int64(5)
	}
	if options.cwd == "" {
		options.cwd = filepath.Join(root, "project")
	}
	return svc.Start(LaunchArgs{Name: name, Cwd: options.cwd, Ready: options.ready, TimeoutS: options.timeoutS,
		Respawn: options.respawn, Workspace: options.workspace, Command: command, Lane: options.lane})
}

func mustStart(t *testing.T, svc *Core, root, name string, command []string, options startOptions) {
	t.Helper()
	if code, err := start(svc, root, name, command, options); code != 0 || err != nil {
		t.Fatalf("start %s: %d %v", name, code, err)
	}
}

func want(t *testing.T, got, expected any) {
	t.Helper()
	if fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", expected) {
		t.Fatalf("got %#v\nwant %#v", got, expected)
	}
}

func refused(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("error %v does not match %q", err, pattern)
	}
}

func contains(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%q not in\n%s", part, text)
	}
}

func object(pairs ...any) Record { return jsonvalue.NewObject(pairs...) }

// same is whether two records are equal as JSON.
func same(a, b Record) bool { return jsonvalue.Dump(a) == jsonvalue.Dump(b) }

// liveProcess is an unrelated process (its own group) and its start time as the runner records one.
func liveProcess(t *testing.T) (int, string) {
	proc := exec.Command("sleep", "600")
	proc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	go proc.Wait()
	t.Cleanup(func() { proc.Process.Kill() })
	return proc.Process.Pid, shared.PidStarted(proc.Process.Pid)
}

func processAlive(pid int) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

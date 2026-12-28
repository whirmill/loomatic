package lane

// The Scene of tools/mux/tests/lane/test_lane_guard.py: a state directory with lane fix-auth in pane w1:p4, a
// service record and the in-memory fake provider, the guard run in process.
//
// SERVICE_BIN (#469): the guard hands a gone service pane to mux_lane.guard.SERVICE_BIN only when it names a file, else
// to the loomux-service on PATH or in ~/.local/bin, the machine's real one. So every scene names a file of its own:
// an inert stand-in (no execute bit: an exec of it fails before anything runs, and writing it starts nothing, so a
// scene needs no os layer), which a test that hands a service pane on replaces with the working script
// (expectService, a script it writes: an os-layer test). fire fails a test whose SERVICE_BIN is not that file (or
// whose guard would take another, unless the test chose none: noServiceTool) and one whose guard ran the service
// (the fake's ChildEnv, which the guard asks right before running it) without expectService.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// guardFake is the fake provider with the members a test patches: its name, ID keys, child environment and agent
// state calls. agents guards the panes' agent states: a test changes one from a timer while the guard, settling,
// asks for it (the fake itself is not safe for concurrent use; a real provider answers from another process).
type guardFake struct {
	*fakes.Provider
	name       string
	idKeys     []string
	childEnv   func() ([]provider.KV, error)
	namedState func(string) (string, error)
	paneState  func(string) (string, error)
	agents     sync.Mutex
	// serviceRuns counts the guard's runs of the service tool: it asks ChildEnv for the tool's PATH right before one.
	serviceRuns int
}

func (g *guardFake) Name() string {
	if g.name != "" {
		return g.name
	}
	return g.Provider.Name()
}

func (g *guardFake) IDKeys() []string {
	if g.idKeys != nil {
		return g.idKeys
	}
	return g.Provider.IDKeys()
}

func (g *guardFake) ChildEnv() ([]provider.KV, error) {
	g.serviceRuns++
	if g.childEnv != nil {
		return g.childEnv()
	}
	return g.Provider.ChildEnv()
}

func (g *guardFake) NamedAgentState(name string) (string, error) {
	if g.namedState != nil {
		return g.namedState(name)
	}
	g.agents.Lock()
	defer g.agents.Unlock()
	return g.Provider.NamedAgentState(name)
}

func (g *guardFake) AgentState(id string) (string, error) {
	if g.paneState != nil {
		return g.paneState(id)
	}
	g.agents.Lock()
	defer g.agents.Unlock()
	return g.Provider.AgentState(id)
}

// guardLaneFiles is where a lane's files are in its .meta (mux_shared.LANE_FILES).
var guardLaneFiles = map[string]string{".lane": "lane.json", ".forward": "forward.json", ".pid": "pid", ".watch": "watch",
	".remote-pid": "remote-pid"}

type guardScene struct {
	t                                            *testing.T
	base, state, lanes, services, log, serviceBn string
	fake                                         *guardFake
	serial                                       int
	serviceExpected                              bool // expectService: SERVICE_BIN is the working script
	serviceless                                  bool // noServiceTool: the guard has no service tool at all
}

// guardStandIn is the inert SERVICE_BIN of a scene (no execute bit: never run); were it run anyway, it would fail
// with this message and record the call.
const guardStandIn = "#!/bin/sh\necho \"guard scene stand-in run unexpectedly: $*\" >> \"$FAKE_LOG.unexpected\"\n" +
	"echo 'guard scene: loomux-service stand-in run by a test that does not expect the service' >&2\nexit 70\n"

// guardService is the working SERVICE_BIN of expectService: it records each call in FAKE_LOG.
const guardService = "#!/bin/sh\necho \"$* LOOMUX_BACKEND=${LOOMUX_BACKEND:-} PATH=${PATH%%:*}\" >> \"$FAKE_LOG\"\n"

func newGuardScene(t *testing.T) *guardScene {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	s := &guardScene{t: t, base: base, state: base + "/state", lanes: base + "/state/lane", services: base + "/state/herdr-service",
		log: base + "/service.log", serviceBn: base + "/loomux-service"}
	os.MkdirAll(s.lanes, 0o755)
	os.MkdirAll(s.services, 0o755)
	t.Setenv("XDG_STATE_HOME", s.state)
	t.Setenv("LANE_GUARD_SETTLE_S", "0")
	t.Setenv("FAKE_LOG", s.log)
	if err := os.WriteFile(s.serviceBn, []byte(guardStandIn), 0o644); err != nil {
		t.Fatal(err)
	}
	setConstants(t, map[string]any{"mux_lane.guard.SERVICE_BIN": s.serviceBn})
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	s.fake = &guardFake{Provider: fakes.New()}
	s.pane("w1:p4", "fix-auth", "", "")
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "kind": "codex"})
	writeJSONFile(t, s.services+"/tunnel.json", map[string]any{"pane_id": "w1:p6", "command": []string{"ssh", "-N", "box"}})
	return s
}

// expectService makes the scene's SERVICE_BIN the working script, which records each call (servicesCalled): the
// test hands a gone service pane on to loomux-service closed.
// After noServiceTool, it names the script as SERVICE_BIN again.
func (s *guardScene) expectService() {
	os.Remove(s.serviceBn) // a write keeps an existing file's mode: the stand-in's, no execute bit
	writeScript(s.t, s.serviceBn, guardService)
	setConstants(s.t, map[string]any{"mux_lane.guard.SERVICE_BIN": s.serviceBn})
	s.serviceExpected, s.serviceless = true, false
}

// noServiceTool leaves the guard no service tool: SERVICE_BIN, PATH and ~/.local/bin name none. With no tool the
// guard never runs the service: fire's witness is back on, after an expectService too.
func (s *guardScene) noServiceTool() {
	setConstants(s.t, map[string]any{"mux_lane.guard.SERVICE_BIN": "/nonexistent"})
	s.t.Setenv("HOME", s.base)
	s.t.Setenv("PATH", "/nonexistent")
	s.serviceless, s.serviceExpected = true, false
}

// checkServiceTool fails the test unless the guard's service tool is the scene's SERVICE_BIN, a file in the scene
// (none at all after noServiceTool): never a loomux-service on PATH or in ~/.local/bin.
func (s *guardScene) checkServiceTool() {
	s.t.Helper()
	named, tool := shared.ConstantString("mux_lane.guard.SERVICE_BIN", ServiceBin), serviceTool()
	if s.serviceless {
		if tool != "" {
			s.t.Fatalf("noServiceTool: the guard would run %q", tool)
		}
		return
	}
	if named != s.serviceBn || !isFile(named) || tool != named {
		s.t.Fatalf("SERVICE_BIN %q (the scene's %q, a file: %v): the guard would run %q", named, s.serviceBn, isFile(named), tool)
	}
}

// pane puts a pane in the fake's table (agent, name: "" for none).
func (s *guardScene) pane(id, label, agent, name string) *fakes.Pane {
	s.serial++
	pane := &fakes.Pane{PaneID: id, Label: label, Workspace: "ws1", Instance: 100 + s.serial, PID: 9004242, Env: map[string]string{}}
	if agent != "" {
		pane.Agent = &agent
	}
	if name != "" {
		pane.AgentName = &name
	}
	if _, had := s.fake.Panes[id]; !had {
		s.fake.Order = append(s.fake.Order, id)
	}
	s.fake.Panes[id] = pane
	return pane
}

// setAgent sets a pane's agent state, under the fake's agents lock: tests call it from a timer during a settle.
func (s *guardScene) setAgent(id, state string) {
	s.fake.agents.Lock()
	defer s.fake.agents.Unlock()
	s.fake.Panes[id].Agent = &state
}

func (s *guardScene) file(name, suffix string) string {
	path := filepath.Join(s.lanes, name, ".meta", guardLaneFiles[suffix])
	os.MkdirAll(filepath.Dir(path), 0o755)
	return path
}

func (s *guardScene) record(name, suffix string, record map[string]any) {
	writeJSONFile(s.t, s.file(name, suffix), record)
}

func (s *guardScene) start(lane string) *jsonvalue.Object {
	return jsonvalue.ReadObject(filepath.Join(s.lanes, lane, ".meta", "lane.json"))
}

// assign is `lane send`'s snapshot of a send to lane (rotating: a new assignment), keyed to the pane instance its
// start record names (identity: written into it) or the one the provider names now; sent 0: now.
func (s *guardScene) assign(lane, result string, sent float64, rotating, identity bool) {
	s.t.Helper()
	path := filepath.Join(s.lanes, lane, ".meta", "lane.json")
	start := map[string]any{}
	json.Unmarshal([]byte(fileText(path)), &start)
	where, err := InstanceOf(s.fake, start["pane_id"].(string))
	if err != nil || where == nil {
		s.t.Fatal(err)
	}
	if identity {
		start["server"], start["instance"], start["backend"] = where.Server, where.Instance, where.Provider
		writeJSONFile(s.t, path, start)
	}
	directory, _ := LaneMeta(lane)
	var at *float64
	if sent != 0 {
		at = &sent
	}
	if _, _, err := Begin(directory, *where, lane, rotating, result, nil, at); err != nil {
		s.t.Fatal(err)
	}
}

// told is the lane's assignment record's (announced, delivered) digests.
func (s *guardScene) told(lane string) [2]any {
	directory, _ := LaneMeta(lane)
	record := ReadAssignment(directory)
	if record == nil {
		return [2]any{nil, nil}
	}
	return [2]any{record.Value("announced"), record.Value("delivered")}
}

// deliver: a wait or watch delivered the result in path.
func (s *guardScene) deliver(lane, path string) {
	s.t.Helper()
	directory, _ := LaneMeta(lane)
	record := ReadAssignment(directory)
	where := Instance{jsonvalue.Str(record.Value("provider")), jsonvalue.Str(record.Value("server")), jsonvalue.Str(record.Value("pane")),
		jsonvalue.Str(record.Value("instance"))}
	if written, err := Deliver(directory, where, jsonvalue.Str(record.Value("send_id")), jsonvalue.NewObject("delivered", digestOf(s.t, path)), nil); written == nil {
		s.t.Fatal("not delivered", err)
	}
}

// sleeper is a process whose command line ends with argv, killed with the test.
func (s *guardScene) sleeper(argv ...string) int {
	command := exec.Command("sh", append([]string{"-c", "sleep 60; :"}, argv...)...)
	if err := command.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { command.Process.Kill(); command.Wait() })
	return command.Process.Pid
}

func (s *guardScene) arm(lane, suffix string, argv ...string) {
	if len(argv) == 0 {
		argv = []string{"lane", "wait", lane}
	}
	s.record(lane, suffix, map[string]any{"pid": s.sleeper(argv...), "lane": lane})
}

type guardNotice struct{ title, body string }

// fire is the notices one event gave; each asked for its body uncut.
func (s *guardScene) fire(pane, status, kind string) []guardNotice {
	s.t.Helper()
	if kind == "" {
		kind = "pane.agent_status_changed"
	}
	s.fake.Notices = nil
	s.checkServiceTool()
	runs := s.fake.serviceRuns
	if code := Hook(s.fake, kind, pane, status); code != 0 {
		s.t.Fatal(code)
	}
	if s.fake.serviceRuns != runs && !s.serviceExpected {
		s.t.Errorf("%s %s: the guard ran SERVICE_BIN %s, in a test that does not expect the service (expectService)",
			kind, pane, s.serviceBn)
	}
	if exists(s.log + ".unexpected") {
		s.t.Errorf("%s %s: the stand-in ran: %q", kind, pane, fileText(s.log+".unexpected"))
	}
	var out []guardNotice
	for _, notice := range s.fake.Notices {
		if !notice.Whole {
			s.t.Errorf("a cut notice: %v", notice)
		}
		out = append(out, guardNotice{notice.Title, notice.Body})
	}
	return out
}

func (s *guardScene) servicesCalled() []string {
	if !exists(s.log) {
		return nil
	}
	return splitLines(fileText(s.log))
}

// coordinate records lanes started by coordinator pane w1:p1 (idle); states: an agent's state by its name (its
// recorded pane) or by a pane ID.
func (s *guardScene) coordinate(states map[string]string, lanes map[string]map[string]any) {
	s.pane("w1:p1", "coord", "idle", "")
	for lane, record := range lanes {
		record["coordinator"] = "w1:p1"
		s.record(lane, ".lane", record)
	}
	for name, state := range states {
		if pane, ok := s.fake.Panes[name]; ok {
			pane.Agent = &state
			continue
		}
		id := "w1:x-" + name
		if record, ok := lanes[name]; ok && record["pane_id"] != nil {
			id = record["pane_id"].(string)
		}
		s.pane(id, name, state, name)
	}
}

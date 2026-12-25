package lane

// tools/mux/tests/lane/test_lane_watch_wakes.py: typed checkpoints (`checkpoint --kind`) and a watch every outcome
// wakes at once (#107; batching retired, #234 B5), on Herdr.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// herdrStatesMain is test_lane_watch_wakes.py's FAKE_HERDR: each lane's agent status in FAKE_STATE_DIR/state-<lane>
// ("gone": no agent), its screen in screen-<lane>, its pane w1:p-<lane>. FAKE_STATES_FLAVOR=watch is
// test_lane_watch.py's FAKE_STATE_HERDR: no panes listed, a wait until working always timing out.
func herdrStatesMain(argv []string) int {
	var args []string
	for _, arg := range argv {
		if arg != "--json" {
			args = append(args, arg)
		}
	}
	states := os.Getenv("FAKE_STATE_DIR")
	laneOf := func(target string) string { return strings.TrimPrefix(target, "w1:p-") }
	status := func(lane string) string {
		data, err := os.ReadFile(states + "/state-" + lane)
		if err != nil {
			return "idle"
		}
		return strings.TrimSpace(string(data))
	}
	emit := func(value any) { data, _ := json.Marshal(value); fmt.Println(string(data)) }
	refuse := func(code, message string) int {
		data, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": message}})
		fmt.Fprintln(os.Stderr, string(data))
		return 1
	}
	agent := func(lane string) map[string]any {
		return map[string]any{"result": map[string]any{"agent": map[string]any{"name": lane, "pane_id": "w1:p-" + lane,
			"agent_status": status(lane)}}}
	}
	head := strings.Join(args[:min(2, len(args))], " ")
	switch head {
	case "agent get", "agent wait":
		lane := laneOf(args[2])
		if status(lane) == "gone" {
			return refuse("agent_not_found", "not found")
		}
		if head == "agent wait" {
			untils := 0
			var until string
			for index, arg := range args {
				if arg == "--until" && index+1 < len(args) {
					untils++
					if untils == 1 { // args.index("--until"): the first
						until = args[index+1]
					}
				}
			}
			watchFlavor := os.Getenv("FAKE_STATES_FLAVOR") == "watch"
			if (untils == 1 && until == "blocked") || (until == "working" && (untils == 1 || watchFlavor)) {
				return refuse("timeout", "timed out")
			}
		}
		emit(agent(lane))
	case "agent read":
		data, err := os.ReadFile(states + "/screen-" + laneOf(args[2]))
		if err != nil {
			fmt.Println("● ready")
		} else {
			fmt.Println(string(data))
		}
	case "pane list":
		if os.Getenv("FAKE_STATES_FLAVOR") == "watch" {
			emit(map[string]any{"result": map[string]any{"panes": []any{}}})
			break
		}
		panes := []any{map[string]any{"pane_id": "w1:p7", "tab_id": "w1:t1", "workspace_id": "w1", "label": "coordinator"}}
		found, _ := filepath.Glob(states + "/state-*")
		sort.Strings(found)
		for _, path := range found {
			lane := strings.TrimPrefix(filepath.Base(path), "state-")
			panes = append(panes, map[string]any{"pane_id": "w1:p-" + lane, "tab_id": "w1:t-" + lane, "workspace_id": "w1", "label": lane})
		}
		emit(map[string]any{"result": map[string]any{"panes": panes}})
	case "pane process-info":
		if shell := os.Getenv("FAKE_SHELL_PID"); shell != "" {
			var pid int
			fmt.Sscan(shell, &pid)
			emit(map[string]any{"result": map[string]any{"process_info": map[string]any{"shell_pid": pid}}})
		} else {
			emit(map[string]any{"result": map[string]any{}})
		}
	default:
		emit(map[string]any{"result": map[string]any{}})
	}
	return 0
}

type herdrWatchWake struct {
	t                                 *testing.T
	base, bin, dir, fakeStates, laneB string
}

func newHerdrWatchWake(t *testing.T) *herdrWatchWake {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	w := &herdrWatchWake{t: t, base: base, bin: base + "/bin", dir: base + "/state/lane", fakeStates: base + "/fake-states"}
	w.laneB = installLane(t, w.bin)
	self, _ := os.Executable()
	writeScript(t, w.bin+"/herdr", "#!/bin/sh\n"+laneFakeEnv+"=herdr-states exec '"+self+"' \"$@\"\n")
	writeScript(t, w.bin+"/codex", fakeCodex)
	os.MkdirAll(w.dir, 0o755)
	os.MkdirAll(w.fakeStates, 0o755)
	return w
}

func (w *herdrWatchWake) env(extra ...string) []string {
	environ := gokit.Env(w.t, append([]string{"PATH=" + gokit.SystemPath(w.bin), "XDG_STATE_HOME=" + w.base + "/state",
		"FAKE_STATE_DIR=" + w.fakeStates, "FAKE_LOG=" + w.base + "/codex.log", "HERDR_ENV=1", "HERDR_PANE_ID=w1:p7",
		"HERDR_SOCKET_PATH=" + w.base + "/no-herdr.sock", "LANE_IDLE_GRACE_S=600", testChildEnv + "=1", backendEnv + "="}, extra...)...)
	environ, _ = gokit.Constants(environ, map[string]any{"mux_lane.config.WATCH_POLL_S": 0.1, "mux_lane.config.CHECKPOINT_BACKSTOP_S": 0.1})
	return environ
}

func (w *herdrWatchWake) lane(args []string, extra ...string) laneRun {
	return runProgram(w.t, w.laneB, args, w.env(extra...))
}

func (w *herdrWatchWake) setState(lane, state string) {
	os.WriteFile(w.fakeStates+"/state-"+lane, []byte(state), 0o644)
}

func (w *herdrWatchWake) makeLane(lane, resultFile, state string) {
	w.setState(lane, state)
	record := map[string]any{"pane_id": "w1:p-" + lane, "kind": "claude", "cwd": w.base, "coordinator": "w1:p7"}
	if resultFile != "" {
		record["result_file"] = resultFile
	}
	os.MkdirAll(w.dir+"/"+lane+"/.meta", 0o755)
	writeJSONFile(w.t, w.dir+"/"+lane+"/.meta/lane.json", record)
	assign(w.t, w.dir, lane, float64(time.Now().UnixNano())/1e9-5, resultFile, "", map[string]any{"submitted": "working",
		"checkpoints": map[string]any{"lane": lane, "file": nil, "pattern": "^CHECKPOINT", "log": 0, "lines": 0}})
}

func (w *herdrWatchWake) spawnWatch(args ...string) *spawned {
	s := &spawned{done: make(chan error, 1)}
	s.command = execCommand(w.laneB, append([]string{"watch"}, args...), w.env(), w.base)
	s.command.Stdout, s.command.Stderr = &s.out, &s.errOut
	s.command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.command.Start(); err != nil {
		w.t.Fatal(err)
	}
	go func() { s.done <- s.command.Wait() }()
	w.t.Cleanup(func() { syscall.Kill(-s.command.Process.Pid, syscall.SIGKILL) })
	return s
}

func (w *herdrWatchWake) checkpointAs(lane string, args ...string) laneRun {
	return w.lane(append([]string{"checkpoint"}, args...), "HERDR_PANE_ID=w1:p-"+lane, "LOOMATIC_LANE="+lane)
}

// armed waits until the watch marks lane, failing if it exits first.
func armed(t *testing.T, s *spawned, lanes, lane string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if exists(watchMarkerPath(lanes, lane)) {
			return
		}
		if !s.running() {
			t.Fatalf("watch exited before arming %s: %s", lane, s.wait(t, time.Second))
		}
		time.Sleep(30 * time.Millisecond) // sleep poll: until the watch marks the lane
	}
	t.Fatalf("watch never armed %s", lane)
}

func lastCheckpoint(t *testing.T, path string) map[string]any {
	lines := strings.Split(strings.TrimSpace(fileText(path)), "\n")
	entry := map[string]any{}
	json.Unmarshal([]byte(lines[len(lines)-1]), &entry)
	return entry
}

func TestCheckpointKindRecordsSummaryQuestionAlertDefaultAndRejectsInvalid(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newHerdrWatchWake)")
	w := newHerdrWatchWake(t)
	w.makeLane("lane-k", w.base+"/k.md", "working")
	log := w.dir + "/lane-k/.meta/checkpoints"
	for _, test := range [][2]string{{"summary", "step 1 done"}, {"question", "which port?"}, {"alert", "migration failed"}} {
		done := w.checkpointAs("lane-k", "--kind", test[0], test[1])
		if entry := lastCheckpoint(t, log); done.code != 0 || entry["kind"] != test[0] || entry["text"] != test[1] {
			t.Fatal(done, entry)
		}
	}
	done := w.checkpointAs("lane-k", "implicit summary")
	if entry := lastCheckpoint(t, log); done.code != 0 || entry["text"] != "implicit summary" || (entry["kind"] != nil && entry["kind"] != "summary") {
		t.Fatal(done, entry)
	}
	note := w.base + "/question.md"
	os.WriteFile(note, []byte("pick postgres or sqlite?\n"), 0o644)
	done = w.checkpointAs("lane-k", "--kind", "question", "--file", note)
	if entry := lastCheckpoint(t, log); done.code != 0 || entry["kind"] != "question" || entry["text"] != "pick postgres or sqlite?" {
		t.Fatal(done, entry)
	}
	before := fileText(log)
	if bad := w.checkpointAs("lane-k", "--kind", "urgent", "nope"); bad.code != 2 || fileText(log) != before {
		t.Error(bad)
	}
}

func TestEveryOutcomeWakesAWatchAtOnce(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	w := newHerdrWatchWake(t)
	atOnce := func(began time.Time, what string) {
		if time.Since(began) >= 8*time.Second {
			t.Errorf("%s must wake at once", what)
		}
	}
	w.makeLane("lane-blk", w.base+"/blk.md", "working")
	w.makeLane("lane-idle2", w.base+"/i2.md", "working")
	watch := w.spawnWatch("lane-blk", "lane-idle2", "--foreground", "--timeout-min", "0.5")
	armed(t, watch, w.dir, "lane-blk")
	began := time.Now()
	w.setState("lane-blk", "blocked")
	if done := watch.wait(t, 20*time.Second); done.code != 0 || !strings.Contains(done.stdout, "blocked") {
		t.Fatal(done)
	}
	atOnce(began, "a blocked dialog")

	result := w.base + "/res.md"
	w.makeLane("lane-res", result, "working")
	watch = w.spawnWatch("lane-res", "lane-idle2", "--foreground", "--timeout-min", "0.5")
	armed(t, watch, w.dir, "lane-res")
	began = time.Now()
	if done := w.checkpointAs("lane-res", "--kind", "summary", "before result"); done.code != 0 {
		t.Fatal(done)
	}
	if done := watch.wait(t, 45*time.Second); done.code != 4 || !strings.Contains(done.stdout, "CHECKPOINT before result") {
		t.Fatal(done)
	}
	atOnce(began, "a summary checkpoint")
	watch = w.spawnWatch("lane-res", "lane-idle2", "--foreground", "--timeout-min", "0.5")
	armed(t, watch, w.dir, "lane-res")
	began = time.Now()
	os.WriteFile(result, []byte("all good\nRESULT: done\n"), 0o644)
	if done := watch.wait(t, 20*time.Second); done.code != 0 || !strings.Contains(done.stdout, "ends with 'RESULT: done'") ||
		strings.Contains(done.stdout, "before result") {
		t.Fatal(done)
	}
	atOnce(began, "a result")

	w.makeLane("lane-fail", w.base+"/fail.md", "working")
	os.WriteFile(w.fakeStates+"/screen-lane-fail", []byte("working...\nAPI Error: 529 overloaded\n"), 0o644)
	watch = w.spawnWatch("lane-fail", "lane-idle2", "--foreground", "--timeout-min", "0.5")
	armed(t, watch, w.dir, "lane-fail")
	began = time.Now()
	w.setState("lane-fail", "idle")
	if done := watch.wait(t, 20*time.Second); done.code != 0 || !strings.Contains(done.stdout, "settled on a harness error") {
		t.Fatal(done)
	}
	atOnce(began, "a failed lane")

	w.makeLane("lane-gone", w.base+"/gone.md", "working")
	watch = w.spawnWatch("lane-gone", "lane-idle2", "--foreground", "--timeout-min", "0.5")
	armed(t, watch, w.dir, "lane-gone")
	began = time.Now()
	w.setState("lane-gone", "gone")
	if done := watch.wait(t, 20*time.Second); done.code != 0 || !strings.Contains(done.stdout, "no agent in its pane") {
		t.Fatal(done)
	}
	atOnce(began, "a gone lane")

	writeScript(t, w.bin+"/ps", "#!/bin/sh\nif [ \"$*\" = \"-A -o pid=,ppid=,etime=,comm=\" ]; then\n"+
		"  printf '%s\\n' '  100     1  1-02:00:00 -zsh' '  200   100  1-01:59:58 claude' '  400   200    03:00:00 /bin/zsh' '  402   400    03:00:00 node'\n"+
		"  exit 0\nfi\nexec /bin/ps \"$@\"\n")
	w.makeLane("lane-job", w.base+"/job.md", "idle")
	began = time.Now()
	if done := w.lane([]string{"watch", "lane-job", "lane-idle2", "--foreground", "--timeout-min", "0.5"}, "FAKE_SHELL_PID=100",
		"LANE_JOB_NOTICE_S=0.1"); done.code != 4 || !strings.Contains(done.stdout, "JOB NOTICE") {
		t.Fatal(done)
	}
	atOnce(began, "a job notice")
}

// execCommand is program with args in environ, run from dir.
func execCommand(program string, args, environ []string, dir string) *exec.Cmd {
	command := exec.Command(program, args...)
	command.Env, command.Dir = environ, dir
	return command
}

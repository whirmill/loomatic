package lane

// The laneguard plugin's cases of tools/mux/tests/tools/test_mux_herdr_provider.py: the hook (LaneguardEntry, run as
// this test binary) over a fake herdr, end to end through the lane guard.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/tests/gokit"
)

// Herdr's answers: a pane's label (FAKE_LABEL), an agent's status by its name or pane (a file in FAKE_AGENTS).
const laneguardHerdr = `#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "pane get") echo "{\"result\":{\"pane\":{\"pane_id\":\"$3\",\"label\":\"${FAKE_LABEL}\"}}}" ;;
  "agent get") [ -f "$FAKE_AGENTS/$3" ] || { echo '{"error":{"code":"agent_not_found"}}'; exit 1; }
    echo "{\"result\":{\"agent\":{\"agent_status\":\"$(cat "$FAKE_AGENTS/$3")\"}}}" ;;
  "notification show") echo '{"result":{"type":"ok"}}' ;;
esac
`

// laneguardService logs its call, its LOOMUX_BACKEND and its PATH's first entry (FAKE_SERVICE).
const laneguardService = `#!/bin/sh
echo "loomux-service $* LOOMUX_BACKEND=$LOOMUX_BACKEND PATH=${PATH%%:*}" >> "$FAKE_LOG"
`

const (
	guardServer   = "/run/herdr/fake.sock"
	guardInstance = "4242@1700000000"
)

type guardHook struct {
	t                                          *testing.T
	base, bin, herdr, log, lanes, agents, svcs string
	env                                        []string
}

func newGuardHook(t *testing.T) *guardHook {
	base := t.TempDir()
	h := &guardHook{t: t, base: base, bin: base + "/bin", log: base + "/calls.log", lanes: base + "/state/lane",
		agents: base + "/agents", svcs: base + "/state/herdr-service"}
	h.herdr = h.bin + "/herdr"
	for _, directory := range []string{h.bin, h.lanes + "/fix-auth/.meta", h.agents, h.svcs, base + "/home"} {
		os.MkdirAll(directory, 0o755)
	}
	writeScript(t, h.herdr, laneguardHerdr)
	writeScript(t, base+"/loomux-service", laneguardService)
	os.WriteFile(h.lanes+"/fix-auth/.meta/lane.json", []byte(`{"pane_id": "w1:p4", "kind": "codex"}`), 0o644)
	environ, err := gokit.Constants([]string{"HOME=" + base + "/home", "PATH=" + gokit.SystemPath(),
		"HERDR_BIN_PATH=" + h.herdr, "FAKE_LOG=" + h.log, "XDG_STATE_HOME=" + base + "/state", "FAKE_LABEL=",
		"FAKE_AGENTS=" + h.agents, "LANE_GUARD_SETTLE_S=0"}, map[string]any{"laneguard.LAUNCHER": base + "/missing",
		"mux_lane.guard.SERVICE_BIN": base + "/loomux-service"})
	if err != nil {
		t.Fatal(err)
	}
	h.env = environ
	return h
}

// fire runs the hook on one event: the logged calls that start with prefix ("herdr notification" by default).
func (h *guardHook) fire(pane, status, kind, prefix string, extra ...string) []string {
	h.t.Helper()
	if kind == "" {
		kind = "pane_agent_status_changed"
	}
	if prefix == "" {
		prefix = "herdr notification"
	}
	os.WriteFile(h.log, nil, 0o644)
	event, _ := json.Marshal(map[string]any{"event": kind, "data": map[string]any{"pane_id": pane, "workspace_id": "w1",
		"agent_status": status}})
	done := h.run(append([]string{"HERDR_PLUGIN_EVENT_JSON=" + string(event)}, extra...)...)
	if done.code != 0 || done.stdout != "" || done.stderr != "" {
		h.t.Fatalf("the hook: %s", done)
	}
	var found []string
	for _, line := range strings.Split(fileText(h.log), "\n") {
		if strings.HasPrefix(line, prefix) {
			found = append(found, line)
		}
	}
	return found
}

func (h *guardHook) run(extra ...string) laneRun {
	self, _ := os.Executable()
	return runProgram(h.t, self, nil, gokit.With(h.env, append(extra, laneFakeEnv+"=laneguard")...))
}

// assignGuard is a started lane with its pane identity recorded and the assignment record `lane send` wrote, sent a
// minute ago with result its result path: the record's path.
func (h *guardHook) assign(lane, result string, start map[string]any) string {
	os.MkdirAll(h.lanes+"/"+lane+"/.meta", 0o755)
	start["server"], start["instance"] = guardServer, guardInstance
	data, _ := json.Marshal(start)
	os.WriteFile(h.lanes+"/"+lane+"/.meta/lane.json", data, 0o644)
	sent := nowSeconds() - 60
	record := h.lanes + "/" + lane + "/.meta/assignment.json"
	data, _ = json.Marshal(map[string]any{"v": 1, "target": lane, "provider": "herdr", "server": guardServer,
		"pane": start["pane_id"], "instance": guardInstance, "send_id": "20261217T120000-0123456789ab",
		"result_path": result, "sent": sent, "submitted": "shown", "checkpoints": nil, "announced": nil,
		"delivered": nil, "failure": nil, "updated": sent})
	os.WriteFile(record, data, 0o644)
	return record
}

// toldDigests is the record's (announced, delivered) digests; delivered: first a wait delivers the result in that file.
func toldDigests(t *testing.T, record, delivered string) [2]any {
	data := map[string]any{}
	json.Unmarshal([]byte(fileText(record)), &data)
	if delivered != "" {
		data["delivered"] = digestOf(t, delivered)
		out, _ := json.Marshal(data)
		os.WriteFile(record, out, 0o644)
	}
	return [2]any{data["announced"], data["delivered"]}
}

func digestOf(t *testing.T, path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestThePluginKeepsItsIDEventsLauncherAndOneInstalledRoot(t *testing.T) {
	// Since the switchover (#310) every command runs the loomux binary's laneguard entry, and nothing without it.
	var manifest struct {
		ID     string `toml:"id"`
		Events []struct {
			On      string   `toml:"on"`
			Command []string `toml:"command"`
		} `toml:"events"`
	}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "tools/loomux/herdr-plugins/laneguard/herdr-plugin.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	launcher := `b="$HOME/.local/bin/loomux"; [ -f "$b" ] && [ -x "$b" ] || exit 0; exec "$b" --as=` + LaneguardEntry
	var on []string
	for _, event := range manifest.Events {
		on = append(on, event.On)
		if !reflect.DeepEqual(event.Command, []string{"/bin/sh", "-c", launcher}) {
			t.Errorf("command %q", event.Command)
		}
	}
	if manifest.ID != "loomatic.laneguard" || !reflect.DeepEqual(on, []string{"pane.agent_status_changed", "pane.exited",
		"pane.closed"}) {
		t.Errorf("%s %v", manifest.ID, on)
	}
	var installer struct {
		Components map[string]struct {
			SyncRoots []map[string]any `toml:"sync_roots"`
		} `toml:"components"`
	}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "installer/manifest.toml"), &installer); err != nil {
		t.Fatal(err)
	}
	var roots []map[string]any
	for _, root := range installer.Components["herdr"].SyncRoots {
		if strings.HasPrefix(root["source"].(string), "tools/loomux/herdr-plugins/laneguard") {
			roots = append(roots, root)
		}
	}
	if !reflect.DeepEqual(roots, []map[string]any{{"source": "tools/loomux/herdr-plugins/laneguard",
		"target": "~/.local/share/herdr/plugins/laneguard", "type": "dir", "delete": true}}) {
		t.Errorf("roots %v", roots)
	}
	manifests, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(gokit.RepoPath(t,
		"tools/loomux/herdr-plugins/laneguard/herdr-plugin.toml"))), "*", "herdr-plugin.toml"))
	count := 0
	for _, path := range manifests {
		var other struct {
			ID string `toml:"id"`
		}
		toml.DecodeFile(path, &other)
		if other.ID == "loomatic.laneguard" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d plugins named loomatic.laneguard", count)
	}
}

func TestABlockedLaneWithNoWaitIsAHerdrNotification(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardHook)")
	h := newGuardHook(t)
	shown := h.fire("w1:p4", "blocked", "", "")
	if len(shown) != 1 || !strings.HasPrefix(shown[0], "herdr notification show Lane fix-auth is blocked --body No lane "+
		"wait is armed on fix-auth. Read the dialog in full: herdr agent read fix-auth --source recent-unwrapped;") ||
		!strings.HasSuffix(shown[0], "then re-arm: lane wait fix-auth. --sound request") ||
		!strings.Contains(fileText(h.log), "herdr agent get fix-auth") {
		t.Errorf("%q\n%s", shown, fileText(h.log))
	}
}

func TestAGoneServicePaneGoesToMuxServiceClosedOnHerdrUnlessStoppedDeliberately(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardHook)")
	h := newGuardHook(t)
	record := h.svcs + "/tunnel.json"
	os.WriteFile(record, []byte(`{"pane_id": "w1:p6", "token": "generation", "command": ["ssh", "-N", "box"]}`), 0o644)
	called := []string{"loomux-service closed w1:p6 --name tunnel --token generation LOOMUX_BACKEND=herdr PATH=" + h.bin}
	for _, kind := range []string{"pane_exited", "pane_closed"} {
		if got := h.fire("w1:p6", "", kind, "loomux-service"); !reflect.DeepEqual(got, called) {
			t.Errorf("%s: %q", kind, got)
		}
	}
	if got := h.fire("w1:p6", "", "pane_closed", "loomux-service", "HERDR_PLUGIN_EVENT=pane.closed"); !reflect.DeepEqual(got, called) {
		t.Errorf("named event: %q", got)
	}
	if got := h.fire("w1:p6", "blocked", "", "loomux-service"); len(got) != 0 {
		t.Errorf("blocked: %q", got)
	}
	os.WriteFile(record, []byte(`{"pane_id": "w1:p6", "token": "generation", "stopped_at": 1}`), 0o644)
	if got := h.fire("w1:p6", "", "pane_exited", "loomux-service"); len(got) != 0 {
		t.Errorf("a deliberate stop: %q", got)
	}
}

func TestALongNoticeReachesHerdrUncut(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	h := newGuardHook(t)
	result := h.base + "/" + strings.Repeat("long-result-file-name-", 6) + "result.md"
	h.assign("fix-auth", result, map[string]any{"pane_id": "w1:p4", "result_file": result})
	writeScript(t, result, "findings\nRESULT: BLOCKED "+strings.Repeat("a reason that goes on ", 10)+"\n")
	shown := h.fire("w1:p4", "idle", "", "")
	if len(shown) != 1 {
		t.Fatalf("%q", shown)
	}
	body := strings.TrimSuffix(strings.SplitN(shown[0], " --body ", 2)[1], " --sound request")
	if len(body) <= 400 || !strings.HasPrefix(body, result+" ends with 'RESULT: BLOCKED a reason that goes on") ||
		!strings.HasSuffix(body, "Pane: herdr agent read fix-auth --source recent-unwrapped.") {
		t.Errorf("%d: %q", len(body), body)
	}
}

func TestAGoneCoordinatorPaneIsToldOnceForBothEvents(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardHook)")
	h := newGuardHook(t)
	os.WriteFile(h.lanes+"/fix-auth/.meta/lane.json", []byte(`{"pane_id": "w1:p4", "coordinator": "w1:p1"}`), 0o644)
	shown := h.fire("w1:p1", "", "pane_exited", "")
	if len(shown) != 1 || !strings.Contains(shown[0], "Coordinator pane w1:p1 is gone with 1 open lane(s) --body Lanes it "+
		"started: fix-auth.") {
		t.Errorf("%q", shown)
	}
	if got := h.fire("w1:p1", "", "pane_closed", ""); len(got) != 0 {
		t.Errorf("twice: %q", got)
	}
}

func TestAResultAWaitDeliveredKeepsALateIdleEventSilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	h := newGuardHook(t)
	result := h.base + "/result.md"
	record := h.assign("fix-auth", result, map[string]any{"pane_id": "w1:p4", "result_file": h.base + "/start-result.md"})
	writeScript(t, result, "findings\nRESULT: done\n")
	shown := h.fire("w1:p4", "idle", "", "")
	if len(shown) != 1 || !strings.Contains(shown[0], "Lane fix-auth has a result nobody is waiting for") ||
		!strings.Contains(shown[0], "--body "+result+" ends with") {
		t.Fatalf("%q", shown)
	}
	if got := toldDigests(t, record, ""); got != [2]any{digestOf(t, result), nil} {
		t.Errorf("told %v", got)
	}
	for _, suffix := range []string{".announced", ".seen"} {
		if exists(h.lanes + "/fix-auth" + suffix) {
			t.Errorf("a %s file", suffix)
		}
	}
	writeScript(t, result, "findings\nRESULT: done, delivered\n")
	toldDigests(t, record, result)
	if got := h.fire("w1:p4", "idle", "", ""); len(got) != 0 {
		t.Errorf("after delivery: %q", got)
	}
}

func TestAResultToldOnlyToTheUserIsStillUnreadForItsCoordinator(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	h := newGuardHook(t)
	result := h.base + "/result.md"
	record := h.assign("fix-new", result, map[string]any{"pane_id": "w1:p8", "coordinator": "w1:p1", "result_file": result})
	os.WriteFile(h.agents+"/fix-new", []byte("done"), 0o644)
	os.WriteFile(h.agents+"/w1:p1", []byte("idle"), 0o644)
	writeScript(t, result, "RESULT: done\n")
	if got := h.fire("w1:p8", "done", "", ""); len(got) != 1 {
		t.Fatalf("%q", got)
	}
	if got := toldDigests(t, record, ""); got != [2]any{digestOf(t, result), nil} {
		t.Errorf("told %v", got)
	}
	shown := h.fire("w1:p1", "idle", "", "")
	if len(shown) != 1 || !strings.Contains(shown[0], "--body Lanes: fix-new (done, result unread).") {
		t.Fatalf("%q", shown)
	}
	h.fire("w1:p1", "working", "", "")
	toldDigests(t, record, result)
	if got := h.fire("w1:p1", "idle", "", ""); len(got) != 0 {
		t.Errorf("after delivery: %q", got)
	}
}

// The Python's third case (a plugin copied alone, with no lane library anywhere) has no Go counterpart: the engine is
// in the binary, never looked up.
func TestFailuresAndAMissingLibraryAreSilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardHook)")
	h := newGuardHook(t)
	if got := h.fire("w1:p4", "blocked", "", "", "HERDR_BIN_PATH="+h.base+"/no-herdr"); len(got) != 0 {
		t.Errorf("%q", got)
	}
	if done := h.run("HERDR_PLUGIN_EVENT_JSON=not json"); done.code != 0 || done.stdout != "" || done.stderr != "" {
		t.Error(done)
	}
}

// The plugin's command, as Herdr runs it: the installed loomux binary's laneguard entry with the event on stdin, and a
// silent success while loomux is not installed (a Go-less home keeps the plugin linked, #308) or is no executable file.
func TestThePluginCommandRunsTheInstalledLoomuxOrNothing(t *testing.T) {
	osTest(t, "it starts a real child process")
	var manifest struct {
		Events []struct {
			Command []string `toml:"command"`
		} `toml:"events"`
	}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "tools/loomux/herdr-plugins/laneguard/herdr-plugin.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	run := func() (string, error) {
		command := exec.Command(manifest.Events[0].Command[0], manifest.Events[0].Command[1:]...)
		command.Env = gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPath())
		command.Stdin = strings.NewReader(`{"event": "pane.closed"}`)
		out, err := command.CombinedOutput()
		return string(out), err
	}
	if out, err := run(); err != nil || out != "" {
		t.Fatalf("without loomux: %q %v", out, err)
	}
	binary := filepath.Join(home, ".local/bin/loomux")
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s|' \"$@\"; cat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || out != "" {
		t.Fatalf("a loomux that is no executable: %q %v", out, err)
	}
	if err := os.Chmod(binary, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || out != "--as="+LaneguardEntry+`|{"event": "pane.closed"}` {
		t.Fatalf("with loomux: %q %v", out, err)
	}
}

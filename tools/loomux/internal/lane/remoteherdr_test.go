package lane

// tools/mux/tests/lane/test_lane_sub_coordinator.py, RemoteHerdrSubCoordinatorTests, on the RemoteHerdrTestCase fixture
// of test_lane_sub_coordinator_tree.py: a remote coordinator lane (`--machine`, forwarded) on Herdr.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// machineSSH and machineZsh are fake_forwarding.py's MACHINE_SSH and MACHINE_ZSH, unchanged.
const (
	machineSSH = `#!/bin/sh
if [ -n "$FAKE_SSH_ARGV" ]; then printf '%s\037' "$@" >> "$FAKE_SSH_ARGV"; echo >> "$FAKE_SSH_ARGV"; fi
for last; do :; done
target=""
while [ $# -gt 1 ]; do case "$1" in -o) shift 2 ;; *) target="$1"; shift ;; esac; done
echo "ssh $target: $last" >> "$FAKE_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then echo "ssh: connect to host box port 22: Connection refused" >&2; exit 255; fi
case "$last" in "zsh -lc "*) ;; *) export XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1 ;; esac
exec sh -c "$last"
`
	machineZsh = `#!/bin/sh
[ "$1" = "-lc" ] || exit 2
export XDG_STATE_HOME="$FAKE_PEER_STATE" FAKE_ON_PEER=1
exec sh -c "$2"
`
)

type remoteHerdr struct {
	*forward
	panePids string
}

func newRemoteHerdr(t *testing.T) *remoteHerdr {
	f := newForward(t)
	r := &remoteHerdr{forward: f, panePids: f.base + "/pane-pids.json"}
	os.WriteFile(r.panePids, []byte("{}"), 0o644)
	os.Rename(f.bin+"/herdr", f.bin+"/herdr-real")
	writeScript(t, f.bin+"/herdr", fakeWrapper("herdr-pids"))
	writeScript(t, f.bin+"/ssh-real", machineSSH)
	writeScript(t, f.bin+"/ssh", sshStripLaneEnv)
	writeScript(t, f.bin+"/zsh", machineZsh)
	writeScript(t, f.bin+"/claude", "#!/bin/sh\necho '{\"loggedIn\": true}'\n")
	os.MkdirAll(f.base+"/config/loomux", 0o755)
	os.WriteFile(f.base+"/config/loomux/routing.toml", []byte(coordinatorRoutes), 0o644)
	return r
}

func (r *remoteHerdr) hereEnv(extra ...string) []string {
	return append([]string{"FAKE_PANE_PIDS=" + r.panePids, "FAKE_COORD_STATE=" + r.state}, extra...)
}

// inPane runs `lane args` from inside pane (its root process while it runs).
func (r *remoteHerdr) inPane(pane string, args []string, extra ...string) laneRun {
	self, _ := os.Executable()
	return runProgram(r.t, self, append([]string{r.panePids, pane, r.laneBin}, args...), gokit.With(r.env(r.hereEnv(extra...)...), laneFakeEnv+"=in-herdr-pane"))
}

func (r *remoteHerdr) peerRecordOf(lane string) map[string]any {
	r.t.Helper()
	return readMap(r.t, r.peer+"/"+lane+"/.meta/lane.json")
}

// inside is the environment of a command run in lane name's pane on box2.
func (r *remoteHerdr) inside(name string, record map[string]any, extra ...string) []string {
	pane := record["pane_id"].(string)
	return append([]string{"XDG_STATE_HOME=" + r.base + "/peer-state", "FAKE_ON_PEER=1", "HERDR_PANE_ID=" + pane, "FAKE_PANE=" + pane,
		"LOOMATIC_LANE=" + name, "LOOMATIC_LANE_GENERATION=" + pyText(record["generation"])}, extra...)
}

func (r *remoteHerdr) startSub() map[string]any {
	r.t.Helper()
	if started := r.lane([]string{"start", "sub-r", "--role", "coordinator", "--machine", "box2", "--cwd", r.worktree}, r.hereEnv()...); started.code != 0 {
		r.t.Fatal(started)
	}
	return r.peerRecordOf("sub-r")
}

func TestRemoteHerdrSubRecordsAndAuthorizesChildren(t *testing.T) {
	r := newRemoteHerdr(t)
	mirror := r.startSub()
	pointer := readMap(t, r.lanes+"/sub-r/.meta/forward.json")
	for where, data := range map[string]map[string]any{"pointer": pointer, "record there": mirror} {
		if data["role"] != "coordinator" || data["orchestrate"] != true || data["depth"] != 1.0 || data["parent"] != nil {
			t.Fatal(where, data)
		}
	}
	pane := mirror["pane_id"].(string)
	subEnv := r.inside("sub-r", mirror)
	if child := r.inPane(pane, []string{"start", "child-r", "--kind", "claude", "--cwd", r.worktree}, subEnv...); child.code != 0 {
		t.Fatal(child)
	}
	child := r.peerRecordOf("child-r")
	if child["depth"] != 2.0 || child["parent"] != "sub-r" || child["coordinator"] != pane || child["orchestrate"] == true {
		t.Fatal(child)
	}
	refusedOneLineRoot(t, r.inPane(pane, []string{"start", "sub-nested", "--role", "coordinator", "--cwd", r.worktree}, subEnv...),
		"remote herdr sub starting coordinator")
	grandEnv := append(append([]string{}, subEnv...), "LOOMATIC_LANE=child-r", "LOOMATIC_LANE_GENERATION="+pyText(child["generation"]))
	refusedOneLineRoot(t, r.inPane(child["pane_id"].(string), []string{"start", "grand-r", "--kind", "claude", "--cwd", r.worktree}, grandEnv...),
		"remote herdr depth-2 child")
}

func TestRemoteCoordinatorLaneSeesWakesForAndCascadeClosesItsNestedLanes(t *testing.T) {
	r := newRemoteHerdr(t)
	mirror := r.startSub()
	subPane := mirror["pane_id"].(string)
	subEnv := r.inside("sub-r", mirror, "LANE_MAX_DEPTH=2")
	if started := r.inPane(subPane, []string{"start", "child-c", "--role", "coordinator", "--cwd", r.worktree}, subEnv...); started.code != 0 {
		t.Fatal(started)
	}
	child := r.peerRecordOf("child-c")
	if child["depth"] != 2.0 || child["parent"] != "sub-r" || child["orchestrate"] != true {
		t.Fatal(child)
	}
	childEnv := r.inside("child-c", child, "LANE_MAX_DEPTH=2")
	childPane := child["pane_id"].(string)
	if started := r.inPane(childPane, []string{"start", "grand-r", "--kind", "claude", "--cwd", r.worktree}, childEnv...); started.code != 0 {
		t.Fatal(started)
	}
	if grand := r.peerRecordOf("grand-r"); grand["depth"] != 3.0 || grand["parent"] != "child-c" {
		t.Fatal(grand)
	}
	status := r.inPane(subPane, []string{"status", "--json"}, subEnv...)
	rows := rowsByLane(t, status.stdout)
	if status.code != 0 || len(rows) != 3 || rows["sub-r"] == nil || rows["child-c"] == nil || rows["grand-r"] == nil {
		t.Fatal(status)
	}
	self, _ := os.Executable()
	watch := spawnProgram(t, self, []string{r.panePids, subPane, r.laneBin, "watch", "child-c", "--foreground", "--timeout-min", "0.5"},
		gokit.With(r.env(r.hereEnv(subEnv...)...), laneFakeEnv+"=in-herdr-pane"))
	deadline := time.Now().Add(15 * time.Second)
	for !exists(watchMarkerPath(r.peer, "child-c")) && watch.running() {
		if time.Now().After(deadline) {
			t.Fatal("the watch on child-c never armed")
		}
		time.Sleep(30 * time.Millisecond) // sleep poll: until the watch armed there
	}
	if asked := r.inPane(childPane, []string{"checkpoint", "--kind", "question", "remote question?"}, childEnv...); asked.code != 0 {
		t.Fatal(asked)
	}
	if watched := watch.wait(t, 40*time.Second); !strings.Contains(watched.stdout+watched.stderr, "remote question?") {
		t.Fatal(watched)
	}
	if closed := r.inPane(subPane, []string{"close", "child-c", "--cascade"}, subEnv...); closed.code != 0 || exists(r.peer+"/grand-r/.meta/lane.json") ||
		exists(r.peer+"/child-c/.meta/lane.json") {
		t.Error(closed)
	}
}

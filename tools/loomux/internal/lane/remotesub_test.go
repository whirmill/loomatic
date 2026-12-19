package lane

// tools/mux/tests/lane/test_lane_sub_coordinator_tree.py, RemoteRexSubCoordinatorTests: a remote `--machine`
// sub-coordinator on a Rex host (forwarded, #220).

import (
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// inBlockAt runs `lane args` from inside block of the fake rex state at statePath.
func (r *remoteRex) inBlockAt(statePath, block string, args []string, extra ...string) laneRun {
	self, _ := os.Executable()
	return runProgram(r.t, self, append([]string{statePath, block, r.laneBin}, args...), append(r.env(extra...), laneFakeEnv+"=in-rex-block"))
}

func TestRemoteRexSubRecordsAndAuthorizesChildren(t *testing.T) {
	r := newRemoteRex(t)
	if started := r.lane([]string{"start", "sub-rx", "--role", "coordinator", "--machine", "box2", "--cwd", r.cwd}, "FAKE_AGENT_MODE=idle"); started.code != 0 {
		t.Fatal(started)
	}
	pointer := readMap(t, r.lanes+"/sub-rx/.meta/forward.json")
	mirror := readMap(t, r.peerLanes+"/sub-rx/.meta/lane.json")
	for where, data := range map[string]map[string]any{"pointer": pointer, "record there": mirror} {
		if data["role"] != "coordinator" || data["orchestrate"] != true || data["depth"] != 1.0 || data["parent"] != nil {
			t.Fatal(where, data)
		}
	}
	block := mirror["pane_id"].(string)
	peerSubEnv := []string{"XDG_STATE_HOME=" + r.peerHome, "FAKE_ON_PEER=1", "REX_BLOCK=" + block, "LOOMATIC_LANE=sub-rx",
		"LOOMATIC_LANE_GENERATION=" + mirror["generation"].(string)}
	child := r.inBlockAt(r.peerState, block, []string{"start", "child-rx", "--kind", "claude", "--cwd", r.cwd, "--force"}, append(peerSubEnv, "FAKE_AGENT_MODE=idle")...)
	if child.code != 0 {
		t.Fatal(child)
	}
	childRecord := readMap(t, r.peerLanes+"/child-rx/.meta/lane.json")
	if childRecord["depth"] != 2.0 || childRecord["parent"] != "sub-rx" || childRecord["coordinator"] != block || childRecord["orchestrate"] == true {
		t.Fatal(childRecord)
	}
	refusedOneLineRoot(t, r.inBlockAt(r.peerState, block, []string{"start", "sub-nested", "--role", "coordinator", "--cwd", r.cwd, "--force"}, peerSubEnv...),
		"remote rex sub starting coordinator")
	childBlock := childRecord["pane_id"].(string)
	grandEnv := append(append([]string{}, peerSubEnv...), "REX_BLOCK="+childBlock, "LOOMATIC_LANE=child-rx", "LOOMATIC_LANE_GENERATION="+childRecord["generation"].(string))
	refusedOneLineRoot(t, r.inBlockAt(r.peerState, childBlock, []string{"start", "grand-rx", "--kind", "claude", "--cwd", r.cwd, "--force"}, grandEnv...),
		"remote rex depth-2 child")
}

func TestLocalSubStartingRemoteChildRecordsDepthAndParent(t *testing.T) {
	r := newRemoteRex(t)
	if sub := r.lane([]string{"start", "sub-loc", "--role", "coordinator", "--cwd", r.cwd, "--force"}, "FAKE_AGENT_MODE=idle"); sub.code != 0 {
		t.Fatal(sub)
	}
	record := r.record("sub-loc")
	child := r.inBlock(record["pane_id"].(string), []string{"start", "child-rem", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd, "--force"},
		append(rexSubEnv("sub-loc", record), "FAKE_AGENT_MODE=idle")...)
	if child.code != 0 {
		t.Fatal(child)
	}
	for where, data := range map[string]map[string]any{"pointer": readMap(t, r.lanes+"/child-rem/.meta/forward.json"),
		"record there": readMap(t, r.peerLanes+"/child-rem/.meta/lane.json")} {
		if data["depth"] != 2.0 || data["parent"] != "sub-loc" || data["orchestrate"] == true {
			t.Error(where, data)
		}
	}
}

func TestLocalHerdrSubStartingRemoteRexChildPinsCoordinator(t *testing.T) {
	r := newRemoteRex(t)
	dual := r.herdrBesideRex()
	panePids := r.tmp + "/herdr-srv-pids.json"
	herdrRoot := append(append([]string{}, dual...), "LOOMUX_BACKEND=herdr", "HERDR_PANE_ID=w1:p1", "CLAUDE_CODE_SESSION_ID=own-session")
	if sub := r.lane([]string{"start", "sub-h", "--role", "coordinator", "--cwd", r.cwd, "--force"}, herdrRoot...); sub.code != 0 {
		t.Fatal(sub)
	}
	record := r.record("sub-h")
	subH := append(append([]string{}, dual...), "CLAUDE_CODE_SESSION_ID=", "HERDR_PANE_ID="+record["pane_id"].(string), "LOOMATIC_LANE=sub-h",
		"LOOMATIC_LANE_GENERATION="+record["generation"].(string))
	inPane := func(args []string, extra ...string) laneRun {
		self, _ := os.Executable()
		return runProgram(t, self, append([]string{panePids, record["pane_id"].(string), r.laneBin}, args...),
			gokit.With(r.env(append(append([]string{}, subH...), extra...)...), laneFakeEnv+"=in-herdr-pane"))
	}
	for _, test := range [][2]string{{"child-rem-rex", rexCaller}, {"child-rem-rex2", ""}} {
		started := inPane([]string{"start", test[0], "--kind", "claude", "--machine", "box2", "--cwd", r.cwd, "--force"}, "LOOMUX_BACKEND=rex", "REX_BLOCK="+test[1],
			"FAKE_AGENT_MODE=idle")
		if started.code != 0 {
			t.Fatal(test[0], started)
		}
		pointer := readMap(t, r.lanes+"/"+test[0]+"/.meta/forward.json")
		if pointer["coordinator"] != record["pane_id"] || pointer["parent"] != "sub-h" || pointer["depth"] != 2.0 || pointer["machine"] != "box2" || pointer["backend"] != "rex" {
			t.Fatal(test[0], "must pin coordinator to sub-h's Herdr pane:", pointer)
		}
	}
	if sent := inPane([]string{"send", "child-rem-rex", "hi", "--no-wait"}, "LOOMUX_BACKEND=herdr"); sent.code != 0 {
		t.Fatal(sent)
	}
	status := inPane([]string{"status", "--json"}, "LOOMUX_BACKEND=herdr")
	rows := rowsByLane(t, status.stdout)
	if status.code != 0 || rows["sub-h"] == nil || rows["child-rem-rex"] == nil || rows["child-rem-rex2"] == nil || rows["child-rem-rex"]["parent"] != "sub-h" {
		t.Fatal(status)
	}
	refused := r.lane([]string{"close", "sub-h"}, herdrRoot...)
	if !strings.Contains(refusedClean(t, refused, "plain close sub-h with remote Rex children"), "--cascade") || !exists(r.lanes+"/sub-h/.meta/lane.json") ||
		!exists(r.lanes+"/child-rem-rex/.meta/forward.json") {
		t.Fatal(refused)
	}
	untilIdle(t, "child-rem-rex", func() laneRun { return inPane([]string{"status", "--json"}, "LOOMUX_BACKEND=herdr") })
	cascaded := r.lane([]string{"close", "sub-h", "--cascade"}, herdrRoot...)
	if cascaded.code != 0 || exists(r.lanes+"/sub-h/.meta/lane.json") {
		t.Fatal(cascaded)
	}
	for _, name := range []string{"child-rem-rex", "child-rem-rex2"} {
		if exists(r.lanes+"/"+name+"/.meta/forward.json") || exists(r.peerLanes+"/"+name+"/.meta/lane.json") {
			t.Error(name, "not closed")
		}
	}
}

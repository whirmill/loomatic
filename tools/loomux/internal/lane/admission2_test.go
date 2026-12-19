package lane

// tools/mux/tests/lane/test_lane_start_admission.py, part 2 (HerdrAdmissionTests): concurrent starts against the
// cap, reservations in flight, and the admission lock.

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var loaded = []string{"FAKE_LOAD=9.5", "FAKE_CPU=97"}

// parallel runs launch for every name at once: name -> its run.
func parallel(names []string, launch func(string) laneRun) map[string]laneRun {
	results := map[string]laneRun{}
	var mutex sync.Mutex
	var group sync.WaitGroup
	for _, name := range names {
		group.Add(1)
		go func() {
			defer group.Done()
			done := launch(name)
			mutex.Lock()
			results[name] = done
			mutex.Unlock()
		}()
	}
	group.Wait()
	return results
}

func (a *admission) paneLabels(names []string) []string {
	var labels []string
	for _, pane := range a.panes() {
		if label, ok := pane["label"].(string); ok && contains(names, label) {
			labels = append(labels, label)
		}
	}
	sort.Strings(labels)
	return labels
}

func TestTwoConcurrentStartsForOneFreeSlotAdmitExactlyOneHoweverLoadedTheMachine(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	if first := a.lane(a.startArgs("lane-1"), append([]string{"FAKE_BUDGET=2"}, loaded...)...); first.code != 0 {
		t.Fatal(first)
	}
	names := []string{"slot-a", "slot-b"}
	results := parallel(names, func(name string) laneRun {
		return a.lane(a.startArgs(name, "--share-cwd"), append([]string{"FAKE_BUDGET=2", "FAKE_TAB_DELAY_S=0.25", "FAKE_BARRIER_DIR=" + a.base + "/barrier-one-slot",
			"FAKE_BARRIER_N=2"}, loaded...)...)
	})
	var admitted []string
	for _, name := range names {
		if results[name].code == 0 {
			admitted = append(admitted, name)
		}
	}
	if len(admitted) != 1 {
		t.Fatal(results)
	}
	refused := names[0]
	if refused == admitted[0] {
		refused = names[1]
	}
	if results[refused].code != 1 || !strings.Contains(results[refused].stderr, "this machine is at its lane cap: 2 lane(s) reach the cap of 2") ||
		exists(a.lanes()+"/"+refused+"/.meta/lane.json") || strings.Join(a.paneLabels(names), ",") != admitted[0] || len(a.entries()) != 0 {
		t.Error(results, a.entries())
	}
}

func TestAFailedStartReleasesItsReservation(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	held, release := a.base+"/broken-held", a.base+"/broken-release"
	broken := a.spawn(a.startArgs("broken-1"), append([]string{"FAKE_BUDGET=1", "FAKE_START=broken", "FAKE_TAB_GATE_DONE=" + held,
		"FAKE_TAB_GATE_RELEASE=" + release}, loaded...)...)
	if !waitUntil(10*time.Second, func() bool { return exists(held) }) {
		broken.command.Process.Kill()
		t.Fatal("the broken start never reached its tab creation", broken.wait(t, 15*time.Second))
	}
	entries := len(a.entries())
	counted := a.lane(a.startArgs("while-held", "--share-cwd"), append([]string{"FAKE_BUDGET=1"}, loaded...)...)
	os.WriteFile(release, []byte("go"), 0o644)
	out := broken.wait(t, 30*time.Second)
	if entries != 1 || counted.code != 1 || !strings.Contains(counted.stderr, "1 lane(s) reach the cap of 1") {
		t.Fatal(entries, counted)
	}
	if out.code == 0 || !strings.Contains(out.stdout+out.stderr, "agent_launch_failed") || exists(a.lanes()+"/broken-1/.meta/lane.json") || len(a.entries()) != 0 {
		t.Fatal(out, a.entries())
	}
	recovered := a.lane(a.startArgs("after-broken", "--share-cwd"), append([]string{"FAKE_BUDGET=1"}, loaded...)...)
	if recovered.code != 0 {
		t.Fatal(recovered)
	}
	laneCountText(t, recovered.stdout, 0)
}

func TestAtomicConcurrentStartsLocalBudgetAlwaysEnforced(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	names := []string{"conc-1", "conc-2", "conc-3", "conc-4"}
	results := parallel(names, func(name string) laneRun {
		return a.lane(a.startArgs(name, "--share-cwd"), "FAKE_BUDGET=2", "FAKE_TAB_DELAY_S=0.25", "FAKE_BARRIER_DIR="+a.base+"/barrier-local", "FAKE_BARRIER_N=4")
	})
	var admitted, refused []string
	for _, name := range names {
		if results[name].code == 0 {
			admitted = append(admitted, name)
		} else {
			refused = append(refused, name)
		}
	}
	if len(admitted) != 2 || len(refused) != 2 {
		t.Fatal(results)
	}
	for _, name := range refused {
		if results[name].code != 1 || !strings.Contains(results[name].stderr, "--force") || exists(a.lanes()+"/"+name+"/.meta/lane.json") {
			t.Error(name, results[name])
		}
	}
	if strings.Join(a.paneLabels(names), ",") != strings.Join(admitted, ",") {
		t.Fatal(a.paneLabels(names), admitted)
	}
	forceNames := []string{"force-1", "force-2", "force-3"}
	forced := parallel(forceNames, func(name string) laneRun {
		return a.lane(a.startArgs(name, "--share-cwd", "--force"), "FAKE_BUDGET=1", "FAKE_TAB_DELAY_S=0.15", "FAKE_BARRIER_DIR="+a.base+"/barrier-force",
			"FAKE_BARRIER_N=3")
	})
	for name, done := range forced {
		if done.code != 0 {
			t.Error(name, done)
		}
	}
}

func TestConcurrentSameNameStartPreservesInFlightReservation(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	bReady, bRelease, aInFlight, aRelease := a.base+"/b-ready", a.base+"/b-release", a.base+"/a-in-flight", a.base+"/a-release"
	writeScript(t, a.base+"/heavy-gated", fakeWrapper("heavy-gated"))
	a.constants["mux_lane.api.HEAVY_BIN"] = a.base + "/heavy-gated"
	procB := a.spawn(a.startArgs("dup"), "FAKE_BUDGET=1", "FAKE_HEAVY_DONE="+bReady, "FAKE_HEAVY_RELEASE="+bRelease)
	a.constants["mux_lane.api.HEAVY_BIN"] = a.base + "/heavy-status"
	var procA *spawned
	defer func() {
		os.WriteFile(bRelease, []byte("go"), 0o644)
		os.WriteFile(aRelease, []byte("go"), 0o644)
		procB.wait(t, 15*time.Second)
		if procA != nil {
			if done := procA.wait(t, 15*time.Second); done.code != 0 {
				t.Error("start A:", done)
			}
		}
		if !exists(a.lanes() + "/dup/.meta/lane.json") {
			t.Error("dup has no record")
		}
	}()
	if !waitUntil(10*time.Second, func() bool { return exists(bReady) }) {
		t.Fatal("start B never reached its gated heavy report")
	}
	procA = a.spawn(a.startArgs("dup"), "FAKE_BUDGET=1", "FAKE_TAB_GATE_DONE="+aInFlight, "FAKE_TAB_GATE_RELEASE="+aRelease)
	if !waitUntil(10*time.Second, func() bool { return exists(aInFlight) }) {
		t.Fatal("start A never reached its tab creation")
	}
	os.WriteFile(bRelease, []byte("go"), 0o644)
	if b := procB.wait(t, 15*time.Second); b.code != 1 {
		t.Fatal("duplicate start B:", b)
	}
	resC := a.lane(a.startArgs("other-lane", "--share-cwd"), "FAKE_BUDGET=1")
	if resC.code != 1 || !strings.Contains(resC.stderr, "--force") || exists(a.lanes()+"/other-lane/.meta/lane.json") {
		t.Error("start C admitted while A was in flight:", resC)
	}
}

func TestRefusalClosableHintDoesNotHoldAdmissionLock(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	if first := a.lane(a.startArgs("lane-1"), "FAKE_BUDGET=5"); first.code != 0 {
		t.Fatal(first)
	}
	hintDone, hintRelease := a.base+"/hint-done", a.base+"/hint-release"
	procA := a.spawn(a.startArgs("refused-a", "--share-cwd"), "FAKE_BUDGET=1", "FAKE_AGENT_GET_GATE_NAME=lane-1", "FAKE_AGENT_GET_GATE_DONE="+hintDone,
		"FAKE_AGENT_GET_GATE_RELEASE="+hintRelease)
	var resB laneRun
	func() {
		defer os.WriteFile(hintRelease, []byte("go"), 0o644)
		if !waitUntil(10*time.Second, func() bool { return exists(hintDone) }) {
			t.Fatal("refused start A never entered its closable hint")
		}
		a.constants["mux_lane.admission.LOCK_WAIT_S"] = 0.5
		resB = a.lane(a.startArgs("forced-b", "--share-cwd", "--force"), "FAKE_BUDGET=1")
	}()
	out := procA.wait(t, 15*time.Second)
	if resB.code != 0 || strings.Contains(resB.stderr, "admission is busy") {
		t.Error("start B blocked while A computed its hint:", resB)
	}
	if out.code != 1 || !strings.Contains(out.stderr, "lane-1") {
		t.Error("start A:", out)
	}
}

func TestSigkilledInFlightSweptAndCorruptPidDoesNotCrash(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	inFlight, release := a.base+"/kill-in-flight", a.base+"/kill-release"
	procA := a.spawn(a.startArgs("killed-a"), "FAKE_BUDGET=1", "FAKE_TAB_GATE_DONE="+inFlight, "FAKE_TAB_GATE_RELEASE="+release)
	if !waitUntil(10*time.Second, func() bool { return exists(inFlight) }) {
		t.Fatal("start A never entered its in-flight state")
	}
	procA.command.Process.Kill()
	procA.wait(t, 15*time.Second)
	os.WriteFile(release, []byte("go"), 0o644)
	if len(a.entries()) == 0 {
		t.Fatal("the SIGKILLed start left no in-flight entry to sweep")
	}
	data, _ := json.Marshal(map[string]any{"coordinator": "w1:p1", "machine": nil, "t": nowSeconds()})
	corrupt := strings.Replace(string(data), "{", fmt.Sprintf(`{"pid": %s, `, "1208925819614629174706176"), 1) // 1 << 80
	os.WriteFile(a.lanes()+"/.admission/corrupt-pid.json", []byte(corrupt), 0o644)
	recovered := a.lane(a.startArgs("after-kill", "--share-cwd"), "FAKE_BUDGET=1")
	if recovered.code != 0 || len(a.entries()) != 0 {
		t.Error(recovered, a.entries())
	}
}

package lane

// tools/mux/tests/lane/test_lane_watch.py's StopOrderTests: how a replacement stops a wait or watch, and what a
// call that died of a stop signal means to it.

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// recordSignals records the replacements' kills instead of sending them; every pid but 0 is in group.
func recordSignals(t *testing.T, group int) *[]string {
	stateDirFixture(t)
	var sent []string
	savedKill, savedGetpgid := sysKill, sysGetpgid
	t.Cleanup(func() { sysKill, sysGetpgid = savedKill, savedGetpgid })
	own, _ := syscall.Getpgid(0)
	sysGetpgid = func(pid int) (int, error) {
		if pid == 0 {
			return own, nil
		}
		return group, nil
	}
	sysKill = func(pid int, sig syscall.Signal) error {
		if pid < 0 {
			sent = append(sent, fmt.Sprintf("killpg %d %d", -pid, sig))
		} else {
			sent = append(sent, fmt.Sprintf("kill %d %d", pid, sig))
		}
		return nil
	}
	return &sent
}

func TestAReplacementSignalsTheWaitBeforeItsGroup(t *testing.T) {
	sent := recordSignals(t, 9004242)
	pidPath := StatePath("lane-o", ".pid")
	os.MkdirAll(filepath.Dir(pidPath), 0o755)
	replaced, err := ReplaceRunning(pidPath, &Running{PID: 9004243}, "lane wait")
	if err != nil || replaced == nil || *replaced != 9004243 {
		t.Fatal(replaced, err)
	}
	if fmt.Sprint(*sent) != "[kill 9004243 15 killpg 9004242 15]" || fileText(ReplacedMarker(pidPath)) == "" ||
		!sameRecord(jsonvalue.ReadObject(ReplacedMarker(pidPath)), jsonvalue.NewObject("pid", 9004243, "by", "lane wait")) {
		t.Error(*sent, fileText(ReplacedMarker(pidPath)))
	}
}

func TestAWatchReplacementSignalsTheWatchBeforeItsGroup(t *testing.T) {
	sent := recordSignals(t, 9004242)
	replaced := ReplaceWatch(9004243, []string{"lane-o"}, "lane watch lane-o", 0, nil)
	if replaced == nil || *replaced != 9004243 || fmt.Sprint(*sent) != "[kill 9004243 15 killpg 9004242 15]" ||
		!sameRecord(jsonvalue.ReadObject(StatePath("lane-o", ".watch.replaced")), jsonvalue.NewObject("pid", 9004243, "by", "lane watch lane-o")) {
		t.Error(replaced, *sent, fileText(StatePath("lane-o", ".watch.replaced")))
	}
}

func TestACallStoppedByASignalStopsThisProcessOnlyWhenItsMarkerNamesIt(t *testing.T) {
	stateDirFixture(t)
	marker := StatePath("lane-o", ".replaced")
	os.MkdirAll(filepath.Dir(marker), 0o755)
	var received []syscall.Signal
	savedRaise, savedMarkers := raiseStop, ReplacedMarkers
	stopMu.Lock()
	savedInstalled := stopInstalled
	stopInstalled = true
	stopMu.Unlock()
	t.Cleanup(func() {
		raiseStop, ReplacedMarkers = savedRaise, savedMarkers
		stopMu.Lock()
		stopInstalled = savedInstalled
		stopMu.Unlock()
	})
	raiseStop = func(sig syscall.Signal) { received = append(received, sig) }
	ReplacedMarkers = []string{marker}
	for _, test := range []struct {
		pid  int
		want int
	}{{0, 0}, {os.Getpid() + 1, 0}, {os.Getpid(), 1}} {
		received = nil
		if test.pid == 0 {
			os.Remove(marker)
		} else {
			writeJSONFile(t, marker, map[string]any{"pid": test.pid})
		}
		stoppedWith(-int(syscall.SIGTERM))
		if len(received) != test.want || (test.want == 1 && received[0] != syscall.SIGTERM) {
			t.Errorf("pid %d: %v", test.pid, received)
		}
	}
	received = nil
	stoppedWith(1)
	stoppedWith(-int(syscall.SIGKILL))
	if len(received) != 0 {
		t.Error(received)
	}
}

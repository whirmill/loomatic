package lane

// The fakes of test_lane_start_admission.py, run as this test binary (LANE_TEST_FAKE): a flock-serialized Herdr
// with its delay and gates, the N-way barrier on `claude auth status`, Rex servers down, hanging or slow per session,
// and heavy reports that arm a failure or wait at a gate.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var admissionFakes = map[string]func([]string) int{
	"herdr-locked":      lockedHerdrMain,
	"claude-barrier":    claudeBarrierMain,
	"rex-down":          rexDownMain,
	"rex-hang":          rexHangMain,
	"rex-slow-sessions": rexSlowSessionsMain,
	"heavy-arming":      armingHeavyMain,
	"heavy-gated":       gatedHeavyMain,
}

func envSeconds(key string) float64 {
	var value float64
	fmt.Sscan(os.Getenv(key), &value)
	return value
}

// waitGate writes the done file named by doneVar, then waits (up to 15 s) for the release file releaseVar names.
func waitGate(doneVar, releaseVar string) {
	done, release := os.Getenv(doneVar), os.Getenv(releaseVar)
	if done == "" || release == "" {
		return
	}
	os.WriteFile(done, []byte(fmt.Sprint(os.Getpid())), 0o644)
	waitUntil(15*time.Second, func() bool { return exists(release) })
}

// lockedHerdrMain is LOCKED_HERDR_WRAPPER: the fake Herdr behind an exclusive flock of its state, with
// FAKE_TAB_DELAY_S (of a tab create and a pane split) and the tab-create and agent-get gates.
func lockedHerdrMain(args []string) int {
	switch {
	case prefixed(args, "tab", "create"):
		if delay := envSeconds("FAKE_TAB_DELAY_S"); delay > 0 {
			// sleep fake: the fake herdr's scripted slow tab create (FAKE_TAB_DELAY_S)
			time.Sleep(time.Duration(delay * float64(time.Second)))
		}
		waitGate("FAKE_TAB_GATE_DONE", "FAKE_TAB_GATE_RELEASE")
	case prefixed(args, "pane", "split"):
		// sleep fake: the fake herdr's scripted slow pane split (FAKE_TAB_DELAY_S)
		time.Sleep(time.Duration(envSeconds("FAKE_TAB_DELAY_S") * float64(time.Second)))
	case prefixed(args, "agent", "get"):
		if target := os.Getenv("FAKE_AGENT_GET_GATE_NAME"); target == "" || (len(args) > 2 && args[2] == target) {
			waitGate("FAKE_AGENT_GET_GATE_DONE", "FAKE_AGENT_GET_GATE_RELEASE")
		}
	}
	return lockedHerdrServer(args)
}

// claudeBarrierMain is BARRIER_CLAUDE_WRAPPER: FAKE_BARRIER_N `claude auth status` calls wait for each other (up to
// FAKE_BARRIER_TIMEOUT_S), then the real fake claude (claude-real beside it) answers.
func claudeBarrierMain(args []string) int {
	barrier := os.Getenv("FAKE_BARRIER_DIR")
	var count int
	fmt.Sscan(os.Getenv("FAKE_BARRIER_N"), &count)
	if barrier != "" && count > 1 && prefixed(args, "auth", "status") {
		os.MkdirAll(barrier, 0o755)
		os.WriteFile(fmt.Sprintf("%s/%d.arrived", barrier, os.Getpid()), nil, 0o644)
		timeout := envSeconds("FAKE_BARRIER_TIMEOUT_S")
		if timeout == 0 {
			timeout = 5
		}
		waitUntil(time.Duration(timeout*float64(time.Second)), func() bool {
			arrived, _ := filepath.Glob(barrier + "/*.arrived")
			return len(arrived) >= count
		})
	}
	real := os.Getenv("FAKE_CLAUDE_REAL")
	err := syscall.Exec(real, append([]string{real}, args...), os.Environ())
	fmt.Fprintln(os.Stderr, err)
	return 127
}

func logRexCall(args []string) {
	data, _ := json.Marshal(args)
	appendLine(os.Getenv("FAKE_REX_CALLS"), string(data))
}

// rexDownMain is FAKE_REX_DOWN: a Rex whose server is down (exit 4), logging every call.
func rexDownMain(args []string) int {
	logRexCall(args)
	fmt.Fprintln(os.Stderr, "Error: could not reach Rex server")
	return 4
}

// rexHangMain is FAKE_REX_HANG: an unresponsive Rex server, logging every call, then sleeping FAKE_REX_HANG_S.
func rexHangMain(args []string) int {
	logRexCall(args)
	hang := envSeconds("FAKE_REX_HANG_S")
	if hang == 0 {
		hang = 10
	}
	// sleep fake: the fake rex hangs (FAKE_REX_HANG_S), past lane's call bound
	time.Sleep(time.Duration(hang * float64(time.Second)))
	return 0
}

// rexSlowSessionsMain is FAKE_REX_SLOW_SESSIONS: FAKE_REX_SESSIONS sessions at once, every `block ls` slow
// (FAKE_REX_BLOCK_S); every call logged.
func rexSlowSessionsMain(args []string) int {
	logRexCall(args)
	for _, word := range args {
		if word == "block" {
			slow := envSeconds("FAKE_REX_BLOCK_S")
			if slow == 0 {
				slow = 1.5
			}
			// sleep fake: the fake rex's slow block ls (FAKE_REX_BLOCK_S)
			time.Sleep(time.Duration(slow * float64(time.Second)))
			fmt.Println(`{"blocks": []}`)
			return 0
		}
	}
	sessions := 4
	if os.Getenv("FAKE_REX_SESSIONS") != "" {
		fmt.Sscan(os.Getenv("FAKE_REX_SESSIONS"), &sessions)
	}
	var rows []map[string]any
	for index := range sessions {
		rows = append(rows, map[string]any{"session_id": fmt.Sprintf("session:%d", index)})
	}
	data, _ := json.Marshal(map[string]any{"sessions": rows})
	fmt.Println(string(data))
	return 0
}

// armingHeavyMain is ARMING_HEAVY: the heavy report, arming FAKE_FAIL_ONCE on its first run only.
func armingHeavyMain([]string) int {
	code := heavyMain()
	flag := os.Getenv("FAKE_FAIL_ONCE")
	armed := strings.TrimSuffix(flag, filepath.Ext(flag)) + ".armed"
	if !exists(armed) {
		os.WriteFile(armed, nil, 0o644)
		os.WriteFile(flag, nil, 0o644)
	}
	return code
}

// gatedHeavyMain is the heavy report behind a gate: FAKE_HEAVY_DONE written, then FAKE_HEAVY_RELEASE awaited.
func gatedHeavyMain([]string) int {
	waitGate("FAKE_HEAVY_DONE", "FAKE_HEAVY_RELEASE")
	return heavyMain()
}

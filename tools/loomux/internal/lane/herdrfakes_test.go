package lane

// The Herdr fakes of tools/mux/tests/fakes/fake_mux_fixtures.py and test_lane_core.py: FAKE_HERDR_CLI, FAKE_CODEX and
// FAKE_HERDR_EVENTS (shell, as they are), FAKE_HEAVY and FAKE_HERDR_SERVER (this test binary's modes).

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// shGuard is SH_GUARD: a fake ends once the test that started it (FAKE_REX_OWNER) is gone.
const shGuard = `fixture_gone() { [ -n "${FAKE_REX_OWNER:-}" ] && ! kill -0 "$FAKE_REX_OWNER" 2>/dev/null; }
`

const fakeHerdrCLI = "#!/bin/sh\n" + shGuard + `echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "agent get") echo "{\"result\":{\"agent\":{\"name\":\"$3\",\"pane_id\":\"w1:p1\",\"agent_status\":\"${FAKE_STATUS:-working}\"}}}" ;;
  "agent prompt")
    case "${FAKE_SUBMIT:-working}" in
      stalled) echo '{"error":{"code":"agent_prompt_stalled","message":"no activity"}}' >&2; exit 1 ;;
      blocked) echo '{"error":{"code":"agent_blocked","message":"dialog"}}' >&2; exit 1 ;;
      *) echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
    esac ;;
  "agent wait")
    case "$4 $5" in
      "--until working")
        case "${FAKE_RESUME:-working}" in
          timeout) echo '{"error":{"code":"timeout","message":"timed out"}}' >&2; exit 1 ;;
          missing) echo '{"error":{"code":"agent_not_found","message":"no agent"}}' >&2; exit 1 ;;
          *) echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
        esac ;;
      "--until blocked")
        case "${FAKE_BLOCKED:-timeout}" in
          blocked) echo '{"result":{"agent":{"agent_status":"blocked"}}}' ;;
          missing) echo '{"error":{"code":"agent_not_found","message":"no agent"}}' >&2; exit 1 ;;
          *)
            polls=$(( $(cat "$FAKE_LOG.polls" 2>/dev/null || echo 0) + 1 )); echo "$polls" > "$FAKE_LOG.polls"
            if [ -n "$FAKE_RESULT_FILE" ] && [ "$polls" -ge 2 ]; then printf '%s\n' "$FAKE_RESULT_TEXT" > "$FAKE_RESULT_FILE"; fi
            sleep 0.2; echo '{"error":{"code":"timeout","message":"timed out"}}' >&2; exit 1 ;;
        esac ;;
      *)
        if [ -n "${FAKE_HOLD:-}" ]; then while [ ! -e "$FAKE_HOLD" ]; do fixture_gone && exit 0; sleep 0.1; done; fi
        case "${FAKE_STOP:-}" in
          replaced) printf '{"pid": %s, "by": "lane wait"}' "$PPID" > "$XDG_STATE_HOME/lane/$3/.meta/pid.replaced" ;;
          other) printf '{"pid": %s, "by": "lane wait"}' "$$" > "$XDG_STATE_HOME/lane/$3/.meta/pid.replaced" ;;
        esac
        if [ -n "${FAKE_STOP:-}" ]; then kill -TERM $$; fi
        sleep "${FAKE_DELAY:-0}"
        case "$FAKE_WAIT" in
          timeout) echo '{"error":{"code":"timeout","message":"timed out"}}' >&2; exit 1 ;;
          *) echo "{\"result\":{\"agent\":{\"agent_status\":\"$FAKE_WAIT\"}}}" ;;
        esac ;;
    esac ;;
  "pane process-info")
    if [ -n "${FAKE_SHELL_PID:-}" ]; then echo "{\"result\":{\"process_info\":{\"pane_id\":\"$4\",\"shell_pid\":$FAKE_SHELL_PID}}}"
    else echo '{"error":{"code":"unexpected","message":"no shell pid"}}' >&2; exit 1; fi ;;
esac
`

const fakeCodex = `#!/bin/sh
echo "codex $*" >> "$FAKE_LOG"
if [ -n "${FAKE_CODEX_SLEEP:-}" ]; then sleep "$FAKE_CODEX_SLEEP"; fi
exit "${FAKE_CODEX_EXIT:-0}"
`

const fakeHerdrEvents = `#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$1 $2" in
  "agent get")
    if [ -e "$FAKE_DIR/gone" ] || [ -e "$FAKE_DIR/gone-$3" ]; then echo '{"error":{"code":"agent_not_found"}}' >&2; exit 1; fi
    pane=$(cat "$FAKE_DIR/pane-$3" 2>/dev/null || cat "$FAKE_DIR/pane" 2>/dev/null || echo w1:p1)
    status=$(cat "$FAKE_DIR/status-$3" 2>/dev/null || echo "${FAKE_AGENT_STATUS:-working}")
    echo "{\"result\":{\"agent\":{\"pane_id\":\"$pane\",\"agent_status\":\"$status\"}}}" ;;
  "agent read") cat "$FAKE_DIR/screen" 2>/dev/null ;;
  "pane process-info")
    [ -e "$FAKE_DIR/shell_pid" ] || { echo '{"error":{"code":"pane_not_found"}}' >&2; exit 1; }
    echo "{\"result\":{\"process_info\":{\"pane_id\":\"$3\",\"shell_pid\":$(cat "$FAKE_DIR/shell_pid")}}}" ;;
  "agent wait")
    case "$4 $5" in
      "--until working")
        if [ "$FAKE_RESUME" = timeout ]; then echo '{"error":{"code":"timeout"}}' >&2; exit 1; fi
        echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
      "--until blocked") sleep 0.2; echo '{"error":{"code":"timeout"}}' >&2; exit 1 ;;
      *) echo '{"result":{"agent":{"agent_status":"'"${FAKE_WAIT:-done}"'"}}}' ;;
    esac ;;
esac
`

// fakeWrapper is a script running this test binary as the fake LANE_TEST_FAKE names.
func fakeWrapper(fake string) string {
	self, _ := os.Executable()
	return "#!/bin/sh\n" + laneFakeEnv + "=" + fake + " exec '" + self + "' \"$@\"\n"
}

// heavyMain is FAKE_HEAVY: lane-heavy's report from FAKE_LOAD, FAKE_LOAD5, FAKE_CORES, FAKE_BUDGET and FAKE_CPU*.
func heavyMain() int {
	number := func(key, fallback string) float64 {
		value := os.Getenv(key)
		if value == "" {
			value = fallback
		}
		var parsed float64
		fmt.Sscan(value, &parsed)
		return parsed
	}
	load := number("FAKE_LOAD", "0.5")
	load5 := load
	if os.Getenv("FAKE_LOAD5") != "" {
		load5 = number("FAKE_LOAD5", "0")
	}
	report := map[string]any{"max": 3, "slots": []any{}, "load": []any{load, load5, load},
		"cores": int(number("FAKE_CORES", "8")), "lane_budget": int(number("FAKE_BUDGET", "5"))}
	if os.Getenv("FAKE_CPU") != "" || os.Getenv("FAKE_CPU_NOTE") != "" {
		var busy any
		if os.Getenv("FAKE_CPU") != "" {
			busy = number("FAKE_CPU", "0")
		}
		report["cpu_busy_pct"], report["cpu_sample_s"], report["cpu_max_pct"] = busy, 1.0, 90.0
		report["load_rise_pct"] = number("FAKE_RISE", "10")
		if note := os.Getenv("FAKE_CPU_NOTE"); note != "" {
			report["cpu_note"] = note
		}
	}
	data, _ := json.Marshal(report)
	fmt.Println(string(data))
	return 0
}

var (
	standInOnce sync.Once
	standInPID  int
	standInPipe io.WriteCloser // held for the whole run: its close (a finalizer) would end the stand-in
)

// shellStandIn is the shell PID a fake Herdr's `pane process-info` names (tools/mux/tests/conftest.py's FAKE_SHELL_PID):
// one live process with no children for the whole run; it reads its stdin until this test binary ends. In a session of
// its own: with the terminal the tests run in, a listener would judge what is in that terminal's foreground.
func shellStandIn() int {
	standInOnce.Do(func() {
		command := exec.Command("cat")
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		standInPipe, _ = command.StdinPipe()
		if command.Start() == nil {
			standInPID = command.Process.Pid
		}
	})
	return standInPID
}

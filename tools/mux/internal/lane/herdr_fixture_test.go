package lane

// The fixture of tools/mux/tests/lane/test_lane_core.py's LaneTests: the fake herdr CLI (FAKE_HERDR_CLI, its calls in
// FAKE_LOG) and codex (FAKE_CODEX) on PATH, `lane` (this test binary) on Herdr, polling (no event bus).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

type herdrCLIFixture struct {
	t                       *testing.T
	base, bin, calls, state string
	laneBin                 string
	extra                   []string
}

func newHerdrCLIFixture(t *testing.T) *herdrCLIFixture {
	base := gokit.Home(t)
	f := &herdrCLIFixture{t: t, base: base, bin: base + "/bin", calls: base + "/calls.log", state: base + "/state"}
	os.MkdirAll(f.bin, 0o755)
	writeScript(t, f.bin+"/herdr", fakeHerdrCLI)
	writeScript(t, f.bin+"/codex", fakeCodex)
	f.laneBin = installLane(t, f.bin)
	return f
}

func (f *herdrCLIFixture) env(extra ...string) []string {
	base := []string{"MUX_BACKEND=herdr", "PATH=" + gokit.SystemPath(f.bin), "FAKE_LOG=" + f.calls, "XDG_STATE_HOME=" + f.state,
		"FAKE_WAIT=done", "CODEX_HOME=" + f.base + "/codex-home", "HERDR_SOCKET_PATH=" + f.base + "/no-herdr.sock",
		"HERDR_PANE_ID=w9:p9", fmt.Sprintf("FAKE_SHELL_PID=%d", shellStandIn()), fmt.Sprintf("FAKE_REX_OWNER=%d", os.Getpid()),
		testChildEnv + "=1"}
	return gokit.Env(f.t, append(append(base, f.extra...), extra...)...)
}

// lane runs `lane <args>` on Herdr (bounded by 30 s, as the Python's).
func (f *herdrCLIFixture) lane(args []string, extra ...string) laneRun {
	f.t.Helper()
	return runProgram(f.t, f.laneBin, args, f.env(extra...))
}

func (f *herdrCLIFixture) lines() []string {
	text := strings.TrimRight(fileText(f.calls), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func (f *herdrCLIFixture) log(lane string) string {
	return fileText(f.state + "/lane/" + lane + "/.meta/log")
}

// recordPath is where target's assignment record is ("" for none).
func (f *herdrCLIFixture) recordPath(target string) string {
	var found []string
	filepath.Walk(f.state+"/lane", func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == "assignment.json" {
			found = append(found, path)
		}
		return nil
	})
	sort.Strings(found)
	for _, path := range found {
		record := map[string]any{}
		json.Unmarshal([]byte(fileText(path)), &record)
		if record["target"] == target {
			return path
		}
	}
	return ""
}

func (f *herdrCLIFixture) record(target string) map[string]any {
	record := map[string]any{}
	if path := f.recordPath(target); path != "" {
		json.Unmarshal([]byte(fileText(path)), &record)
	}
	return record
}

// newTask is `send <lane> <text> --new-result --no-wait`: the result file the record names now; the calls log
// starts afresh after it.
func (f *herdrCLIFixture) newTask(lane, text string, extra ...string) string {
	f.t.Helper()
	if text == "" {
		text = "task"
	}
	if sent := f.lane([]string{"send", lane, text, "--no-wait", "--new-result"}, extra...); sent.code != 0 {
		f.t.Fatal(sent)
	}
	os.Remove(f.calls)
	return f.record(lane)["result_path"].(string)
}

func (f *herdrCLIFixture) waitPids() []string {
	var found []string
	filepath.Walk(f.state+"/lane", func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasPrefix(info.Name(), "wait-") && strings.HasSuffix(info.Name(), ".pid") {
			found = append(found, path)
		}
		return nil
	})
	sort.Strings(found)
	return found
}

// identityCalls are the herdr calls a send to a bare agent makes first, for its assignment record's key.
func identityCalls(agent string) []string {
	return []string{"herdr agent get " + agent, "herdr pane process-info --pane w1:p1"}
}

func waitFor15(condition func() bool) { waitUntil(15*time.Second, condition) }

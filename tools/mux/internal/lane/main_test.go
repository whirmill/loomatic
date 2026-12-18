package lane

// The test binary's modes: the Go fake rex and herdr (fakecli), and `lane` itself when run through a link named lane
// (LANE_TEST_CHILD=1; its backend from LANE_TEST_BACKEND, "" for none chosen), so a wait's command line names lane as
// an installed one does (WaitsOn); the lane runner as `lane-runner`.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/mux/internal/fakecli"
)

const (
	testChildEnv = "LANE_TEST_CHILD"
	backendEnv   = "LANE_TEST_BACKEND"
	// asyncProbeEnv makes the test binary print whether lane would refuse to run as `... &` (AsyncList).
	asyncProbeEnv = "LANE_TEST_ASYNC_PROBE"
	// spyEnv names the file a `lane` child logs its wait's wait_state and file_wait calls to (waitTrace).
	spyEnv = "LANE_TEST_SPY"
	// pausedWatchEnv names the flag a `lane watch` child writes once its outcome is staged, then sleeps 30 s.
	pausedWatchEnv = "LANE_TEST_PAUSED_WATCH"
)

func TestMain(m *testing.M) {
	fakecli.Dispatch()
	if os.Getenv(laneFakeEnv) == "agent" {
		os.Exit(fakeAgentMain(os.Args[1:]))
	}
	if os.Getenv(asyncProbeEnv) == "1" {
		fmt.Println(AsyncList())
		os.Exit(0)
	}
	if os.Getenv(testChildEnv) == "1" {
		if len(os.Args) > 1 && os.Args[1] == "--as="+RunnerEntry {
			os.Exit(RunnerMain(os.Args[2:]))
		}
		if spy := os.Getenv(spyEnv); spy != "" {
			began := time.Now()
			waitTrace = func(call string, until []string) {
				row := map[string]any{"call": call, "until": until, "t": time.Since(began).Seconds()}
				if until == nil {
					row["until"] = nil
				}
				data, _ := json.Marshal(row)
				appendLine(spy, string(data))
			}
		}
		if flag := os.Getenv(pausedWatchEnv); flag != "" {
			afterWatch = func() {
				os.WriteFile(flag, []byte("staged"), 0o644)
				time.Sleep(30 * time.Second)
			}
		}
		switch filepath.Base(os.Args[0]) {
		case "lane":
			os.Exit(Main(os.Args[1:], os.Getenv(backendEnv)))
		case "lane-runner":
			os.Exit(RunnerMain(os.Args[1:]))
		}
	}
	os.Exit(gokit.Main(m))
}

// installLane links lane (and lane-runner) in bin to this test binary.
func installLane(t testing.TB, bin string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lane", "lane-runner"} {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
	}
	return filepath.Join(bin, "lane")
}

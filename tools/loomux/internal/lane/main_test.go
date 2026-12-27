package lane

// The test binary's modes: the Go fake rex and herdr (fakecli), and `lane` itself when run through a link named lane
// (LANE_TEST_CHILD=1; its backend from LANE_TEST_BACKEND, "" for none chosen), so a wait's command line names lane as
// an installed one does (WaitsOn); the lane runner as `lane-runner`.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/dispatch"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakecli"
	"github.com/whirmill/loomatic/tools/loomux/internal/heavy"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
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
	// reserveProbeEnv names the file a `lane` child writes, per reserved result name, whether it held the records lock.
	reserveProbeEnv = "LANE_TEST_RESERVE_PROBE"
	// groupRaceEnv: run that many harnesses through runHarness and print the failures; groupProbeEnv: be one.
	groupRaceEnv  = "LANE_TEST_GROUP_RACE"
	groupProbeEnv = "LANE_TEST_GROUP_PROBE"
	// ttouRunEnv names a perl that runHarness runs as the harness, its exit printed (3: it inherited SIGTTOU
	// ignored; a Go probe cannot tell: its runtime installs its own SIGTTOU handler over an inherited SIG_IGN).
	ttouRunEnv = "LANE_TEST_TTOU_RUN"
	// streamSpawnEnv names the pid file the bare rex events writes: the stream is started, SIGTERM comes meanwhile.
	streamSpawnEnv = "LANE_TEST_STREAM_SPAWN"
)

func TestMain(m *testing.M) {
	fakecli.Dispatch()
	if mode := os.Getenv(probeEnv); mode != "" {
		os.Exit(noticeProbeMain(mode))
	}
	if lane := os.Getenv("LANE_TEST_CLAIM_EXIT"); lane != "" { // takes lane's claim, then exits without releasing it
		if claimed, _, _ := LaneClaim(lane); claimed {
			os.Exit(9)
		}
		os.Exit(8)
	}
	if fake, ok := forwardFakes[os.Getenv(laneFakeEnv)]; ok {
		os.Exit(fake(os.Args[1:]))
	}
	if fake, ok := admissionFakes[os.Getenv(laneFakeEnv)]; ok {
		os.Exit(fake(os.Args[1:]))
	}
	if os.Getenv(laneFakeEnv) == "flock-holder" {
		os.Exit(flockHolderMain())
	}
	if os.Getenv(laneFakeEnv) == "lock-holder" {
		os.Exit(lockHolderMain())
	}
	if os.Getenv(laneFakeEnv) == "record-writer" {
		os.Exit(recordWriterMain())
	}
	if os.Getenv(laneFakeEnv) == "usage-writer" {
		os.Exit(usageWriterMain())
	}
	if os.Getenv(laneFakeEnv) == "rex-route" {
		os.Exit(rexRouteMain())
	}
	if os.Getenv(laneFakeEnv) == "herdr-pids" {
		os.Exit(herdrPidsMain())
	}
	if os.Getenv(laneFakeEnv) == "in-rex-block" {
		os.Exit(inBlockMain())
	}
	if os.Getenv(laneFakeEnv) == "in-herdr-pane" {
		os.Exit(inPaneMain())
	}
	if os.Getenv(laneFakeEnv) == "herdr-server" {
		os.Exit(lockedHerdrServer(os.Args[1:]))
	}
	if os.Getenv(laneFakeEnv) == "heavy" {
		os.Exit(heavyMain())
	}
	if os.Getenv(laneFakeEnv) == "laneguard" {
		os.Exit(LaneguardMain())
	}
	if os.Getenv(laneFakeEnv) == "ssh-capture" {
		os.Exit(sshCaptureMain(os.Args[1:]))
	}
	if os.Getenv(laneFakeEnv) == "herdr-states" {
		os.Exit(herdrStatesMain(os.Args[1:]))
	}
	if os.Getenv(laneFakeEnv) == "herdr-json" {
		os.Exit(herdrJSONMain(os.Args[1:]))
	}
	if os.Getenv(laneFakeEnv) == "rex-recorder" {
		os.Exit(rexRecorderMain(os.Args[1:]))
	}
	if os.Getenv(laneFakeEnv) == "agent" {
		os.Exit(fakeAgentMain(os.Args[1:]))
	}
	if os.Getenv(groupProbeEnv) != "" { // a harness of the group race: it leads its own process group
		if syscall.Getpgrp() == syscall.Getpid() {
			os.Exit(0)
		}
		os.Exit(2)
	}
	if perl := os.Getenv(ttouRunEnv); perl != "" { // the runner's half: one harness, its exit printed
		fmt.Println(runHarness([]string{perl, "-e", "exit((($SIG{TTOU} || q()) eq q(IGNORE)) ? 3 : 0)"}))
		os.Exit(0)
	}
	if runs := os.Getenv(groupRaceEnv); runs != "" { // runs harnesses through runHarness, as the runner does
		var limit, failed int
		fmt.Sscan(runs, &limit)
		os.Setenv(groupProbeEnv, "1")
		for range limit {
			if runHarness([]string{os.Args[0]}) != 0 {
				failed++
			}
		}
		fmt.Printf("{\"fixed\": [%d, %d]}\n", limit, failed)
		os.Exit(0)
	}
	if os.Getenv(streamSpawnEnv) != "" { // a stop signal while the rex events stream spawns
		streamSpawnMain(os.Getenv(streamSpawnEnv))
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
		if probe := os.Getenv(reserveProbeEnv); probe != "" {
			reserving = func() { // whether this goroutine holds the records lock as it reserves a result name
				lockMu.Lock()
				locked := lockDepth > 0 && lockHolder == goroutineID()
				lockMu.Unlock()
				appendLine(probe, map[bool]string{true: "locked", false: "unlocked"}[locked])
			}
		}
		if flag := os.Getenv(pausedWatchEnv); flag != "" {
			afterWatch = func() {
				os.WriteFile(flag, []byte("staged"), 0o644)
				time.Sleep(30 * time.Second) // sleep fake: a watch paused after its staging, stopped by the test
			}
		}
		switch filepath.Base(os.Args[0]) {
		case "lane":
			if backend, chosen := os.LookupEnv(backendEnv); chosen {
				os.Exit(Main(os.Args[1:], backend))
			}
			// The launcher's choice, as cmd/loomux makes it (LOOMUX_BACKEND, a Herdr pane, a Rex terminal, the config).
			os.Exit(dispatch.Main("lane", os.Args[1:], dispatch.Deps{Lane: Main}))
		case "lane-runner":
			os.Exit(RunnerMain(os.Args[1:]))
		case "lane-heavy": // cmd/loomux's lane-heavy entry: the in-process live count from this engine
			os.Exit(heavy.Main(os.Args[1:], heavy.Deps{Live: HeavyLive}))
		}
	}
	if os.Getenv(shared.DetachedEnv) == "1" || slices.ContainsFunc(os.Args[1:], func(word string) bool {
		return !strings.HasPrefix(word, "-test.") // every lane command: `forwarded`, `subscribe`, ... (go test's are -test.x=y)
	}) {
		// a test let the engine start its own program, which here is every test again, each of which would too. A copy
		// meant to be lane is one by now (LANE_TEST_CHILD=1, run by lane's name), any other mode too.
		fmt.Fprintln(os.Stderr, "lane tests: a test started the test binary itself as a lane: nothing runs (by hand: -test.run=REGEX)")
		os.Exit(2)
	}
	if why := checkTestLayer(os.Getenv(testLayerEnv)); why != "" {
		fmt.Fprintln(os.Stderr, "lane tests:", why)
		os.Exit(2)
	}
	// The os layer's shard (#505), whatever the layer: inOSLayer checks it again for a test that sets it.
	list, err := osShards()
	if _, _, why := checkTestShard(os.Getenv(testShardEnv), list, err); why != "" {
		fmt.Fprintln(os.Stderr, "lane tests:", why)
		os.Exit(2)
	}
	os.Exit(gokit.Main(m))
}

// installLane links lane (and lane-runner, lane-heavy) in bin to this test binary.
func installLane(t testing.TB, bin string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lane", "lane-runner", "lane-heavy"} {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
	}
	return filepath.Join(bin, "lane")
}

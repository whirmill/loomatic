package lane

// The lane tests' two layers (#458 P3): LANE_TEST_LAYER=logic runs the in-process engine's tests (newEngine,
// eachBackend, eachBackendVirtual) that carry no real-time marker; LANE_TEST_LAYER=os runs the process-fixture tests
// (the fixtureConstructors, each gated as it starts) and the tests marked osTest or realTime; unset runs everything.
// A pure test (no engine, no fixture, no OS call of its own) carries no gate and runs in both. Any other value fails
// the package in TestMain (checkTestLayer). TestEveryTestReachingTheOSWithoutAFixtureSaysSo (layers_test.go) keeps
// the tests that reach an OS call outside a fixture marked, so that the logic layer starts no process of its own.
//
// CI runs the os layer in shards (#505): LANE_TEST_SHARD=i/n runs, of the os-layer tests, only those of shard i (each
// gated in inOSLayer by its top-level test's name: testdata/os_shards.txt, generated from measured timings by
// TestRebalanceTheOSShards, else a hash of the name), so that every os test runs in exactly one shard; the logic layer
// and the pure tests run in every shard. Unset runs every os test (the workstation gate).

import (
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// testLayerEnv chooses the layer a run of the package takes: logicLayer, osLayer, or unset for both.
const testLayerEnv = "LANE_TEST_LAYER"

const (
	logicLayer = "logic"
	osLayer    = "os"
)

// fixtureConstructors are the process fixtures: each gates its test into the os layer (inOSLayer) as it starts.
var fixtureConstructors = []string{"newLifecycle", "newForward", "newRexFixture", "newHerdrCLIFixture",
	"newPruneFixture", "newForwardedRex", "newForwardWriter", "newQuotaFixture"}

// checkTestLayer is why value cannot choose a layer ("" when it can): TestMain fails the package on it.
func checkTestLayer(value string) string {
	switch value {
	case "", logicLayer, osLayer:
		return ""
	}
	return fmt.Sprintf("%s=%q: want %q (the in-process engine's tests), %q (the process fixtures' and the tests "+
		"marked osTest or realTime) or unset (every test)", testLayerEnv, value, logicLayer, osLayer)
}

// osMarked are the tests (by name) gated into the os layer so far: an engine they start runs in the os layer.
var osMarked = struct {
	sync.Mutex
	names map[string]bool
}{names: map[string]bool{}}

// inOSLayer skips t unless this run takes the os layer (LANE_TEST_LAYER os or unset), and marks it (with its
// subtests) as of the os layer: an engine it starts runs there too. With LANE_TEST_SHARD it skips t too unless its
// top-level test is of that shard (shardOf). A marker (osTest, realTime) or a fixture constructor calls it before
// anything else.
func inOSLayer(t *testing.T) {
	t.Helper()
	layer := currentTestLayer(t)
	if layer == logicLayer {
		t.Skipf("%s=%s: an os-layer test (a process fixture, osTest or realTime)", testLayerEnv, layer)
	}
	if index, count := currentTestShard(t); count > 0 {
		if shard := shardOf(t.Name(), count); shard != index {
			t.Skipf("%s=%d/%d: an os-layer test of shard %d", testShardEnv, index, count, shard)
		}
	}
	osMarked.Lock()
	osMarked.names[t.Name()] = true
	osMarked.Unlock()
	t.Cleanup(func() {
		osMarked.Lock()
		delete(osMarked.names, t.Name())
		osMarked.Unlock()
	})
}

// inEngineLayer skips t, a test that starts the in-process engine, when this run takes the os layer and neither t nor
// a test above it is gated there (inOSLayer): the engine's own tests are the logic layer's.
func inEngineLayer(t *testing.T) {
	t.Helper()
	if layer := currentTestLayer(t); layer == osLayer && !osGated(t.Name()) {
		t.Skipf("%s=%s: a logic-layer test (the in-process engine, no osTest or realTime)", testLayerEnv, layer)
	}
}

// osGated is whether test or a test above it (its name up to a "/") is gated into the os layer.
func osGated(test string) bool {
	osMarked.Lock()
	defer osMarked.Unlock()
	for name := test; ; {
		if osMarked.names[name] {
			return true
		}
		cut := strings.LastIndex(name, "/")
		if cut < 0 {
			return false
		}
		name = name[:cut]
	}
}

// currentTestLayer is LANE_TEST_LAYER as a test reads it (a test may set it); an unknown value fails t.
func currentTestLayer(t *testing.T) string {
	t.Helper()
	layer := os.Getenv(testLayerEnv)
	if why := checkTestLayer(layer); why != "" {
		t.Fatal(why)
	}
	return layer
}

// layerOutcome is whether gate let a new subtest of t run, with LANE_TEST_LAYER set to layer ("ran" or "skipped"),
// and what an engine gate (inEngineLayer) after it did in that subtest ("" without one).
func layerOutcome(t *testing.T, layer string, gate func(*testing.T), engine bool) (string, string) {
	var outcome, engineOutcome string
	t.Run(layer, func(t *testing.T) {
		t.Setenv(testLayerEnv, layer)
		t.Setenv(testShardEnv, "") // the shard gate's own tests set it (shardOutcome)
		defer func() {
			outcome = map[bool]string{true: "skipped", false: "ran"}[t.Skipped()]
		}()
		if gate != nil {
			gate(t)
		}
		if engine {
			t.Run("engine", func(t *testing.T) {
				defer func() { engineOutcome = map[bool]string{true: "skipped", false: "ran"}[t.Skipped()] }()
				inEngineLayer(t)
			})
		}
	})
	return outcome, engineOutcome
}

func TestTheOSLayerGateRunsItsTestOnlyInTheOSLayerOrUnset(t *testing.T) {
	for layer, want := range map[string]string{"": "ran", osLayer: "ran", logicLayer: "skipped"} {
		if got, _ := layerOutcome(t, layer, inOSLayer, false); got != want {
			t.Errorf("%s=%q: an os-layer test %s, want %s", testLayerEnv, layer, got, want)
		}
	}
}

func TestTheEngineGateRunsAnUnmarkedEngineOnlyInTheLogicLayerOrUnset(t *testing.T) {
	for layer, want := range map[string]string{"": "ran", logicLayer: "ran", osLayer: "skipped"} {
		if _, got := layerOutcome(t, layer, nil, true); got != want {
			t.Errorf("%s=%q: an engine test %s, want %s", testLayerEnv, layer, got, want)
		}
	}
	for layer, want := range map[string]string{"": "ran", osLayer: "ran"} {
		if _, got := layerOutcome(t, layer, inOSLayer, true); got != want {
			t.Errorf("%s=%q: the engine of an os-layer test (its subtest) %s, want %s", testLayerEnv, layer, got, want)
		}
	}
	if osGated(t.Name() + "/" + osLayer) {
		t.Errorf("an os-layer subtest still gated after it ended")
	}
}

func TestEachMarkerGatesItsTestIntoTheOSLayer(t *testing.T) {
	markers := map[string]func(*testing.T){
		"osTest":   func(t *testing.T) { osTest(t, "the marker's own test") },
		"realTime": func(t *testing.T) { realTime(t, "the marker's own test") },
	}
	for name, marker := range markers {
		for layer, want := range map[string]string{"": "ran", osLayer: "ran", logicLayer: "skipped"} {
			if got, engine := layerOutcome(t, layer, marker, layer != logicLayer); got != want ||
				(layer != logicLayer && engine != "ran") {
				t.Errorf("%s=%q: a test marked %s %s (its engine %q), want %s (its engine run, outside the logic "+
					"layer)", testLayerEnv, layer, name, got, engine, want)
			}
		}
	}
}

func TestOnlyLogicOSOrUnsetChoosesALayer(t *testing.T) {
	for _, value := range []string{"", logicLayer, osLayer} {
		if why := checkTestLayer(value); why != "" {
			t.Errorf("%q refused: %s", value, why)
		}
	}
	for _, value := range []string{"OS", "logic ", "all", "both", "1"} {
		if why := checkTestLayer(value); !strings.Contains(why, testLayerEnv) || !strings.Contains(why, "logic") {
			t.Errorf("%q: %q, want a refusal naming %s and its values", value, why, testLayerEnv)
		}
	}
}

func TestAnUnknownLaneTestLayerFailsThePackage(t *testing.T) {
	osTest(t, "runs this test binary as a child with the unknown value")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^$")
	cmd.Env = gokit.Env(t, testLayerEnv+"=everything")
	out, err := cmd.CombinedOutput()
	exit, _ := err.(*exec.ExitError)
	if exit == nil || exit.ExitCode() != 2 || !strings.Contains(string(out), testLayerEnv+`="everything"`) {
		t.Errorf("%s=everything: %v\n%s\nwant exit 2 naming the value", testLayerEnv, err, out)
	}
}

// testShardEnv chooses the os layer's shard a run takes ("i/n", n the shard list's count), or unset for every os test.
const testShardEnv = "LANE_TEST_SHARD"

// osShardsFile is the os tests' shard list (a path from the package's directory, where go test runs it), written by
// TestRebalanceTheOSShards: a "shards <n>" line, then "<shard> <seconds> <test>" per os test.
const osShardsFile = "testdata/os_shards.txt"

// rebalanceEnv asks TestRebalanceTheOSShards for a new shard list of that many shards; timingsEnv names the output of
// an earlier `go test -v` or `go test -json` run of the os layer to take the timings from instead of running it.
const (
	rebalanceEnv = "LANE_TEST_SHARD_REBALANCE"
	timingsEnv   = "LANE_TEST_SHARD_TIMINGS"
)

// shardList is the os tests' assignment: count shards, each listed test (a top-level name) in its shard (1-based), with
// the seconds it took when measured.
type shardList struct {
	count   int
	shards  map[string]int
	seconds map[string]float64
}

// osShards is the checked-in shard list, read once.
var osShards = sync.OnceValues(func() (shardList, error) {
	data, err := os.ReadFile(osShardsFile)
	if err != nil {
		return shardList{}, err
	}
	return parseShardList(string(data))
})

// parseShardList reads a shard list: comments (#) and blank lines aside, its "shards <n>" line first, then one
// "<shard> <seconds> <test>" line per test, each test once, each shard between 1 and n.
func parseShardList(text string) (shardList, error) {
	list := shardList{shards: map[string]int{}, seconds: map[string]float64{}}
	for number, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if list.count == 0 {
			count, err := strconv.Atoi(strings.TrimPrefix(line, "shards "))
			if err != nil || count < 1 || line != "shards "+strconv.Itoa(count) {
				return shardList{}, fmt.Errorf("line %d: %q, want its first line \"shards <n>\" (n at least 1)", number+1, line)
			}
			list.count = count
			continue
		}
		if len(fields) != 3 {
			return shardList{}, fmt.Errorf("line %d: %q, want \"<shard> <seconds> <test>\"", number+1, line)
		}
		shard, err := strconv.Atoi(fields[0])
		if err != nil || fields[0] != strconv.Itoa(shard) || shard < 1 || shard > list.count {
			return shardList{}, fmt.Errorf("line %d: shard %q, want 1 to %d", number+1, fields[0], list.count)
		}
		seconds, err := strconv.ParseFloat(fields[1], 64)
		if err != nil || seconds < 0 || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
			return shardList{}, fmt.Errorf("line %d: seconds %q, want a finite number, at least 0", number+1, fields[1])
		}
		name := fields[2]
		if !strings.HasPrefix(name, "Test") || strings.Contains(name, "/") {
			return shardList{}, fmt.Errorf("line %d: %q is no top-level test", number+1, name)
		}
		if _, twice := list.shards[name]; twice {
			return shardList{}, fmt.Errorf("line %d: %s listed twice", number+1, name)
		}
		list.shards[name], list.seconds[name] = shard, seconds
	}
	if list.count == 0 {
		return shardList{}, fmt.Errorf("no \"shards <n>\" line")
	}
	return list, nil
}

// checkTestShard is the shard value chooses (count 0 when unset) and why it cannot choose one ("" when it can): i/n
// with n the shard list's count and i from 1 to n.
func checkTestShard(value string, list shardList, listErr error) (int, int, string) {
	if value == "" {
		return 0, 0, ""
	}
	index, count, err := 0, 0, error(nil)
	first, second, ok := strings.Cut(value, "/")
	if ok {
		if index, err = strconv.Atoi(first); err == nil {
			count, err = strconv.Atoi(second)
		}
	}
	switch {
	case !ok || err != nil || first != strconv.Itoa(index) || second != strconv.Itoa(count) || count < 1 ||
		index < 1 || index > count:
		return 0, 0, fmt.Sprintf("%s=%q: want i/n, i from 1 to n (the os layer's shard i of n), or unset (every os "+
			"test)", testShardEnv, value)
	case listErr != nil:
		return 0, 0, fmt.Sprintf("%s=%q: the shard list %s: %v", testShardEnv, value, osShardsFile, listErr)
	case count != list.count:
		return 0, 0, fmt.Sprintf("%s=%q: the shard list %s has %d shards (rebalance it with %s=%d, "+
			"TestRebalanceTheOSShards)", testShardEnv, value, osShardsFile, list.count, rebalanceEnv, count)
	}
	return index, count, ""
}

// currentTestShard is LANE_TEST_SHARD as a test reads it (index and count, count 0 when unset); a value that cannot
// choose a shard fails t.
func currentTestShard(t *testing.T) (int, int) {
	t.Helper()
	list, err := osShards()
	index, count, why := checkTestShard(os.Getenv(testShardEnv), list, err)
	if why != "" {
		t.Fatal(why)
	}
	return index, count
}

// shardOf is the shard (1 to count) of test, a test's or subtest's name, by its top-level test: the shard list's when
// it lists that test, else (a test the list does not know yet) the FNV-1a hash of its name modulo count.
func shardOf(test string, count int) int {
	top, _, _ := strings.Cut(test, "/")
	if list, err := osShards(); err == nil && list.count == count {
		if shard, ok := list.shards[top]; ok {
			return shard
		}
	}
	return hashShard(top, count)
}

// hashShard is the shard (1 to count) of a test the shard list does not know: the FNV-1a hash of its name modulo count.
func hashShard(top string, count int) int {
	hash := fnv.New32a()
	hash.Write([]byte(top))
	return int(hash.Sum32()%uint32(count)) + 1
}

// shardOutcome is whether inOSLayer let a new subtest of t run with LANE_TEST_SHARD set to shard ("ran" or "skipped").
func shardOutcome(t *testing.T, shard string) string {
	var outcome string
	t.Run("shard", func(t *testing.T) {
		t.Setenv(testLayerEnv, "")
		t.Setenv(testShardEnv, shard)
		defer func() { outcome = map[bool]string{true: "skipped", false: "ran"}[t.Skipped()] }()
		inOSLayer(t)
	})
	return outcome
}

func TestTheShardGateRunsAnOSTestInItsOwnShardOnly(t *testing.T) {
	list, err := osShards()
	if err != nil {
		t.Fatalf("%s: %v", osShardsFile, err)
	}
	own := shardOf(t.Name(), list.count)
	for index := 1; index <= list.count; index++ {
		want := map[bool]string{true: "ran", false: "skipped"}[index == own]
		if got := shardOutcome(t, fmt.Sprintf("%d/%d", index, list.count)); got != want {
			t.Errorf("%s=%d/%d: an os-layer test of shard %d %s, want %s", testShardEnv, index, list.count, own, got, want)
		}
	}
	if got := shardOutcome(t, ""); got != "ran" {
		t.Errorf("%s unset: an os-layer test %s, want ran (every os test)", testShardEnv, got)
	}
}

func TestEveryOSTestRunsInExactlyOneShard(t *testing.T) {
	list, err := osShards()
	if err != nil {
		t.Fatalf("%s: %v", osShardsFile, err)
	}
	g := readTestCallGraph(t, ".")
	var osTests []string
	for _, test := range g.tests {
		if g.layerOf(test) == osLayer {
			osTests = append(osTests, test)
		}
	}
	if len(osTests) < 100 {
		t.Fatalf("the census finds %d os tests: too few, the scan is broken", len(osTests))
	}
	// A test the list does not know yet (a new one) runs in one shard too, by its name's hash, the same every time.
	unknown := "TestANewOSTestTheShardListDoesNotKnowYet"
	if _, listed := list.shards[unknown]; listed {
		t.Fatalf("%s is listed", unknown)
	}
	// The gate takes a listed test's shard from the list, not from the hash: each listed test in its listed shard, and
	// the list differing from the hash for some test (else the lookup could be gone unnoticed).
	differs := 0
	for test, listed := range list.shards {
		if got := shardOf(test, list.count); got != listed {
			t.Errorf("%s: shard %d, the list's %d", test, got, listed)
		}
		if hashShard(test, list.count) != listed {
			differs++
		}
	}
	if differs == 0 {
		t.Errorf("every listed test is in its hash's shard: the list's own assignment is not proven")
	}
	unlisted := 0
	for _, test := range append(osTests, unknown) {
		if _, listed := list.shards[test]; !listed {
			unlisted++
		}
		// The shards whose value inOSLayer's gate runs test in, as it decides: each value i/n it accepts, the test's
		// shard (shardOf) equal to i.
		var shards []int
		for index := 1; index <= list.count; index++ {
			value := fmt.Sprintf("%d/%d", index, list.count)
			got, count, why := checkTestShard(value, list, nil)
			if why != "" || got != index || count != list.count {
				t.Fatalf("%s=%s refused: %s", testShardEnv, value, why)
			}
			if shardOf(test, count) == got {
				shards = append(shards, index)
			}
		}
		if len(shards) != 1 {
			t.Errorf("%s runs in shards %v of %d, want exactly one", test, shards, list.count)
		}
		for _, name := range []string{test + "/a subtest", test + "/a subtest/deeper"} {
			if shardOf(name, list.count) != shardOf(test, list.count) {
				t.Errorf("%s: its subtest %s takes another shard", test, name)
			}
		}
	}
	t.Logf("%d os tests in %d shards, %d not in %s (by name hash)", len(osTests), list.count, unlisted-1, osShardsFile)
}

func TestTheShardListAndValueRefuseWhatChoosesNoShard(t *testing.T) {
	list, err := parseShardList("# a list\nshards 3\n1 2.5 TestA\n3 0 TestB\n")
	if err != nil || list.count != 3 || list.shards["TestA"] != 1 || list.shards["TestB"] != 3 || list.seconds["TestA"] != 2.5 {
		t.Fatalf("a valid list: %+v, %v", list, err)
	}
	for _, text := range []string{"", "1 1 TestA\n", "shards 0\n", "shards x\n", "shards 3 \n", "shards 2\n3 1 TestA\n",
		"shards 2\n0 1 TestA\n", "shards 2\n1 1 TestA\n2 1 TestA\n", "shards 2\n1 -1 TestA\n", "shards 2\n1 1 TestA/x\n",
		"shards 2\n1 1 Example\n", "shards 2\n1 1\n", "shards 2\n01 1 TestA\n", "shards 2\n+1 1 TestA\n",
		"shards 2\n1 NaN TestA\n", "shards 2\n1 Inf TestA\n", "shards 2\n1 +Inf TestA\n", "shards 03\n"} {
		if _, err := parseShardList(text); err == nil {
			t.Errorf("%q: accepted", text)
		}
	}
	for value, want := range map[string][2]int{"": {0, 0}, "1/3": {1, 3}, "3/3": {3, 3}} {
		if index, count, why := checkTestShard(value, list, nil); why != "" || index != want[0] || count != want[1] {
			t.Errorf("%q: %d/%d, %q", value, index, count, why)
		}
	}
	for _, value := range []string{"0/3", "4/3", "1/2", "1/4", "1", "1/", "/3", "a/3", "1/3/1", " 1/3", "01/3", "-1/3"} {
		if _, _, why := checkTestShard(value, list, nil); !strings.Contains(why, testShardEnv) {
			t.Errorf("%q: %q, want a refusal naming %s", value, why, testShardEnv)
		}
	}
	if _, _, why := checkTestShard("1/3", shardList{}, fmt.Errorf("missing")); !strings.Contains(why, osShardsFile) {
		t.Errorf("an unreadable list: %q", why)
	}
}

// timingLine is a top-level test's result line in go test -v output (in -json output, inside an Output field).
var timingLine = regexp.MustCompile(`--- (?:PASS|FAIL|SKIP): (Test[^\s/"\\]*) \(([0-9.]+)s\)`)

// testTimings is each top-level test's seconds in go test -v or -json output (the last when listed twice).
func testTimings(output string) map[string]float64 {
	found := map[string]float64{}
	for _, match := range timingLine.FindAllStringSubmatch(output, -1) {
		if seconds, err := strconv.ParseFloat(match[2], 64); err == nil {
			found[match[1]] = seconds
		}
	}
	return found
}

// timingsCoverage is why timings cannot rebalance osTests ("" when they can): none at all, or timings for fewer than
// half of them (the output of another package, a filtered run or a truncated file).
func timingsCoverage(timings map[string]float64, osTests []string) string {
	matched := 0
	for _, test := range osTests {
		if _, ok := timings[test]; ok {
			matched++
		}
	}
	if len(timings) == 0 || 2*matched < len(osTests) {
		return fmt.Sprintf("timings for %d of the %d os tests (%d tests timed in all): want at least half", matched,
			len(osTests), len(timings))
	}
	return ""
}

// balanceShards assigns tests to count shards greedily: the longest first (by name when equal), each to the shard
// with the least seconds so far (the lowest when equal).
func balanceShards(seconds map[string]float64, count int) shardList {
	list := shardList{count: count, shards: map[string]int{}, seconds: seconds}
	names := slices.Sorted(maps.Keys(seconds))
	sort.SliceStable(names, func(a, b int) bool { return seconds[names[a]] > seconds[names[b]] })
	totals := make([]float64, count)
	for _, name := range names {
		least := 0
		for shard := range totals {
			if totals[shard] < totals[least] {
				least = shard
			}
		}
		totals[least] += seconds[name]
		list.shards[name] = least + 1
	}
	return list
}

// format is the list as osShardsFile holds it, its tests by name.
func (list shardList) format() string {
	var b strings.Builder
	b.WriteString("# The lane package's os-layer tests by CI shard (LANE_TEST_SHARD=i/n, #505): \"<shard> <seconds> " +
		"<test>\",\n# the seconds measured on the os layer. Generated, do not edit: rebalance with\n#   " +
		rebalanceEnv + "=<n> lane-heavy go test -count=1 -timeout 60m -run '^TestRebalanceTheOSShards$' " +
		"./tools/loomux/internal/lane\n# (testlayer_test.go). A test not listed here runs in the shard its name's " +
		"hash gives.\n")
	fmt.Fprintf(&b, "shards %d\n", list.count)
	for _, name := range slices.Sorted(maps.Keys(list.shards)) {
		fmt.Fprintf(&b, "%d %.2f %s\n", list.shards[name], list.seconds[name], name)
	}
	return b.String()
}

func TestTheShardBalanceIsGreedyDeterministicAndReadBack(t *testing.T) {
	output := "=== RUN   TestA\n--- PASS: TestA (5.00s)\n    --- PASS: TestA/sub (4.00s)\n" +
		`{"Action":"output","Test":"TestB","Output":"--- FAIL: TestB (4.00s)\n"}` + "\n" +
		"partial--- SKIP: TestC (3.00s)\n--- PASS: TestD (2.50s)\n--- PASS: TestE (2.50s)\nok\n"
	timings := testTimings(output)
	if want := map[string]float64{"TestA": 5, "TestB": 4, "TestC": 3, "TestD": 2.5, "TestE": 2.5}; !maps.Equal(timings, want) {
		t.Fatalf("timings %v, want %v", timings, want)
	}
	list := balanceShards(timings, 2)
	// A (5) -> 1 [5 0]; B (4) -> 2 [5 4]; C (3) -> 2 [5 7]; D (2.5, before E by name) -> 1 [7.5 7]; E (2.5) -> 2.
	if want := map[string]int{"TestA": 1, "TestB": 2, "TestC": 2, "TestD": 1, "TestE": 2}; !maps.Equal(list.shards, want) {
		t.Errorf("shards %v, want %v", list.shards, want)
	}
	back, err := parseShardList(list.format())
	if err != nil || !maps.Equal(back.shards, list.shards) || back.count != 2 {
		t.Errorf("read back: %+v, %v", back, err)
	}
	if again := balanceShards(timings, 2); !maps.Equal(again.shards, list.shards) {
		t.Errorf("a second balance differs: %v", again.shards)
	}
}

// TestRebalanceTheOSShards writes osShardsFile from measured timings, only when asked (LANE_TEST_SHARD_REBALANCE=<n>):
// it runs this package's os layer as a child (or reads LANE_TEST_SHARD_TIMINGS, an earlier run's go test -v or -json
// output) and assigns every os test the census finds (TestEveryOSTestRunsInExactlyOneShard's) to n shards, the longest
// first. One command, from the repository: LANE_TEST_SHARD_REBALANCE=3 lane-heavy go test -count=1 -timeout 60m -run
// '^TestRebalanceTheOSShards$' ./tools/loomux/internal/lane
func TestRebalanceTheOSShards(t *testing.T) {
	osTest(t, "runs this package's os layer as a child to time its tests")
	value := os.Getenv(rebalanceEnv)
	if value == "" {
		t.Skipf("set %s=<n> to rebalance %s", rebalanceEnv, osShardsFile)
	}
	count, err := strconv.Atoi(value)
	if err != nil || count < 1 {
		t.Fatalf("%s=%q: want a shard count", rebalanceEnv, value)
	}
	var output []byte
	if file := os.Getenv(timingsEnv); file != "" {
		if output, err = os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	} else {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "-test.v", "-test.count=1", "-test.timeout=45m",
			"-test.skip=^TestRebalanceTheOSShards$")
		cmd.Env = gokit.Env(t, testLayerEnv+"="+osLayer, testShardEnv+"=", rebalanceEnv+"=", timingsEnv+"=")
		if output, err = cmd.CombinedOutput(); err != nil {
			tail := output[max(0, len(output)-4000):]
			t.Fatalf("the os layer failed (%v), no rebalance:\n%s", err, tail)
		}
	}
	timings := testTimings(string(output))
	g := readTestCallGraph(t, ".")
	seconds := map[string]float64{}
	for _, test := range g.tests {
		if g.layerOf(test) == osLayer {
			seconds[test] = timings[test]
		}
	}
	if why := timingsCoverage(timings, slices.Collect(maps.Keys(seconds))); why != "" {
		t.Fatalf("no rebalance: %s", why)
	}
	list := balanceShards(seconds, count)
	if err := os.MkdirAll(filepath.Dir(osShardsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(osShardsFile, []byte(list.format()), 0o644); err != nil {
		t.Fatal(err)
	}
	totals := make([]float64, count)
	for name, shard := range list.shards {
		totals[shard-1] += seconds[name]
	}
	t.Logf("%s: %d os tests in %d shards, seconds per shard %.1f", osShardsFile, len(list.shards), count, totals)
}

func TestARebalanceRefusesTimingsThatCoverTooFewOSTests(t *testing.T) {
	osTests := []string{"TestA", "TestB", "TestC", "TestD"}
	for _, check := range []struct {
		name    string
		timings map[string]float64
		refused bool
	}{
		{"none", map[string]float64{}, true},
		{"another package's", map[string]float64{"TestX": 1, "TestY": 2}, true},
		{"one of four", map[string]float64{"TestA": 1, "TestX": 2}, true},
		{"half", map[string]float64{"TestA": 1, "TestB": 0}, false},
		{"all", map[string]float64{"TestA": 1, "TestB": 2, "TestC": 3, "TestD": 4}, false},
	} {
		if why := timingsCoverage(check.timings, osTests); (why != "") != check.refused {
			t.Errorf("%s: %q, want refused %v", check.name, why, check.refused)
		}
	}
}

func TestAnUnusableLaneTestShardFailsThePackage(t *testing.T) {
	osTest(t, "runs this test binary as a child with each unusable value")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct{ layer, shard string }{{"", "bad"}, {"", "1/4"}, {logicLayer, "bad"}} {
		cmd := exec.Command(self, "-test.run=^$")
		cmd.Env = gokit.Env(t, testLayerEnv+"="+check.layer, testShardEnv+"="+check.shard)
		out, err := cmd.CombinedOutput()
		exit, _ := err.(*exec.ExitError)
		if exit == nil || exit.ExitCode() != 2 || !strings.Contains(string(out), testShardEnv+"="+strconv.Quote(check.shard)) {
			t.Errorf("%s=%q %s=%q: %v\n%s\nwant exit 2 naming the value", testLayerEnv, check.layer, testShardEnv,
				check.shard, err, out)
		}
	}
}

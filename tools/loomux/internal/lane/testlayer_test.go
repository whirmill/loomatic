package lane

// The lane tests' two layers (#458 P3): LANE_TEST_LAYER=logic runs the in-process engine's tests (newEngine,
// eachBackend, eachBackendVirtual) that carry no real-time marker; LANE_TEST_LAYER=os runs the process-fixture tests
// (the fixtureConstructors, each gated as it starts) and the tests marked osTest or realTime; unset runs everything.
// A pure test (no engine, no fixture, no OS call of its own) carries no gate and runs in both. Any other value fails
// the package in TestMain (checkTestLayer). TestEveryTestReachingTheOSWithoutAFixtureSaysSo (layers_test.go) keeps
// the tests that reach an OS call outside a fixture marked, so that the logic layer starts no process of its own.

import (
	"fmt"
	"os"
	"os/exec"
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
// subtests) as of the os layer: an engine it starts runs there too. A marker (osTest, realTime) or a fixture
// constructor calls it before anything else.
func inOSLayer(t *testing.T) {
	t.Helper()
	layer := currentTestLayer(t)
	if layer == logicLayer {
		t.Skipf("%s=%s: an os-layer test (a process fixture, osTest or realTime)", testLayerEnv, layer)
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

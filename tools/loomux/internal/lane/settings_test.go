package lane

// tools/mux/tests/tools/test_lane_settings.py and test_lane_engine.py's NeutralEnvNameTests: the lane tools read only
// the documented LANE_* settings; every other bound is a constant only the test kit's seam changes.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

var (
	documentedSettings = []string{"LANE_MAX_DEPTH", "LANE_CALL_S", "LANE_IDLE_GRACE_S", "LANE_PRUNE_DAYS",
		"LANE_QUOTA_HOURS", "LANE_FORWARD_TIMEOUT_S", "LANE_ASYNC_OK", "LANE_FILE_BACKSTOP_S", "LANE_JOB_NOTICE_S",
		"LANE_GUARD_SETTLE_S"}
	heavySettings   = []string{"LANE_HEAVY_DIR", "LANE_HEAVY_MAX", "LANE_HEAVY_LANE_BUDGET"}
	exportedNames   = []string{"LANE_HEAVY_SLOT", "LANE_HEAVY_THREADS"}
	settingName     = regexp.MustCompile(`^LANE_[A-Z0-9_]*[A-Z0-9]$`)
	suffixReaders   = map[string]string{"LaneEnv": "LANE_", "LaneEnvFloat": "LANE_", "read": "LANE_", "heavyEnv": "LANE_HEAVY_", "envNumber": "LANE_HEAVY_"}
	heavyPrefixName = "envPrefix"
)

// laneLocators are the LANE_* variables that locate a multiplexer CLI (shared.Seams).
func laneLocators() map[string]bool {
	found := map[string]bool{}
	for _, backends := range shared.Seams {
		for _, seam := range backends {
			for _, name := range seam.CLIEnv {
				if strings.HasPrefix(name, "LANE_") {
					found[name] = true
				}
			}
		}
	}
	return found
}

// namesRead are the LANE_* names one Go source file reads: a whole-string constant that is such a name, a suffix one
// of the suffix readers takes, or a suffix added to lane-heavy's prefix.
func namesRead(t *testing.T, path string) map[string]bool {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, consumed := map[string]bool{}, map[*ast.BasicLit]bool{}
	text := func(literal *ast.BasicLit) (string, bool) {
		if literal == nil || literal.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(literal.Value)
		return value, err == nil
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			name := ""
			switch function := node.Fun.(type) {
			case *ast.Ident:
				name = function.Name
			case *ast.SelectorExpr:
				name = function.Sel.Name
			}
			if prefix, ok := suffixReaders[name]; ok && len(node.Args) > 0 {
				literal, _ := node.Args[0].(*ast.BasicLit)
				if value, ok := text(literal); ok {
					found[prefix+value], consumed[literal] = true, true
				}
			}
		case *ast.BinaryExpr:
			if left, ok := node.X.(*ast.Ident); ok && node.Op == token.ADD && left.Name == heavyPrefixName {
				literal, _ := node.Y.(*ast.BasicLit)
				if value, ok := text(literal); ok {
					found["LANE_HEAVY_"+value], consumed[literal] = true, true
				}
			}
		}
		return true
	})
	ast.Inspect(file, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && !consumed[literal] {
			if value, ok := text(literal); ok && settingName.MatchString(value) {
				found[value] = true
			}
		}
		return true
	})
	return found
}

func TestLaneReadsOnlyTheDocumentedSettings(t *testing.T) {
	if len(documentedSettings) != 10 || len(heavySettings) != 3 {
		t.Fatal("ten LANE_* and three LANE_HEAVY_* settings")
	}
	root := filepath.Dir(gokit.RepoPath(t, "tools/loomux/internal/lane/cli.go"))
	internal := filepath.Dir(root)
	read := map[string][]string{}
	filepath.WalkDir(internal, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.Contains(path, string(filepath.Separator)+"fakecli"+string(filepath.Separator)) ||
			strings.Contains(path, string(filepath.Separator)+"fakes"+string(filepath.Separator)) {
			return nil
		}
		for name := range namesRead(t, path) {
			read[name] = append(read[name], strings.TrimPrefix(path, internal+"/"))
		}
		return nil
	})
	allowed := map[string]bool{}
	for _, group := range [][]string{documentedSettings, heavySettings, exportedNames} {
		for _, name := range group {
			allowed[name] = true
		}
	}
	locators := laneLocators()
	for name := range locators {
		allowed[name] = true
	}
	for name, where := range read {
		if !allowed[name] {
			t.Errorf("%s is read (%v) but is no documented setting", name, where)
		}
	}
	var unread []string
	for name := range allowed {
		if _, ok := read[name]; !ok {
			unread = append(unread, name)
		}
	}
	sort.Strings(unread)
	if len(unread) > 0 {
		t.Errorf("allowed but no longer read: %v", unread)
	}
	if len(locators) != 1 || !locators["LANE_REX"] {
		t.Errorf("locators %v", locators)
	}
}

func TestEachSettingIsDocumentedAndNamedInLaneHelp(t *testing.T) {
	docs, err := os.ReadFile(gokit.RepoPath(t, "docs/orchestration.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(append([]string{}, documentedSettings...), heavySettings...) {
		if !strings.Contains(string(docs), "`"+name+"`") {
			t.Errorf("%s is not in docs/orchestration.md", name)
		}
		if !strings.Contains(Topics["state"], name) {
			t.Errorf("%s is not in lane help state", name)
		}
	}
}

// probeConfig is loadConfig in env (the variables named only).
func probeConfig(t *testing.T, env map[string]string) {
	t.Helper()
	for _, key := range []string{gokitConstants, gokit.TestHome, "LANE_JOB_MIN_S", "LANE_IDLE_GRACE_S"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	for key, value := range env {
		t.Setenv(key, value)
	}
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
}

const gokitConstants = "LOOMATIC_TEST_CONSTANTS"

func seamOf(t *testing.T, overrides map[string]any) map[string]string {
	t.Helper()
	environ, err := gokit.Constants(nil, overrides)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		out[key] = value
	}
	return out
}

func TestAModuleConstantIgnoresItsFormerSettingAndFollowsOnlyTheTestKitsSeam(t *testing.T) {
	marker := os.Getenv(gokit.TestHome)
	probeConfig(t, nil)
	if JobMinS != 30 {
		t.Errorf("default %v", JobMinS)
	}
	probeConfig(t, map[string]string{"LANE_JOB_MIN_S": "7"})
	if JobMinS != 30 {
		t.Errorf("no longer a setting: %v", JobMinS)
	}
	seam := seamOf(t, map[string]any{"mux_lane.config.JOB_MIN_S": 7})
	seam[gokit.TestHome] = marker
	probeConfig(t, seam)
	if JobMinS != 7 {
		t.Errorf("the seam: %v", JobMinS)
	}
	probeConfig(t, map[string]string{gokitConstants: seam[gokitConstants]})
	if JobMinS != 30 {
		t.Errorf("without the test kit's marker: %v", JobMinS)
	}
	probeConfig(t, map[string]string{"LANE_IDLE_GRACE_S": "7"})
	if IdleGraceS != 7 {
		t.Errorf("a setting is still read: %v", IdleGraceS)
	}
}

func TestTheSeamHasTheTestKitsNames(t *testing.T) {
	if shared.TestConstants != gokitConstants || shared.TestMarker != gokit.TestHome || os.Getenv(gokit.TestHome) == "" {
		t.Errorf("%s %s", shared.TestConstants, shared.TestMarker)
	}
}

func TestTheRunnerReadsTheSeamByHand(t *testing.T) {
	seam := seamOf(t, map[string]any{"mux_rex.lane_runner.START_READY_S": 0.5})
	t.Setenv(gokitConstants, seam[gokitConstants])
	if got := startReadyS(); got != 0.5 {
		t.Errorf("with the seam: %v", got)
	}
	marker := os.Getenv(gokit.TestHome)
	os.Unsetenv(gokit.TestHome)
	t.Cleanup(func() { os.Setenv(gokit.TestHome, marker) })
	if got := startReadyS(); got != 30 {
		t.Errorf("without the marker: %v", got)
	}
	os.Setenv(gokit.TestHome, marker)
	t.Setenv(gokitConstants, "")
	t.Setenv("LANE_START_READY_S", "0.5")
	if got := startReadyS(); got != 30 {
		t.Errorf("no setting: %v", got)
	}
}

func TestConfigConstantsReadTheNeutralNameFirst(t *testing.T) {
	t.Setenv("LANE_IDLE_GRACE_S", "7")
	t.Setenv("LANE_PRUNE_DAYS", "7")
	if err := loadConfig(); err != nil || IdleGraceS != 7 || PruneDays != 7 {
		t.Errorf("%v %v %v", err, IdleGraceS, PruneDays)
	}
}

func TestConfigConstantsIgnoreTheirFormerSettingAndFollowTheTestSeam(t *testing.T) {
	for _, test := range []struct {
		name  string
		value *float64
		want  float64
	}{{"WATCH_POLL_S", &WatchPollS, 5}, {"LOCK_TIMEOUT_S", &LockTimeoutS, 10}, {"CODEX_QUEUE_TIMEOUT_S", &CodexQueueTimeoutS, 30}} {
		t.Setenv("LANE_"+test.name, "7")
		if err := loadConfig(); err != nil || *test.value != test.want {
			t.Errorf("%s: %v %v", test.name, err, *test.value)
		}
		seam := seamOf(t, map[string]any{"mux_lane.config." + test.name: 7})
		t.Setenv(gokitConstants, seam[gokitConstants])
		if err := loadConfig(); err != nil || *test.value != 7 {
			t.Errorf("%s with the seam: %v %v", test.name, err, *test.value)
		}
		t.Setenv(gokitConstants, "")
	}
}

// The unconfirmed send's resume guard (#523): 20 s, a module constant that only the test kit's RESUME_S shortens,
// never a setting; ResumeHold holds an unconfirmed submission that long.
func TestTheResumeGuardIs20sByDefaultAndOnlyTheTestSeamShortensIt(t *testing.T) {
	t.Cleanup(func() { loadConfig() }) // after the environment is restored (cleanups run last first)
	unconfirmed := jsonvalue.NewObject("assigned", true, "submitted", "unconfirmed")
	now := time.Unix(1_000_000, 0)
	held := func() time.Duration {
		until := ResumeHold(unconfirmed, now)
		if until == nil {
			t.Fatal("no resume guard for an unconfirmed submission")
		}
		return until.Sub(now)
	}
	t.Setenv(gokitConstants, "")
	t.Setenv("LANE_RESUME_S", "7")
	if err := loadConfig(); err != nil || ResumeMS != 20_000 || held() != 20*time.Second {
		t.Errorf("default: %v %v %v", err, ResumeMS, held())
	}
	seam := seamOf(t, map[string]any{"mux_lane.config.RESUME_S": 0.5})
	t.Setenv(gokitConstants, seam[gokitConstants])
	if err := loadConfig(); err != nil || ResumeMS != 500 || held() != 500*time.Millisecond {
		t.Errorf("with the seam: %v %v %v", err, ResumeMS, held())
	}
	// rounded to the millisecond, never truncated: 1.005 s is 1004.9999999999999 ms as a float
	for seconds, want := range map[float64]int{0.29: 290, 1.005: 1005} {
		seam = seamOf(t, map[string]any{"mux_lane.config.RESUME_S": seconds})
		t.Setenv(gokitConstants, seam[gokitConstants])
		if err := loadConfig(); err != nil || ResumeMS != want {
			t.Errorf("%v s: %v %v, want %v", seconds, err, ResumeMS, want)
		}
	}
}

func TestTheCallBoundIsOneSettingUnderTwoNames(t *testing.T) {
	for _, test := range []struct {
		lane, mux string
		want      float64
	}{{"3", "", 3}, {"", "3", 3}, {"1", "2", 1}, {"", "2", 2}, {"", "", 60}} {
		os.Unsetenv("LANE_CALL_S")
		os.Unsetenv("LOOMUX_CALL_S")
		if test.lane != "" {
			t.Setenv("LANE_CALL_S", test.lane)
		}
		if test.mux != "" {
			t.Setenv("LOOMUX_CALL_S", test.mux)
		}
		if err := loadConfig(); err != nil || CallS != test.want {
			t.Errorf("%+v: %v %v", test, err, CallS)
		}
		os.Unsetenv("LANE_CALL_S")
		os.Unsetenv("LOOMUX_CALL_S")
	}
}

func TestRuntimeReadersTakeTheNeutralNameFirst(t *testing.T) {
	osTest(t, "it starts a real child process (asyncChild)")
	t.Setenv("LANE_LOCK_TIMEOUT_S", "7")
	if got := lockTimeout(); got != 10 {
		t.Errorf("the former setting is ignored: %v", got)
	}
	seam := seamOf(t, map[string]any{"mux_lane.config.LOCK_TIMEOUT_S": 7})
	t.Setenv(gokitConstants, seam[gokitConstants])
	if got := lockTimeout(); got != 7 {
		t.Errorf("the seam: %v", got)
	}
	// `... &` in a non-interactive shell starts the command with SIGINT and SIGQUIT ignored: a child of this test
	// started so (the same seam shared.AsyncList reads) answers whether lane would refuse.
	for _, test := range []struct {
		value   string
		refused bool
	}{{"", true}, {"1", false}, {"0", true}} {
		t.Setenv("LANE_ASYNC_OK", test.value)
		if got := asyncChild(t); got != test.refused {
			t.Errorf("LANE_ASYNC_OK=%q: refused %v", test.value, got)
		}
	}
}

func TestAWedgedHerdrIsBoundedByEachCallName(t *testing.T) {
	osTest(t, "a herdr script it writes runs as real sleep children, bounded by each call timeout")
	slow := t.TempDir()
	writeScript(t, filepath.Join(slow, "herdr"), "#!/bin/sh\nexec sleep 20\n")
	t.Setenv("PATH", slow+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, env := range []map[string]string{{"LANE_CALL_S": "0.5"}, {"LOOMUX_CALL_S": "0.5"},
		{"LANE_CALL_S": "0.5", "LOOMUX_CALL_S": "60"}} {
		os.Unsetenv("LANE_CALL_S")
		os.Unsetenv("LOOMUX_CALL_S")
		for key, value := range env {
			t.Setenv(key, value)
		}
		resetCtx()
		if err := loadConfig(); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		_, code := herdrState("agent", "get", "x")
		if code != "herdr_unresponsive" || time.Since(started) > 10*time.Second {
			t.Errorf("%v: %q after %v", env, code, time.Since(started))
		}
	}
}

func TestLaneHelpNamesTheNeutralSettings(t *testing.T) {
	shown := ToolWords(Topics["state"])
	if !strings.Contains(shown, "plus LANE_CALL_S, default") || !strings.Contains(shown, "read as LANE_<X>, its one name") {
		t.Error(shown)
	}
}

func TestLaneToolWordsUsesLaneHeavyInBriefsAndHelp(t *testing.T) {
	if !strings.Contains(ToolWords(StandingRules), "as `lane-heavy <command>`") ||
		!strings.Contains(ToolWords(CommandHelp["start"]), "lane-heavy") {
		t.Error("lane-heavy")
	}
}

// asyncChild is whether lane, started as `... &` starts it (SIGINT and SIGQUIT ignored), refuses (shared.AsyncList).
func asyncChild(t *testing.T) bool {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("/bin/sh", "-c", `trap '' INT QUIT; exec "$0"`, self)
	command.Env = append(os.Environ(), asyncProbeEnv+"=1")
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out)) == "true"
}

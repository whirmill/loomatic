package shared

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// LanePrefix starts every lane setting (LANE_<X>); an empty value counts as unset.
const LanePrefix = "LANE_"

// CallSNames are the bound of one multiplexer call: the first set wins.
var CallSNames = []string{"LANE_CALL_S", "LOOMUX_CALL_S"}

// FirstEnv is the value of the first of names set to a non-empty value, else fallback.
func FirstEnv(names []string, fallback string, env Env) string {
	for _, name := range names {
		if value := env.Get(name); value != "" {
			return value
		}
	}
	return fallback
}

// LaneEnv is LANE_<suffix>, else fallback.
func LaneEnv(suffix, fallback string, env Env) string {
	return FirstEnv([]string{LanePrefix + suffix}, fallback, env)
}

// LaneEnvFloat is LaneEnv as a number (a value that is not one is an error, as float() raises).
func LaneEnvFloat(suffix string, fallback float64) (float64, error) {
	raw := LaneEnv(suffix, "", nil)
	if raw == "" {
		return fallback, nil
	}
	return PyFloat(raw)
}

// PyFloat is Python's float() of a string: surrounding whitespace, inf, nan and underscores between digits allowed.
func PyFloat(raw string) (float64, error) {
	text := strings.TrimSpace(raw)
	switch strings.ToLower(strings.TrimLeft(text, "+-")) {
	case "inf", "infinity", "nan":
		return strconv.ParseFloat(text, 64)
	}
	cleaned := text
	if strings.Contains(text, "_") {
		if strings.Contains(text, "__") || strings.HasPrefix(text, "_") || strings.HasSuffix(text, "_") {
			return 0, fmt.Errorf("could not convert string to float: %s", jsonvalue.Quote(raw))
		}
		cleaned = strings.ReplaceAll(text, "_", "")
	}
	if cleaned == "" || strings.ContainsAny(cleaned, "xXpP") {
		return 0, fmt.Errorf("could not convert string to float: %s", jsonvalue.Quote(raw))
	}
	value, err := strconv.ParseFloat(cleaned, 64)
	if err != nil {
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			return value, nil
		}
		return 0, fmt.Errorf("could not convert string to float: %s", jsonvalue.Quote(raw))
	}
	return value, nil
}

// PyInt is Python's int() of a string (base 10, surrounding whitespace, a sign, single underscores between digits).
func PyInt(raw string) (int64, error) {
	text := strings.TrimSpace(raw)
	body := strings.TrimLeft(text, "+-")
	if len(text)-len(body) > 1 || body == "" || strings.HasPrefix(body, "_") || strings.HasSuffix(body, "_") ||
		strings.Contains(body, "__") {
		return 0, fmt.Errorf("invalid literal for int() with base 10: %s", jsonvalue.Quote(raw))
	}
	value, err := strconv.ParseInt(strings.Replace(text, "_", "", -1), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid literal for int() with base 10: %s", jsonvalue.Quote(raw))
	}
	return value, nil
}

// TestConstants and TestMarker are the test kit's seam: a JSON object of "<module>.<CONSTANT>" overrides, read only
// while the marker (the run's temporary HOME) is set too.
const (
	TestConstants = "LOOMATIC_TEST_CONSTANTS"
	TestMarker    = "LOOMATIC_TEST_HOME"
)

func override(name string, env Env) (any, bool) {
	raw := env.Get(TestConstants)
	if raw == "" || env.Get(TestMarker) == "" {
		return nil, false
	}
	var overrides map[string]any
	if err := json.Unmarshal([]byte(raw), &overrides); err != nil {
		panic(fmt.Sprintf("%s: %v", TestConstants, err))
	}
	value, ok := overrides[name]
	return value, ok
}

// ConstantFloat is the module constant name: fallback, or the test kit's override as a float.
func ConstantFloat(name string, fallback float64) float64 {
	value, ok := override(name, nil)
	if !ok {
		return fallback
	}
	switch v := value.(type) {
	case float64:
		return v
	case bool:
		if v {
			return 1
		}
		return 0
	case string:
		number, err := PyFloat(v)
		if err != nil {
			panic(err)
		}
		return number
	}
	panic(fmt.Sprintf("%s: not a number", name))
}

// ConstantString is the module constant name: fallback, or the test kit's override as a str.
func ConstantString(name, fallback string) string {
	value, ok := override(name, nil)
	if !ok {
		return fallback
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

// ConstantInt is the module constant name: fallback, or the test kit's override as an int.
func ConstantInt(name string, fallback int) int {
	value, ok := override(name, nil)
	if !ok {
		return fallback
	}
	switch v := value.(type) {
	case float64:
		return int(v)
	case string:
		number, err := PyInt(v)
		if err != nil {
			panic(err)
		}
		return int(number)
	}
	panic(fmt.Sprintf("%s: not an int", name))
}

// UnnamedLane is a lane whose name is gone.
const UnnamedLane = "(unnamed)"

// LaneVar is every lane variable's prefix: LOOMATIC_LANE<suffix>.
const LaneVar = "LOOMATIC_LANE"

// LaneMarkers are what only lane start (and a service it started) sets in a lane's environment.
var LaneMarkers = []string{LaneVar + "_SHIMS", LaneVar + "_PYTHON", LaneVar + "_GENERATION", LaneVar + "_SERVICE",
	LaneReportsToVar, LaneNotifyVar}

// LaneReportsToVar is what lane start sets to "user" in an owner-facing coordinator lane's environment only (#490): the
// harness hooks' notify gates pass on it, and loomux notify then checks the lane's record.
const LaneReportsToVar = LaneVar + "_REPORTS_TO"

// LaneNotifyVar is what lane start sets to LaneNotifyOwner in an advisor lane's environment only (#545): its questions
// and permission prompts go to the owner, as an owner-facing lane's do, though it answers to its coordinator (so no
// LaneReportsToVar). The harness hooks' notify gates pass on it too, and loomux notify then checks the lane's record.
const LaneNotifyVar = LaneVar + "_NOTIFY"

// LaneNotifyOwner is LaneNotifyVar's one value.
const LaneNotifyOwner = "owner"

// FormerLaneVar is what a lane started before the rename to Loomatic carries instead.
const FormerLaneVar = "DOTFILES_LANE"

// LaneVarValue is one lane variable, LOOMATIC_LANE<suffix>: its value, "" when unset.
func LaneVarValue(suffix string, env Env) string { return env.Get(LaneVar + suffix) }

// FormerLaneEnv is whether a variable of a lane started before the rename is set.
func FormerLaneEnv(env Env) bool {
	if env == nil {
		env = ProcessEnv()
	}
	for key, value := range env {
		if value != "" && (key == FormerLaneVar || strings.HasPrefix(key, FormerLaneVar+"_")) {
			return true
		}
	}
	return false
}

// InLaneEnv is whether the environment marks a lane by its variables.
func InLaneEnv(env Env) bool { return LaneVarValue("", env) != "" || FormerLaneEnv(env) }

// LaneMarks is the lane variables to export: {"": name, "_GENERATION": generation} -> {"LOOMATIC_LANE": name, ...}.
func LaneMarks(values map[string]string) map[string]string {
	out := map[string]string{}
	for suffix, value := range values {
		out[LaneVar+suffix] = value
	}
	return out
}

// LaneCaller is the lane this process runs in: LOOMATIC_LANE, else the lane whose record here names the caller's
// pane, else "" (a lane whose name is gone) when any other mark of a lane is there; ok false outside a lane.
func LaneCaller(env Env) (string, bool) {
	if env == nil {
		env = ProcessEnv()
	}
	if named := LaneVarValue("", env); named != "" {
		return named, true
	}
	if named := LaneOfPane(env); named != "" {
		return named, true
	}
	if InLaneEnv(env) {
		return "", true
	}
	for _, key := range LaneMarkers {
		if env.Get(key) != "" {
			return "", true
		}
	}
	return "", false
}

// LaneStateDir is ${XDG_STATE_HOME:-~/.local/state}/lane: one directory per lane.
func LaneStateDir(env Env) string { return filepath.Join(StateHome(env), "lane") }

// LaneMeta is a lane directory's metadata directory.
const LaneMeta = ".meta"

// LaneFiles maps the suffix of each flat file of the previous layout to its name in the lane's metadata directory.
var LaneFiles = map[string]string{
	".lane":            "lane.json",
	".forward":         "forward.json",
	".forward-pending": "forward-pending.json",
	".session":         "session",
	".rate-limits":     "rate-limits.json",
	".log":             "log",
	".checkpoints":     "checkpoints",
	".pid":             "pid",
	".replaced":        "pid.replaced",
	".watch":           "watch",
	".watch.replaced":  "watch.replaced",
	".remote-pid":      "remote-pid",
	".pi-failure":      "pi-failure.json", // a Pi lane's failure record (pi-loomatic-core, #644)
}

// LaneDirName is a lane directory's name (mux_lane.config.LANE_NAME).
var LaneDirName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

var unsafeFlat = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// LaneFile is where the lane engine keeps lane's file of this kind: in the lane's metadata directory for a lane
// name, flat (the name made safe) for any other suffix or target.
func LaneFile(lane, suffix string, env Env) string {
	directory := LaneStateDir(env)
	if name, ok := LaneFiles[suffix]; ok && LaneDirName.MatchString(lane) {
		return filepath.Join(directory, lane, LaneMeta, name)
	}
	return filepath.Join(directory, unsafeFlat.ReplaceAllString(lane, "_")+suffix)
}

// LaneRecord is one lane with a file of some kind, and its path.
type LaneRecord struct {
	Lane string
	Path string
}

// LaneRecords is every lane here with a file of this kind (".lane": a start record), by name.
func LaneRecords(suffix string, env Env) []LaneRecord {
	entries, err := os.ReadDir(LaneStateDir(env))
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if LaneDirName.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	var out []LaneRecord
	for _, name := range names {
		path := LaneFile(name, suffix, env)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			out = append(out, LaneRecord{name, path})
		}
	}
	return out
}

// FlatRecords is the lanes a flat start record or pointer of the previous layout still names here.
func FlatRecords(env Env) []string {
	entries, err := os.ReadDir(LaneStateDir(env))
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		extension := filepath.Ext(name)
		stem := strings.TrimSuffix(name, extension)
		if extension != ".lane" && extension != ".forward" || !LaneDirName.MatchString(stem) {
			continue
		}
		if info, err := os.Stat(filepath.Join(LaneStateDir(env), name)); err == nil && info.Mode().IsRegular() {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// LaneOfPane is the lane whose start record here names the pane in env (HERDR_PANE_ID, REX_BLOCK); "" for none.
func LaneOfPane(env Env) string {
	panes := map[string]bool{}
	for _, key := range []string{"HERDR_PANE_ID", "REX_BLOCK"} {
		if value := env.Get(key); value != "" {
			panes[value] = true
		}
	}
	if len(panes) == 0 {
		return ""
	}
	for _, record := range LaneRecords(".lane", env) {
		data := ReadJSON(record.Path)
		if data == nil || data.Truthy("machine") {
			continue
		}
		if pane, ok := data.Value("pane_id").(string); ok && panes[pane] {
			return record.Lane
		}
	}
	return ""
}

// ServiceLaneEnv is what the command of a service started from lane ({"name"}) adds to its environment: the lane's
// markers, LOOMATIC_LANE (never empty) and LOOMATIC_LANE_SERVICE.
func ServiceLaneEnv(lane *jsonvalue.Object) map[string]string {
	name, _ := lane.Value("name").(string)
	if name == "" {
		name = UnnamedLane
	}
	return LaneMarks(map[string]string{"": name, "_SERVICE": "1"})
}

// ServiceLane is the lane a service starts for: the caller's own, else given, else nil.
func ServiceLane(given *jsonvalue.Object, env Env) *jsonvalue.Object {
	name, ok := LaneCaller(env)
	if !ok && given != nil {
		name, ok = given.Str("name"), true
	}
	if !ok {
		return nil
	}
	if name == "" {
		name = UnnamedLane
	}
	return jsonvalue.NewObject("name", name)
}

// CallSEnv is the raw call bound: LANE_CALL_S, else LOOMUX_CALL_S, else "".
func CallSEnv(env Env) string { return FirstEnv(CallSNames, "", env) }

// NormalizeRemote is host/owner/repo, lowercase, for a network remote; "" for a local path or file URL (the root
// clones package's, which lane's clone locator matches by).
func NormalizeRemote(url string) string { return clones.Normalize(url) }

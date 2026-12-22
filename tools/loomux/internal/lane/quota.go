package lane

// Quota markers (quota.py): a route whose provider said its quota is spent, skipped by `lane start --role` until the
// marker expires. This file: the detectors, the markers and the expiry; quota_cli.go: recovery and `lane quota`.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	QuotaMinS  = 300.0
	QuotaMaxS  = 35 * 86_400.0
	Window     = "window"
	Monthly    = "monthly"
	Credit     = "credit"
	Throttle   = "throttle"
	Structured = "structured"
	Screen     = "screen"
)

// classS is a class's hold without a reset time; -1: until cleared.
var classS = map[string]float64{Window: 5 * 3_600.0, Monthly: 24 * 3_600.0, Credit: -1}

// Detector is one harness's quota text.
type Detector struct {
	Kind, Source, Class, Label string
	Pattern                    *regexp.Regexp
}

func row(kind, source, class, label, pattern string, ignoreCase bool) Detector {
	if ignoreCase {
		pattern = "(?i)" + pattern
	}
	return Detector{kind, source, class, label, regexp.MustCompile(pattern)}
}

// Detectors are each harness's own quota texts, first match wins (quota.DETECTORS; Python's (?![0-9]) lookahead is
// written as a following non-digit or the end, the same for a search).
var Detectors = []Detector{
	row("pi", Structured, Monthly, "Google AI Ultra allowance",
		`reached your monthly .*?(?:allowance|limit)|Monthly Google AI Ultra allowance reached`, true),
	row("pi", Structured, Window, "Google AI Ultra allowance", `reached today's .*?(?:allowance|limit)`, true),
	row("pi", Structured, Window, "ChatGPT subscription usage limit",
		`You have hit your ChatGPT usage limit|subscription_sharing_(?:workplace_individual_)?usage_limit_exceeded`, true),
	row("pi", Structured, Monthly, "OpenCode usage limit", `Monthly usage limit reached`, true),
	row("pi", Structured, Window, "OpenCode usage limit", `GoUsageLimitError|FreeUsageLimitError`, true),
	row("pi", Structured, Window, "Z.ai plan usage limit (1308)", `"code"\s*:\s*"?1308(?:[^0-9]|$)`, false),
	row("pi", Structured, Credit, "out of credits (402)",
		`requires more credits|insufficient credits|^(?:Error:?\s*)?402\b|\b402 Payment Required\b`, true),
	row("pi", Structured, Window, "insufficient_quota", `insufficient_quota`, true),
	row("pi", Structured, Window, "quota exceeded", `quota exceeded`, true),
	row("agy", Screen, Window, "Antigravity individual quota", `^⚠\x{fe0f}?\s*Individual quota reached\b`, true),
	row("claude", Screen, Window, "Claude usage limit",
		`^⎿\s*(?:You've hit your (?:usage )?limit|Usage limit reached)\b`, true),
	row("codex", Screen, Window, "Codex usage limit", `^■\s*You[’']ve hit your usage limit\b`, true),
}

var (
	perMinute = regexp.MustCompile(`(?i)per.?(?:minute|second)|Per(?:Minute|Second)`)
	resetIn   = regexp.MustCompile(`(?i)\bresets? in ((?:\d+\s*[dhms]\s*)*\d+\s*[dhms])\b`)
	tryAgain  = regexp.MustCompile(`(?i)\bTry again in ~?\s*(\d+)\s*min\b`)
	unitPart  = regexp.MustCompile(`(?i)(\d+)\s*([dhms])`)
	unitS     = map[string]float64{"d": 86_400, "h": 3_600, "m": 60, "s": 1}
)

// QuotaMatch is what a failed lane's error is: its class, what it is, where it was read.
type QuotaMatch struct{ Class, Label, Source string }

// SourceOf is where a failed lane's detail comes from: Screen, Structured or "".
func SourceOf(record *jsonvalue.Object, detail string) string {
	if ErrorLine.MatchString(detail) {
		return Screen
	}
	if jsonvalue.Eq(record.Value("kind"), "pi") && jsonvalue.Eq(record.Value("backend"), "rex") {
		return Structured
	}
	return ""
}

// Classify is the quota error this detail is (nil for none); a per-minute or per-second one is Throttle.
func Classify(kind, source, detail string) *QuotaMatch {
	for _, found := range Detectors {
		if found.Kind == kind && found.Source == source && found.Pattern.MatchString(detail) {
			if perMinute.MatchString(detail) {
				return &QuotaMatch{Throttle, found.Label + " (per-minute or per-second: a throttle)", source}
			}
			return &QuotaMatch{found.Class, found.Label, source}
		}
	}
	return nil
}

// WindowS is the window class's hold: LANE_QUOTA_HOURS in seconds, clamped; a bad value is the 5 h default.
func WindowS() float64 {
	fallback := classS[Window]
	hours, err := shared.LaneEnvFloat("QUOTA_HOURS", fallback/3_600)
	if err != nil || math.IsInf(hours, 0) || math.IsNaN(hours) || hours <= 0 {
		return fallback
	}
	return min(max(hours*3_600, QuotaMinS), QuotaMaxS)
}

// defaultS is a class's hold without a reset time; nil: until cleared.
func defaultS(class string) *float64 {
	if class == Window {
		value := WindowS()
		return &value
	}
	value := classS[class]
	if value < 0 {
		return nil
	}
	return &value
}

// QuotaDir is the markers' directory; a forwarded command's scratch one.
func QuotaDir() string {
	if Overlay != "" {
		return filepath.Join(Overlay, ".quota")
	}
	return filepath.Join(StateDir(), ".quota")
}

// RouteKey is kind/model (the kind alone without a model).
func RouteKey(kind, model string) string {
	if model != "" {
		return kind + "/" + model
	}
	return kind
}

// knownRoles are the roles a command may name here: the routing table's and the built-in ones (the built-in ones alone
// without a table, or with one that cannot be read).
func knownRoles() []string {
	path := TablePath()
	if !isFile(path) {
		return Roles
	}
	chains, err := LoadTable(path)
	if err != nil {
		return Roles
	}
	return chains.Known()
}

// SplitKey is a key's (kind, model); a LaneError for a kind that is not a harness.
func SplitKey(key string) (string, string, error) {
	kind, model, _ := strings.Cut(key, "/")
	if _, ok := Access[kind]; !ok {
		var kinds []string
		for name := range Access {
			kinds = append(kinds, name)
		}
		sort.Strings(kinds)
		return "", "", Fail("%s is neither a role (%s) nor a route key <kind>[/<model>] (kinds: %s)", jsonvalue.Quote(key),
			strings.Join(knownRoles(), ", "), strings.Join(kinds, ", "))
	}
	return kind, model, nil
}

// MarkerPath is one flat file per key: the key made safe, plus a digest.
func MarkerPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(QuotaDir(), cut(safeName(key), 80)+"-"+hex.EncodeToString(sum[:])[:8]+".json")
}

// validUntil is a marker's `until`: a time, or None.
func validUntil(data *jsonvalue.Object) bool {
	until, ok := data.Get("until")
	if !ok {
		return false
	}
	if until == nil {
		return true
	}
	if _, isBool := until.(bool); isBool {
		return false
	}
	value, isNumber := jsonvalue.Float(until)
	return isNumber && !math.IsInf(value, 0) && !math.IsNaN(value)
}

func expiredMarker(data *jsonvalue.Object, now float64) bool {
	until := data.Value("until")
	return until != nil && floatOf(until) <= now
}

// Markers is every marker here, expired or not, by key.
func Markers() []*jsonvalue.Object {
	found, _ := filepath.Glob(filepath.Join(globEscape(QuotaDir()), "*.json"))
	sort.Strings(found)
	var rows []*jsonvalue.Object
	for _, path := range found {
		data := readJSON(path)
		if data.Len() > 0 && isString(data.Value("key")) && validUntil(data) {
			rows = append(rows, merge(data, jsonvalue.NewObject("path", path)))
		}
	}
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].Str("key") < rows[b].Str("key") })
	return rows
}

// ActiveMarker is the unexpired marker of this route, else nil.
func ActiveMarker(kind, model string, at *float64) *jsonvalue.Object {
	key := RouteKey(kind, model)
	data := readJSON(MarkerPath(key))
	moment := now()
	if at != nil {
		moment = *at
	}
	if data.Len() > 0 && jsonvalue.Eq(data.Value("key"), key) && validUntil(data) && !expiredMarker(data, moment) {
		return data
	}
	return nil
}

// WriteMarker sets (or replaces) the marker of this route; until nil: held until cleared. fields: key, value pairs
// (nil values left out).
func WriteMarker(kind, model string, until *float64, fields ...any) (*jsonvalue.Object, error) {
	if err := os.MkdirAll(QuotaDir(), 0o700); err != nil {
		return nil, err
	}
	os.Chmod(QuotaDir(), 0o700)
	key := RouteKey(kind, model)
	var untilValue any
	if until != nil {
		untilValue = jsonvalue.Round(*until, 3)
	}
	data := jsonvalue.NewObject("key", key, "kind", kind, "model", strOrNone(model), "until", untilValue, "set",
		jsonvalue.Round(now(), 3))
	for index := 0; index+1 < len(fields); index += 2 {
		if value := fields[index+1]; value != nil && !isNilValue(value) {
			data.Set(fields[index].(string), value)
		}
	}
	return data, writeJSON(MarkerPath(key), data)
}

// ResetS is the reset time the message gives, in seconds; nil for none.
func ResetS(detail string) *float64 {
	if found := resetIn.FindStringSubmatch(detail); found != nil {
		total := 0.0
		for _, part := range unitPart.FindAllStringSubmatch(found[1], -1) {
			number, _ := strconv.ParseFloat(part[1], 64)
			total += number * unitS[strings.ToLower(part[2])]
		}
		return &total
	}
	if found := tryAgain.FindStringSubmatch(detail); found != nil {
		number, _ := strconv.ParseFloat(found[1], 64)
		value := number * 60
		return &value
	}
	return nil
}

// Expiry is (until, how): the parsed reset clamped, else the class's default (nil: until cleared).
func Expiry(detail string, at float64, class string) (*float64, string) {
	parsed := ResetS(detail)
	if parsed == nil {
		held := defaultS(class)
		if held == nil {
			return nil, fmt.Sprintf("no reset time given: %s, held until cleared", class)
		}
		until := at + *held
		return &until, fmt.Sprintf("no reset time given: %s default %s h", class, jsonvalue.FormatG(*held/3600))
	}
	clamped := min(max(*parsed, QuotaMinS), QuotaMaxS)
	until := at + clamped
	if clamped == *parsed {
		return &until, "reset time given"
	}
	return &until, fmt.Sprintf("reset time given (%s h), clamped to %s h", jsonvalue.FormatG(*parsed/3600),
		jsonvalue.FormatG(clamped/3600))
}

// UntilText is when a marker ends, for a line that reads "until <this>".
func UntilText(until any, at *float64) string {
	if until == nil {
		return "cleared"
	}
	moment := now()
	if at != nil {
		moment = *at
	}
	value := floatOf(until)
	left := max(0, jsonvalue.RoundInt((value-moment)/60))
	return fmt.Sprintf("%s (in %dh %02dm)", time.Unix(0, int64(value*1e9)).Format("2006-01-02 15:04"), left/60,
		left%60)
}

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
	Weekly     = "weekly"
	Credit     = "credit"
	Throttle   = "throttle"
	Structured = "structured"
	Screen     = "screen"
)

// windowHoldS is `lane quota mark`'s hold without --hours, --until or --until-cleared (LANE_QUOTA_HOURS). A marker a
// harness's message sets never uses it: without a stated reset that marker holds until cleared (#480).
const windowHoldS = 5 * 3_600.0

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
	// agy's error as Rex's root record holds it (its msg, without the screen's ⚠; #503)
	row("agy", Structured, Window, "Antigravity individual quota", `^(?:⚠\x{fe0f}?\s*)?Individual quota reached\b`, true),
	row("claude", Screen, Weekly, "Claude weekly limit", `^⎿\s*You've hit your weekly limit\b`, true),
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

// structuredOnRex are the harnesses whose error Rex's root record holds (state error, its msg): on Rex, a failure
// detail that is no screen error line is that record's (Pi's structured error; agy's quota error, #503).
var structuredOnRex = map[string]bool{"pi": true, "agy": true}

// SourceOf is where a failed lane's detail comes from: Screen, Structured or "".
func SourceOf(record *jsonvalue.Object, detail string) string {
	if ErrorLine.MatchString(detail) {
		return Screen
	}
	if kind, _ := record.Value("kind").(string); structuredOnRex[kind] && jsonvalue.Eq(record.Value("backend"), "rex") {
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

// WindowS is `lane quota mark`'s hold without a time given: LANE_QUOTA_HOURS in seconds, clamped; a bad value is the
// 5 h default.
func WindowS() float64 {
	hours, err := shared.LaneEnvFloat("QUOTA_HOURS", windowHoldS/3_600)
	if err != nil || math.IsInf(hours, 0) || math.IsNaN(hours) || hours <= 0 {
		return windowHoldS
	}
	return min(max(hours*3_600, QuotaMinS), QuotaMaxS)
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

// markerLimits are the marker's limits not yet reset at at: its `limits` (#480), else the marker itself as one (one set
// before them, or by hand). A limit until nil holds until cleared.
func markerLimits(data *jsonvalue.Object, at float64) []*jsonvalue.Object {
	if data == nil || data.Len() == 0 {
		return nil
	}
	items, listed := jsonvalue.List(data.Value("limits"))
	if !listed {
		limit := jsonvalue.NewObject("cls", orDefault(data.Str("cls"), "mark"), "until", data.Value("until"), "how",
			data.Value("how"), "set", data.Value("set"))
		items = []any{limit}
	}
	var kept []*jsonvalue.Object
	for _, item := range items {
		limit, ok := item.(*jsonvalue.Object)
		if ok && validUntil(limit) && !expiredMarker(limit, at) {
			kept = append(kept, limit)
		}
	}
	return kept
}

// later is whether limit a holds at least as long as b (nil: until cleared, the longest).
func later(a, b *jsonvalue.Object) bool {
	if a.Value("until") == nil {
		return true
	}
	return b.Value("until") != nil && floatOf(a.Value("until")) >= floatOf(b.Value("until"))
}

// MergeMarker is incoming kept with the limits of the route's marker here not yet reset (existing, nil for none): one
// per limit (a short window, a weekly quota...), the later reset of the same one; its until is the latest of them, so
// while both a short window and a weekly limit are spent the later reset wins (#480). Never shorter than either.
func MergeMarker(existing, incoming *jsonvalue.Object, at float64) *jsonvalue.Object {
	var limits []*jsonvalue.Object
	for _, limit := range append(markerLimits(existing, at), markerLimits(incoming, at)...) {
		same := -1
		for index, kept := range limits {
			if jsonvalue.Eq(kept.Value("cls"), limit.Value("cls")) {
				same = index
			}
		}
		switch {
		case same < 0:
			limits = append(limits, limit)
		case !later(limits[same], limit):
			limits[same] = limit
		}
	}
	merged := incoming.Copy()
	if len(limits) == 0 { // incoming is already reset: kept as it came
		return merged
	}
	until, rows := limits[0].Value("until"), []any{}
	for _, limit := range limits {
		if until != nil && (limit.Value("until") == nil || floatOf(limit.Value("until")) > floatOf(until)) {
			until = limit.Value("until")
		}
		rows = append(rows, limit)
	}
	return merged.Set("until", until).Set("limits", rows)
}

// WriteLimit records a limit a harness's message reported on this route (class, until nil: until cleared, how),
// merged with its marker's other limits (MergeMarker): (the marker written, the how its until has).
func WriteLimit(kind, model, class string, until *float64, how string, fields ...any) (*jsonvalue.Object, string,
	error) {
	at := now()
	var untilValue any
	if until != nil {
		untilValue = jsonvalue.Round(*until, 3)
	}
	limit := jsonvalue.NewObject("cls", class, "until", untilValue, "how", how, "set", jsonvalue.Round(at, 3))
	incoming := jsonvalue.NewObject("cls", class, "until", untilValue, "how", how, "limits", []any{limit})
	merged := MergeMarker(ActiveMarker(kind, model, &at), incoming, at)
	held := how
	if !jsonvalue.Eq(merged.Value("until"), untilValue) {
		for _, item := range merged.Value("limits").([]any) {
			if other := item.(*jsonvalue.Object); jsonvalue.Eq(other.Value("until"), merged.Value("until")) {
				held = fmt.Sprintf("%s; held longer by its earlier %s limit (%s)", how, jsonvalue.Str(other.Value("cls")),
					jsonvalue.Str(other.Value("how")))
				break
			}
		}
	}
	var heldUntil *float64
	if value := merged.Value("until"); value != nil {
		number := floatOf(value)
		heldUntil = &number
	}
	data, err := WriteMarker(kind, model, heldUntil, append(fields, "how", held, "limits", merged.Value("limits"))...)
	return data, held, err
}

// ResetS is the relative reset time the message gives, in seconds; nil for none.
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

// resetAt is a reset at a clock time (Claude's "resets 12am (Europe/Rome)", "Resets Dec 27 at 11pm (Europe/Rome)",
// agy's "quota resets 10:24 PM"): an optional month and day, the hour with am/pm or minutes, an optional zone.
var resetAt = regexp.MustCompile(`(?i)\bresets?\s+(?:at\s+|on\s+)?` +
	`(?:(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(?:at\s+)?)?` +
	`(\d{1,2})(?::(\d{2}))?\s*(am|pm|a\.m\.|p\.m\.)?(?:\s*\(([A-Za-z][A-Za-z0-9_+-]*(?:/[A-Za-z0-9_+-]+)*)\))?`)

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8,
	"sep": 9, "oct": 10, "nov": 11, "dec": 12}

// ResetAtTime is the next moment after at that the message's clock-time reset names (epoch seconds), in its zone, else
// this machine's (the harness's: a wait or watch judges a lane on the lane's machine); nil when it names none, or a
// zone, hour or date this machine cannot read (never a guess: no reset is known then).
func ResetAtTime(detail string, at float64) *float64 {
	var latest *float64
	for _, found := range resetAt.FindAllStringSubmatch(detail, -1) {
		if reset := clockReset(found, at); reset != nil && (latest == nil || *reset > *latest) {
			latest = reset
		}
	}
	return latest
}

func clockReset(found []string, at float64) *float64 {
	month, day, hourText, minuteText, half, zone := found[1], found[2], found[3], found[4], found[5], found[6]
	if half == "" && minuteText == "" {
		return nil // "resets 5": no clock time
	}
	place := time.Local
	if zone != "" {
		loaded, err := time.LoadLocation(zone)
		if err != nil {
			return nil
		}
		place = loaded
	}
	hour, _ := strconv.Atoi(hourText)
	minute := 0
	if minuteText != "" {
		minute, _ = strconv.Atoi(minuteText)
	}
	if minute > 59 {
		return nil
	}
	switch half = strings.ToLower(strings.ReplaceAll(half, ".", "")); half {
	case "am", "pm":
		if hour < 1 || hour > 12 {
			return nil
		}
		hour %= 12
		if half == "pm" {
			hour += 12
		}
	default:
		if hour > 23 {
			return nil
		}
	}
	moment := time.Unix(0, int64(at*1e9)).In(place)
	var reset time.Time
	if month == "" {
		reset = time.Date(moment.Year(), moment.Month(), moment.Day(), hour, minute, 0, 0, place)
		if !reset.After(moment) {
			reset = time.Date(moment.Year(), moment.Month(), moment.Day()+1, hour, minute, 0, 0, place)
		}
	} else {
		number, _ := strconv.Atoi(day)
		named := months[strings.ToLower(month)]
		reset = time.Date(moment.Year(), named, number, hour, minute, 0, 0, place)
		if reset.Day() != number { // Feb 30: no such day
			return nil
		}
		if !reset.After(moment) {
			reset = time.Date(moment.Year()+1, named, number, hour, minute, 0, 0, place)
		}
	}
	value := float64(reset.UnixNano()) / 1e9
	return &value
}

// StatedReset is when the message says its limit resets (epoch seconds): the latest of its relative and clock-time
// resets; nil when it states none.
func StatedReset(detail string, at float64) *float64 {
	var latest *float64
	if parsed := ResetS(detail); parsed != nil {
		value := at + *parsed
		latest = &value
	}
	if clock := ResetAtTime(detail, at); clock != nil && (latest == nil || *clock > *latest) {
		latest = clock
	}
	return latest
}

// Expiry is (until, how): the reset the message states, held at least QuotaMinS and never cut short; without one the
// marker holds until cleared, whatever its class (fail closed, #480: a reset is known again from a later message or
// the owner's `lane quota mark --until`).
func Expiry(detail string, at float64, class string) (*float64, string) {
	stated := StatedReset(detail, at)
	if stated == nil {
		return nil, fmt.Sprintf("no reset time given: %s, held until cleared", class)
	}
	if *stated-at < QuotaMinS {
		until := at + QuotaMinS
		return &until, fmt.Sprintf("reset time given (in %s s), held the %s min minimum", jsonvalue.FormatG(
			math.Round(max(0, *stated-at))), jsonvalue.FormatG(QuotaMinS/60))
	}
	return stated, "reset time given"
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

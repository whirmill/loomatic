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

// statesItsReset is whether limit, a newer message of the same limit, states the reset kept's message did not: then it
// replaces kept's hold until cleared (the owner, #480). Nothing else shortens a marker; a hold by hand is its own limit
// (class mark, written by `lane quota mark` alone), the same limit as no message's, so no message replaces it.
func statesItsReset(kept, limit *jsonvalue.Object) bool {
	return kept.Value("until") == nil && limit.Value("until") != nil &&
		floatOf(limit.Value("set")) >= floatOf(kept.Value("set"))
}

// MergeMarker is incoming kept with the limits of the route's marker here not yet reset (existing, nil for none): one
// per limit (a short window, a weekly quota...), the later reset of the same one, but a newer message's stated reset
// replaces the same limit's hold until cleared (statesItsReset); its until is the latest of them, so while both a short
// window and a weekly limit are spent the later reset wins (#480).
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
		case statesItsReset(limits[same], limit) || !later(limits[same], limit):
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
	merged.Set("until", until).Set("limits", rows)
	if !jsonvalue.Eq(until, incoming.Value("until")) { // another limit holds the route: its how says so (#510 review)
		for _, limit := range limits {
			if jsonvalue.Eq(limit.Value("until"), until) {
				note := fmt.Sprintf("held longer by its earlier %s limit (%s)", jsonvalue.Str(limit.Value("cls")),
					jsonvalue.Str(limit.Value("how")))
				if how := incoming.Str("how"); how != "" {
					note = how + "; " + note
				}
				merged.Set("how", note)
				break
			}
		}
	}
	return merged
}

// WriteLimit records a limit a harness's message reported on this route (class, until nil: until cleared, how; message:
// that message, kept on a limit held until cleared), merged with its marker's other limits (MergeMarker): (the marker
// written, the how its until has).
func WriteLimit(kind, model, class string, until *float64, how, message string, fields ...any) (*jsonvalue.Object,
	string, error) {
	at := now()
	var untilValue any
	if until != nil {
		untilValue = jsonvalue.Round(*until, 3)
	}
	limit := jsonvalue.NewObject("cls", class, "until", untilValue, "how", how, "set", jsonvalue.Round(at, 3))
	if until == nil && message != "" { // why it is held until cleared, in the harness's words (its line only)
		limit.Set("message", HeldMessage(message))
	}
	incoming := jsonvalue.NewObject("cls", class, "until", untilValue, "how", how, "limits", []any{limit})
	merged := MergeMarker(ActiveMarker(kind, model, &at), incoming, at)
	held := jsonvalue.Str(merged.Value("how"))
	var heldUntil *float64
	if value := merged.Value("until"); value != nil {
		number := floatOf(value)
		heldUntil = &number
	}
	data, err := WriteMarker(kind, model, heldUntil, append(fields, "how", held, "limits", merged.Value("limits"))...)
	return data, held, err
}

// HeldMessageMax bounds the message a limit held until cleared keeps (runes).
const HeldMessageMax = 300

// HeldMessage is a quota message as a limit held until cleared keeps it: its first line, spaces collapsed, at most
// HeldMessageMax runes (the error line only: never the screen around it).
func HeldMessage(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return cut(collapseSpaces(line), HeldMessageMax)
}

// HoldText is how long a marker holds a route, for a line that reads "quota marker <key> <this>": until its reset, or
// loudly when it holds until cleared, naming the commands that lift it or set its reset.
func HoldText(marker *jsonvalue.Object) string {
	key := jsonvalue.Str(marker.Value("key"))
	if marker.Value("until") != nil {
		return fmt.Sprintf("until %s (%s quota clear %s lifts it)", UntilText(marker.Value("until"), nil), Tool, key)
	}
	for _, limit := range markerLimits(marker, now()) {
		if limit.Value("until") == nil && jsonvalue.Eq(limit.Value("cls"), "mark") {
			return fmt.Sprintf("until cleared (held until cleared by hand: %s quota clear %s lifts it)", Tool, key)
		}
	}
	return fmt.Sprintf("until cleared (held until cleared: no reset its message stated could be read; %s quota clear %s "+
		"lifts it, %s quota mark %s --until <ISO> sets its reset)", Tool, key, Tool, key)
}

// A message's reset phrases (#480): each "reset(s) ..." and "try again in|at ..." is read exactly or not at all. A
// relative one: "Resets in 5h34m51s", "Try again in ~42 min". A clock time: an optional date ("Dec 27 at"), the hour
// with am/pm or minutes (and seconds), then a parenthesized zone this machine loads ("(Europe/Rome)"), else the end
// of the text or punctuation (the lane's machine's zone). Anything else after "reset(s)" (an unparenthesized zone, a
// zone or hour it cannot read, a weekday, a trailing token) is an unreadable phrase, and one makes the whole
// message's reset unknown: never a guess (principle 6).
var (
	resetWord    = regexp.MustCompile(`(?i)\b(?:resets?|try again)\b`)
	relativeTail = regexp.MustCompile(`(?i)^\s+in\s+((?:\d+\s*[dhms]\s*)*\d+\s*[dhms])\b`)
	tryAgainTail = regexp.MustCompile(`(?i)^\s+in\s+~?\s*(\d+)\s*min(?:ute)?s?\b`)
	clockLead    = regexp.MustCompile(`(?i)^\s+(?:(?:at|on)\s+)?`)
	dateHead     = regexp.MustCompile(`(?i)^(january|february|march|april|may|june|july|august|september|october|` +
		`november|december|jan|feb|mar|apr|jun|jul|aug|sept|sep|oct|nov|dec)\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(?:at\s+)?`)
	clockHead = regexp.MustCompile(`^(\d{1,2})(?::(\d{2}))?(?::(\d{2}))?`)
	halfHead  = regexp.MustCompile(`(?i)^\s*(a\.m\.|p\.m\.|am|pm)`)
	zoneHead  = regexp.MustCompile(`^\s*\(([^()]*)\)`)
	closeHead = regexp.MustCompile(`^\s*(?:$|[.,;!?·•|)\]—–])`)
	atLead    = regexp.MustCompile(`(?i)^\s+at\s+`)
	inLead    = regexp.MustCompile(`(?i)^\s+in\b`)
	wordAfter = regexp.MustCompile(`^\s+\S`)
)

var months = map[string]time.Month{"jan": 1, "january": 1, "feb": 2, "february": 2, "mar": 3, "march": 3, "apr": 4,
	"april": 4, "may": 5, "jun": 6, "june": 6, "jul": 7, "july": 7, "aug": 8, "august": 8, "sep": 9, "sept": 9,
	"september": 9, "oct": 10, "october": 10, "nov": 11, "november": 11, "dec": 12, "december": 12}

// resetPhrases are the message's stated resets: the relative ones in seconds, the clock-time ones as epoch seconds
// (from at), and whether a reset phrase could not be read exactly.
func resetPhrases(detail string, at float64) (relative, clock []float64, unreadable bool) {
	for _, place := range resetWord.FindAllStringIndex(detail, -1) {
		word, rest := strings.ToLower(detail[place[0]:place[1]]), detail[place[1]:]
		if word == "try again" {
			if found := tryAgainTail.FindStringSubmatch(rest); found != nil {
				number, _ := strconv.ParseFloat(found[1], 64)
				relative = append(relative, number*60)
			} else if lead := atLead.FindString(rest); lead != "" {
				if reset := clockPhrase(rest[len(lead):], at); reset != nil {
					clock = append(clock, *reset)
				} else {
					unreadable = true
				}
			} else if inLead.MatchString(rest) {
				unreadable = true // "try again in a minute"
			} // a bare "try again" (or "try again later") states no time
			continue
		}
		if !wordAfter.MatchString(rest) || closeHead.MatchString(rest) {
			continue // "resets." or "reset," states no time
		}
		if inLead.MatchString(rest) {
			found := relativeTail.FindStringSubmatch(rest)
			if found == nil {
				unreadable = true
				continue
			}
			total := 0.0
			for _, part := range unitPart.FindAllStringSubmatch(found[1], -1) {
				number, _ := strconv.ParseFloat(part[1], 64)
				total += number * unitS[strings.ToLower(part[2])]
			}
			relative = append(relative, total)
			continue
		}
		if reset := clockPhrase(rest[len(clockLead.FindString(rest)):], at); reset != nil {
			clock = append(clock, *reset)
		} else {
			unreadable = true
		}
	}
	return relative, clock, unreadable
}

// clockPhrase is the next moment after at that text (a reset phrase after its "reset(s) [at|on]") names, read
// exactly; nil when any part of it cannot be.
func clockPhrase(text string, at float64) *float64 {
	month, day := time.Month(0), 0
	if found := dateHead.FindStringSubmatch(text); found != nil {
		month = months[strings.ToLower(found[1])]
		day, _ = strconv.Atoi(found[2])
		text = text[len(found[0]):]
	}
	found := clockHead.FindStringSubmatch(text)
	if found == nil {
		return nil
	}
	text = text[len(found[0]):] // "12:345", "10:24:59:00": a trailing token, refused below
	hour, _ := strconv.Atoi(found[1])
	minute, second := 0, 0
	if found[2] != "" {
		minute, _ = strconv.Atoi(found[2])
	}
	if found[3] != "" {
		second, _ = strconv.Atoi(found[3])
	}
	half := ""
	if mark := halfHead.FindStringSubmatch(text); mark != nil { // "5 amounts": "ounts" is a trailing token, refused below
		half = strings.ToLower(strings.ReplaceAll(mark[1], ".", ""))
		text = text[len(mark[0]):]
	}
	if half == "" && found[2] == "" || minute > 59 || second > 59 {
		return nil // "resets 5": no clock time
	}
	switch half {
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
	place := time.Local
	if zone := zoneHead.FindStringSubmatch(text); zone != nil {
		name := strings.TrimSpace(zone[1])
		loaded, err := time.LoadLocation(name)
		if name == "" || name == "Local" || err != nil {
			return nil // "(Pacific Time)", "(UTC-08:00)": no zone this machine reads
		}
		place = loaded
		if after := text[len(zone[0]):]; after != "" && isWordStart(after) {
			return nil // "(UTC)x"
		}
	} else if !closeHead.MatchString(text) {
		return nil // "5:00 PM UTC", "5pm today": a trailing token never read
	}
	moment := time.Unix(0, int64(at*1e9)).In(place)
	if month == 0 {
		today := wallTime(place, moment.Year(), moment.Month(), moment.Day(), hour, minute, second)
		if today == nil {
			return nil // a wall time today's DST change skips
		}
		if today.After(moment) {
			return epochPtr(*today)
		}
		tomorrow := moment.AddDate(0, 0, 1)
		if next := wallTime(place, tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), hour, minute, second); next != nil {
			return epochPtr(*next)
		}
		return nil
	}
	for _, year := range []int{moment.Year(), moment.Year() + 1} {
		if time.Date(year, month, day, 12, 0, 0, 0, time.UTC).Day() != day {
			continue // no such day that year ("Feb 29" of a common year)
		}
		reset := wallTime(place, year, month, day, hour, minute, second)
		if reset == nil {
			return nil // an hour that day's DST change skips
		}
		if reset.After(moment) {
			return epochPtr(*reset)
		}
	}
	return nil // "Feb 30", or "Feb 29" with no leap day before next year's: no such day
}

// isWordStart is whether text starts with a letter or digit ("(UTC)x": a token glued to the zone).
func isWordStart(text string) bool {
	first := text[0]
	return first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z' || first >= '0' && first <= '9'
}

// wallTime is that wall-clock time in place, its later instant when DST repeats that hour; nil when it does not exist
// there (a day the month lacks, or an hour DST skips: time.Date would move it).
func wallTime(place *time.Location, year int, month time.Month, day, hour, minute, second int) *time.Time {
	reset := time.Date(year, month, day, hour, minute, second, 0, place)
	if reset.Year() != year || reset.Month() != month || reset.Day() != day || reset.Hour() != hour ||
		reset.Minute() != minute || reset.Second() != second {
		return nil
	}
	if later := reset.Add(time.Hour); later.Day() == day && later.Hour() == hour && later.Minute() == minute {
		reset = later // a repeated hour (DST ends): the later instant, never the earlier (time.Date promises neither)
	}
	return &reset
}

func epochPtr(moment time.Time) *float64 {
	value := float64(moment.UnixNano()) / 1e9
	return &value
}

// ResetS is the latest relative reset the message states, in seconds; nil for none, or for a message with a reset
// phrase it cannot read.
func ResetS(detail string) *float64 {
	relative, _, unreadable := resetPhrases(detail, 0)
	if unreadable || len(relative) == 0 {
		return nil
	}
	latest := relative[0]
	for _, value := range relative[1:] {
		latest = max(latest, value)
	}
	return &latest
}

// ResetAtTime is the latest clock-time reset the message states (epoch seconds, the next such moment after at); nil
// for none, or for a message with a reset phrase it cannot read.
func ResetAtTime(detail string, at float64) *float64 {
	_, clock, unreadable := resetPhrases(detail, at)
	if unreadable || len(clock) == 0 {
		return nil
	}
	latest := clock[0]
	for _, value := range clock[1:] {
		latest = max(latest, value)
	}
	return &latest
}

// StatedReset is when the message says its limit resets (epoch seconds): the latest of every reset it states; nil
// when it states none, or a reset phrase it cannot read exactly (fail closed: that one could be the latest).
func StatedReset(detail string, at float64) *float64 {
	relative, clock, unreadable := resetPhrases(detail, at)
	if unreadable || len(relative)+len(clock) == 0 {
		return nil
	}
	var latest *float64
	for _, value := range relative {
		if reset := at + value; latest == nil || reset > *latest {
			latest = &reset
		}
	}
	for _, value := range clock {
		if reset := value; latest == nil || reset > *latest {
			latest = &reset
		}
	}
	return latest
}

// Expiry is (until, how): the reset the message states, held at least QuotaMinS and never cut short; without one the
// marker holds until cleared, whatever its class (fail closed, #480): only a newer message of the same limit that states
// its reset replaces that hold (MergeMarker), or the owner (`lane quota clear`, or `lane quota mark --until`).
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

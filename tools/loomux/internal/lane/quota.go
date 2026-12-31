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
	"slices"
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
	// SourceHold is the class of a hold until cleared a structured source's read set, contradicting the message (#514):
	// no message's limit replaces it, only the owner or a newer read of that source stating a reset (#529 review, B2).
	SourceHold = "source-hold"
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
	// Pi's openai provider on its ChatGPT sign-in (#644): the Responses API's error body, as Pi words it
	// ("OpenAI API error (429): {...}"); a rate limit there names no code here (a throttle).
	row("pi", Structured, Window, "ChatGPT subscription usage limit", `"code"\s*:\s*"usage_(?:limit_reached|not_included)"`,
		false),
	row("pi", Structured, Monthly, "OpenCode usage limit", `Monthly usage limit reached`, true),
	row("pi", Structured, Window, "OpenCode usage limit", `GoUsageLimitError|FreeUsageLimitError`, true),
	row("pi", Structured, Window, "Z.ai plan usage limit (1308)", `"code"\s*:\s*"?1308(?:[^0-9]|$)`, false),
	row("pi", Structured, Credit, "out of credits (402)",
		`requires more credits|insufficient credits|^(?:Error:?\s*)?402\b|\b402 Payment Required\b`, true),
	// pi-agy-acp's turn error is agy's own message (#648): its quota error as agy words it.
	row("pi", Structured, Window, "Antigravity individual quota (agy acp)", `\bIndividual quota reached\b`, true),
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

var perMinute = regexp.MustCompile(`(?i)per.?(?:minute|second)|Per(?:Minute|Second)`)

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
	if jsonvalue.Eq(record.Value("kind"), "pi") && piRecordStates(record, detail) {
		return Structured // off Rex, only the lane's own failure record (#644): Pi's own error text, as on Rex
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

// knownRoles are the roles a command may name here: the routing table's and the explicit-only anchors it does not
// declare (the built-in ones without a table, or with one that cannot be read).
func knownRoles() []string {
	path := TablePath()
	if !isFile(path) {
		return Roles
	}
	chains, err := LoadTable(path)
	if err != nil {
		return Roles
	}
	return append(append([]string{}, chains.Order...), chains.Undeclared("")...)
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
	var failure error
	unlessStopping(func() { // a forwarded wait's or watch's is in its scratch directory
		if failure = os.MkdirAll(QuotaDir(), 0o700); failure == nil {
			os.Chmod(QuotaDir(), 0o700)
			failure = writeJSON(MarkerPath(key), data)
		}
	})
	return data, failure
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

// replacesItsHold is whether limit, a newer message of the same limit, replaces kept's hold until cleared: with the
// reset it states (the owner, #480), or with none, as the newer hold (its set and message: #510 round 2, S1, so an
// older message's reset taken later never lifts it). Nothing else shortens a marker; a hold by hand is its own limit
// (class mark, written by `lane quota mark` alone), the same limit as no message's, so no message replaces it.
func replacesItsHold(kept, limit *jsonvalue.Object) bool {
	return kept.Value("until") == nil && floatOf(limit.Value("set")) >= floatOf(kept.Value("set"))
}

// liftedHolds are kept without the source holds (SourceHold) a newer read of the same source in incoming lifts: one
// that states a reset (#529 review, B2), of what the source said no earlier than the hold's (`observed`: Codex's
// snapshot when Codex recorded it, not when lane read it, round 2; a hold without it, its `set`). A read without
// `observed` (a Codex snapshot without a readable timestamp) lifts none. Nothing else lifts them: not a message's
// reset, nor another source's.
func liftedHolds(kept, incoming []*jsonvalue.Object) []*jsonvalue.Object {
	read := map[string]float64{}
	for _, limit := range incoming {
		seen, known := jsonvalue.Float(limit.Value("observed"))
		if source := limit.Str("source"); source != "" && known && limit.Value("until") != nil &&
			!jsonvalue.Eq(limit.Value("cls"), SourceHold) {
			read[source] = max(read[source], seen)
		}
	}
	var out []*jsonvalue.Object
	for _, limit := range kept {
		held, known := jsonvalue.Float(limit.Value("observed"))
		if !known {
			held = floatOf(limit.Value("set"))
		}
		if newer, ok := read[limit.Str("source")]; ok && jsonvalue.Eq(limit.Value("cls"), SourceHold) && newer >= held {
			continue
		}
		out = append(out, limit)
	}
	return out
}

// MergeMarker is incoming kept with the limits of the route's marker here not yet reset (existing, nil for none): one
// per limit (a short window, a weekly quota...), the later reset of the same one, but a newer message's stated reset
// replaces the same limit's hold until cleared (replacesItsHold); its until is the latest of them, so while both a short
// window and a weekly limit are spent the later reset wins (#480).
func MergeMarker(existing, incoming *jsonvalue.Object, at float64) *jsonvalue.Object {
	var limits []*jsonvalue.Object
	for _, limit := range append(liftedHolds(markerLimits(existing, at), markerLimits(incoming, at)),
		markerLimits(incoming, at)...) {
		same := -1
		for index, kept := range limits {
			if jsonvalue.Eq(kept.Value("cls"), limit.Value("cls")) {
				same = index
			}
		}
		switch {
		case same < 0:
			limits = append(limits, limit)
		case replacesItsHold(limits[same], limit) || !later(limits[same], limit):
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
	return WriteLimits(kind, model, []*jsonvalue.Object{quotaLimit(class, until, how, message, at)}, at, fields...)
}

// quotaLimit is one limit as a marker records it (until nil: until cleared; message: the harness's, kept on a limit
// held until cleared).
func quotaLimit(class string, until *float64, how, message string, at float64) *jsonvalue.Object {
	var untilValue any
	if until != nil {
		untilValue = jsonvalue.Round(*until, 3)
	}
	limit := jsonvalue.NewObject("cls", class, "until", untilValue, "how", how, "set", jsonvalue.Round(at, 3))
	if until == nil && message != "" { // why it is held until cleared, in the harness's words (its line only)
		limit.Set("message", HeldMessage(message))
	}
	return limit
}

// WriteLimits records the limits a quota failure reported on this route at at (one from its message, or each spent
// limit its structured source states, #514), merged with its marker's other limits (MergeMarker): (the marker written,
// the how its until has).
func WriteLimits(kind, model string, limits []*jsonvalue.Object, at float64, fields ...any) (*jsonvalue.Object,
	string, error) {
	latest := limits[0]
	items := []any{}
	for _, limit := range limits {
		if !later(latest, limit) {
			latest = limit
		}
		items = append(items, limit)
	}
	incoming := jsonvalue.NewObject("cls", latest.Value("cls"), "until", latest.Value("until"), "how",
		latest.Value("how"), "limits", items)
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

// QuotaLine is the line of a quota error that a detector of kind's from source matches (a structured msg may match on
// a later line, #510 round 2 N2), else its first: the message a limit held until cleared keeps.
func QuotaLine(kind, source, text string) string {
	for _, line := range strings.Split(text, "\n") {
		if Classify(kind, source, line) != nil {
			return line
		}
	}
	line, _, _ := strings.Cut(text, "\n")
	return line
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
	for _, limit := range markerLimits(marker, now()) { // its structured source contradicted the message (#514)
		if limit.Value("until") == nil && limit.Truthy("source") {
			return fmt.Sprintf("until cleared (%s; %s quota clear %s lifts it, %s quota mark %s --until <ISO> sets its "+
				"reset)", jsonvalue.Str(limit.Value("how")), Tool, key, Tool, key)
		}
	}
	return fmt.Sprintf("until cleared (held until cleared: no reset its message stated could be read; %s quota clear %s "+
		"lifts it, %s quota mark %s --until <ISO> sets its reset)", Tool, key, Tool, key)
}

// A message states its reset only in a listed form (#480, #510 round 3): a template matches the whole unit the
// detector handed over (the record's msg on Rex, the matched screen line; each line of a msg is a unit), from ^ to $,
// after its outer spaces and that harness's lead glyph; its fields are ASCII and range-checked after the match. A unit
// no template matches in full states no reset, and one that still names a reset ("reset", "try again": the tripwire)
// makes the whole message's reset unknown. Nothing is read outside a template, and there is no fallback (principle 6):
// a new or reworded message holds its route until cleared, loudly, until its recorded sample becomes a row here.
type resetTemplate struct {
	Kind, Class string
	Sources     []string
	Pattern     *regexp.Regexp
	Read        func(fields []string, at float64) *float64
	HorizonS    float64 // a reset further away than its limit allows is unknown, never clamped
	Recorded    string  // where its sample was recorded
}

const (
	agyDuration = `(?:([0-9]{1,4})h)?(?:([0-9]{1,4})m)?([0-9]{1,4})s` // Go's duration format: 5h34m51s, 34m51s, 51s
	claudeClock = `([0-9]{1,2})(?::([0-9]{2}))?(am|pm) \(([^()]+)\)`  // 12am (Europe/Rome), 1:30pm (UTC)
	claudeMonth = `(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) ([0-9]{1,2}) at `
)

var resetTemplates = []resetTemplate{
	{"agy", Window, []string{Screen, Structured}, regexp.MustCompile(`^Individual quota reached\. Please upgrade your ` +
		`subscription to increase your limits\. Resets in ` + agyDuration + `\.$`), readDuration, 7 * 86_400,
		"agy's banner and Rex's record of it (#503: review-lane-status-502, tuxedo, 2026-12-24; agy's own log)"},
	{"claude", Weekly, []string{Screen}, regexp.MustCompile(`^You've hit your weekly limit · resets ` + claudeClock + `$`),
		readClock, 8 * 86_400, "a Claude Code session's API error (tuxedo, 2026-11-30)"},
	{"claude", Weekly, []string{Screen}, regexp.MustCompile(`^You've hit your weekly limit · resets ` + claudeMonth +
		claudeClock + `$`), readDateClock, 8 * 86_400,
		"observed in Claude Code's /usage (the owner's screenshots, #480), not yet in a quota error"},
	{"pi", Window, []string{Structured}, regexp.MustCompile(`^You have hit your ChatGPT usage limit(?: \([a-z0-9 _-]{1,40} ` +
		`plan\))?\. Try again in ~([0-9]{1,5}) min\.$`), readPiMinutes, 8 * 86_400,
		"Pi 1.12.0's own wording of a Codex usage-limit error (pi-ai openai-codex-responses.js, parseErrorResponse; #644)"},
}

// leadGlyphs are each harness's mark before its error text: the template reads the text after it.
var leadGlyphs = map[string][]string{"agy": {"⚠\ufe0f", "⚠"}, "claude": {"⎿"}, "codex": {"■"}}

// resetTripwire is text no template read that names a reset: the message's reset is unknown. It is matched on every
// unread unit joined and its spaces collapsed, so a "try again" split across lines or by a tab, a run of spaces or a
// no-break space still trips it (#510 round 3 review, S1).
var resetTripwire = regexp.MustCompile(`(?i)reset|try again`)

// loadZone loads a listed zone (a test's own, to prove the list decides alone).
var loadZone = time.LoadLocation

var months = map[string]time.Month{"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6, "Jul": 7, "Aug": 8,
	"Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12}

// zoneListed is whether name is byte for byte a zone of the checked-in table (quota_zones.go), whatever this machine's
// file system would load (macOS's case-insensitive one loads "utc").
func zoneListed(name string) bool {
	index := sort.SearchStrings(ianaZones, name)
	return index < len(ianaZones) && ianaZones[index] == name
}

// unitOf is a line with its outer spaces and its harness's lead glyph removed.
func unitOf(kind, line string) string {
	unit := strings.TrimSpace(line)
	for _, glyph := range leadGlyphs[kind] {
		if rest, found := strings.CutPrefix(unit, glyph); found {
			return strings.TrimSpace(rest)
		}
	}
	return unit
}

// number is a field's value (ASCII digits, at most four: its template's); -1 for an empty one.
func number(field string) int {
	if field == "" {
		return -1
	}
	value, _ := strconv.Atoi(field)
	return value
}

// readDuration is agy's "Resets in 5h34m51s" from at: minutes and seconds below 60 under a larger unit.
func readDuration(fields []string, at float64) *float64 {
	hours, minutes, seconds := number(fields[0]), number(fields[1]), number(fields[2])
	if (hours >= 0 || minutes >= 0) && seconds > 59 || hours >= 0 && minutes > 59 {
		return nil
	}
	reset := at + float64(max(hours, 0)*3_600+max(minutes, 0)*60+seconds)
	return &reset
}

// readClock is Claude's "12am (Europe/Rome)": the next such moment after at.
func readClock(fields []string, at float64) *float64 {
	return nextMoment(0, 0, fields, at)
}

// readDateClock is Claude's "Dec 27 at 11pm (Europe/Rome)": that day's moment, this year's or the next's, after at.
func readDateClock(fields []string, at float64) *float64 {
	return nextMoment(months[fields[0]], number(fields[1]), fields[2:], at)
}

// nextMoment is the first moment after at of the clock (hour, minute, am|pm, zone) on that day (month 0: today, else
// tomorrow); nil when the hour is no 1-12, the zone is not listed or does not load, or the wall time does not exist
// there (a minute or a day out of range, a day the month lacks, an hour DST skips: wallTime).
func nextMoment(month time.Month, day int, clock []string, at float64) *float64 {
	hour, minute := number(clock[0]), max(number(clock[1]), 0)
	if hour < 1 || hour > 12 || !zoneListed(clock[3]) {
		return nil
	}
	place, err := loadZone(clock[3])
	if err != nil {
		return nil
	}
	hour %= 12
	if clock[2] == "pm" {
		hour += 12
	}
	moment := time.Unix(0, int64(at*1e9)).In(place)
	if month == 0 {
		for _, date := range []time.Time{moment, moment.AddDate(0, 0, 1)} {
			reset := wallTime(place, date.Year(), date.Month(), date.Day(), hour, minute, 0)
			if reset == nil {
				return nil
			}
			if reset.After(moment) {
				return epochPtr(*reset)
			}
		}
		return nil
	}
	for _, year := range []int{moment.Year(), moment.Year() + 1} {
		reset := wallTime(place, year, month, day, hour, minute, 0)
		if reset == nil {
			return nil
		}
		if reset.After(moment) {
			return epochPtr(*reset)
		}
	}
	return nil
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

// StatedReset is when the message (a quota error of kind's, from source, of class) says its limit resets, epoch
// seconds: the latest of its units' listed resets; nil when it states none in a listed form, a unit a template matches
// has a field it cannot read or a reset beyond its horizon, or the units no template matched name a reset (fail
// closed: that one could be the latest).
func StatedReset(kind, source, class, detail string, at float64) *float64 {
	var latest *float64
	var unread []string
	for _, line := range strings.Split(detail, "\n") {
		unit, matched := unitOf(kind, line), false
		for _, template := range resetTemplates {
			if template.Kind != kind || template.Class != class || !slices.Contains(template.Sources, source) {
				continue
			}
			fields := template.Pattern.FindStringSubmatch(unit)
			if fields == nil {
				continue
			}
			reset := template.Read(fields[1:], at)
			if reset == nil || *reset-at > template.HorizonS {
				return nil // its own row's reset, unreadable: never left to the tripwire (#510 round 3 review, N1)
			}
			if latest == nil || *reset > *latest {
				latest = reset
			}
			matched = true
			break
		}
		if !matched {
			unread = append(unread, unit)
		}
	}
	if resetTripwire.MatchString(collapseSpaces(strings.Join(unread, " "))) {
		return nil
	}
	return latest
}

// Expiry is (until, how): the reset the message states, held at least QuotaMinS and never cut short; without one the
// marker holds until cleared, whatever its class (fail closed, #480): only a newer message of the same limit that states
// its reset replaces that hold (MergeMarker), or the owner (`lane quota clear`, or `lane quota mark --until`).
func Expiry(kind, source, detail string, at float64, class string) (*float64, string) {
	stated := StatedReset(kind, source, class, detail, at)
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
